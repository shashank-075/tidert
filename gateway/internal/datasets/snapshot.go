package datasets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/db"
)

// ErrNoContent means the gateway kept no model call content for the
// conversation, so there is nothing to build a case from.
var ErrNoContent = errors.New("datasets: no model call content kept for this conversation")

// background are the roles of model calls a runtime makes on its own
// (compaction, titles, probes): they are not part of the agent's turn.
var background = map[string]bool{"compaction": true, "summary": true, "title": true, "session_title": true, "probe": true}

type call struct {
	trace     string
	start     int64
	end       int64
	model     string
	cost      float64
	input     string
	output    string
	truncated bool
	req       chatRequest
	parsed    bool
}

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
}

type chatMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  []chatToolCall  `json:"tool_calls"`
	ToolCallID string          `json:"tool_call_id"`
}

type chatToolCall struct {
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type chatChoice struct {
	Message chatMessage `json:"message"`
}

// Snapshot builds a case from the model calls the gateway kept for a
// conversation: one turn per trace, in order.
func Snapshot(ctx context.Context, pool *db.Pool, session string, now time.Time) (Case, error) {
	rows, err := pool.Query(ctx, `SELECT COALESCE(s.trace_id, ''), s.start_ns, s.end_ns, s.attributes, COALESCE(c.input, ''), COALESCE(c.output, ''), c.truncated
		FROM gateway_trace_spans s JOIN gateway_trace_content c ON c.span_id = s.span_id
		WHERE s.session_id = $1
		ORDER BY s.start_ns`, session)
	if err != nil {
		return Case{}, err
	}
	defer rows.Close()
	byTrace := map[string][]*call{}
	var order []string
	for rows.Next() {
		c := &call{}
		var attrs []byte
		if err := rows.Scan(&c.trace, &c.start, &c.end, &attrs, &c.input, &c.output, &c.truncated); err != nil {
			return Case{}, err
		}
		var a map[string]any
		_ = json.Unmarshal(attrs, &a)
		c.model, _ = a["gen_ai.request.model"].(string)
		c.cost, _ = a["gateway.cost.usd"].(float64)
		if role, _ := a["gateway.agent_role"].(string); background[role] {
			continue
		}
		c.parsed = json.Unmarshal([]byte(c.input), &c.req) == nil && len(c.req.Messages) > 0
		if _, seen := byTrace[c.trace]; !seen {
			order = append(order, c.trace)
		}
		byTrace[c.trace] = append(byTrace[c.trace], c)
	}
	if err := rows.Err(); err != nil {
		return Case{}, err
	}
	if len(order) == 0 {
		return Case{}, ErrNoContent
	}
	out := Case{Format: CaseFormat, Source: Source{Kind: "gateway", SessionID: session, CapturedAt: now.UTC(), Complete: true}}
	models := map[string]bool{}
	for i, trace := range order {
		turn, gaps := buildTurn(byTrace[trace])
		for _, g := range gaps {
			out.Source.Gaps = append(out.Source.Gaps, fmt.Sprintf("turn %d: %s", i+1, g))
		}
		if turn.Model != "" {
			models[turn.Model] = true
		}
		out.Turns = append(out.Turns, turn)
	}
	for m := range models {
		out.Source.Models = append(out.Source.Models, m)
	}
	sort.Strings(out.Source.Models)
	out.Source.Complete = len(out.Source.Gaps) == 0
	return out, nil
}

func buildTurn(calls []*call) (Turn, []string) {
	var gaps []string
	t := Turn{TraceID: calls[0].trace, ModelCalls: len(calls)}
	first, last := calls[0].start, calls[0].end
	for _, c := range calls {
		t.CostUSD += c.cost
		first, last = min(first, c.start), max(last, c.end)
	}
	t.At = time.Unix(0, first).UTC().Format(time.RFC3339)
	t.DurationMs = (last - first) / int64(time.Millisecond)
	main := mainCall(calls)
	if main == nil {
		return t, []string{"no model call input could be read (cut at the content size limit or not in the OpenAI chat format)"}
	}
	t.Model = main.req.Model
	if main.truncated {
		gaps = append(gaps, "the last model call was cut at the content size limit")
	}
	msgs := main.req.Messages
	from := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" && len(msgs[i].ToolCalls) == 0 {
			from = i + 1
			break
		}
	}
	var users []string
	results := map[string]chatMessage{}
	for _, m := range msgs[from:] {
		switch m.Role {
		case "user":
			if s := strings.TrimSpace(text(m.Content)); s != "" {
				users = append(users, s)
			}
		case "tool":
			results[m.ToolCallID] = m
		}
	}
	t.User = strings.Join(users, "\n\n")
	if t.User == "" {
		gaps = append(gaps, "the user's message was not found in the model call")
	}
	for _, m := range msgs[from:] {
		for _, tc := range m.ToolCalls {
			s := Step{Tool: tc.Function.Name, CallID: tc.ID, Args: tc.Function.Arguments}
			if r, ok := results[tc.ID]; ok {
				s.Result = text(r.Content)
				s.Error = looksFailed(s.Result)
			} else {
				s.Missed = true
			}
			t.Steps = append(t.Steps, s)
		}
	}
	var choices []chatChoice
	if json.Unmarshal([]byte(main.output), &choices) == nil && len(choices) > 0 {
		t.Answer = strings.TrimSpace(text(choices[0].Message.Content))
		for _, tc := range choices[0].Message.ToolCalls {
			t.Steps = append(t.Steps, Step{Tool: tc.Function.Name, CallID: tc.ID, Args: tc.Function.Arguments, Missed: true})
		}
	}
	missed := 0
	for _, s := range t.Steps {
		if s.Missed {
			missed++
		}
	}
	if missed > 0 {
		gaps = append(gaps, fmt.Sprintf("%d tool result(s) were not in the kept model calls", missed))
	}
	return t, gaps
}

func mainCall(calls []*call) *call {
	var best *call
	for _, c := range calls {
		if c.parsed && (best == nil || len(c.req.Messages) >= len(best.req.Messages)) {
			best = c
		}
	}
	return best
}

func text(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				if b.Len() > 0 {
					b.WriteString("\n")
				}
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	return string(raw)
}

func looksFailed(result string) bool {
	r := strings.ToLower(strings.TrimSpace(result))
	return strings.Contains(r, `"status":"error"`) || strings.Contains(r, `"iserror":true`) || strings.HasPrefix(r, "error")
}
