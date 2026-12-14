package evals

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

// Usage is what one message consumed.
type Usage struct {
	Measured      bool    `json:"measured"`
	Estimated     bool    `json:"estimated,omitempty"`
	Calls         int     `json:"calls"`
	TokensIn      int64   `json:"tokens_in"`
	TokensOut     int64   `json:"tokens_out"`
	CacheRead     int64   `json:"cache_read_tokens"`
	PeakContext   int64   `json:"peak_context_tokens"`
	CostUSD       float64 `json:"cost_usd"`
	CompactionUSD float64 `json:"compaction_usd"`
	DurationMs    int64   `json:"duration_ms"`
	Tools         []Tool  `json:"tools,omitempty"`
}

// Tool is what one tool added to a message's context: its calls and the
// tokens of their results.
type Tool struct {
	Name   string `json:"name"`
	Calls  int    `json:"calls"`
	Tokens int64  `json:"tokens"`
}

func (u *Usage) add(o Usage) {
	u.Measured = u.Measured || o.Measured
	u.Estimated = u.Estimated || o.Estimated
	u.Calls += o.Calls
	u.TokensIn += o.TokensIn
	u.TokensOut += o.TokensOut
	u.CacheRead += o.CacheRead
	u.PeakContext = max(u.PeakContext, o.PeakContext)
	u.CostUSD += o.CostUSD
	u.CompactionUSD += o.CompactionUSD
	u.DurationMs += o.DurationMs
	u.Tools = mergeTools(u.Tools, o.Tools)
}

func mergeTools(a, b []Tool) []Tool {
	if len(b) == 0 {
		return a
	}
	at := map[string]int{}
	out := append([]Tool(nil), a...)
	for i, t := range out {
		at[t.Name] = i
	}
	for _, t := range b {
		if i, ok := at[t.Name]; ok {
			out[i].Calls += t.Calls
			out[i].Tokens += t.Tokens
			continue
		}
		at[t.Name] = len(out)
		out = append(out, t)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Tokens > out[j].Tokens })
	return out
}

// MessageComparison sets a message's replay beside its original.
type MessageComparison struct {
	N        int       `json:"n"`
	At       time.Time `json:"at"`
	Original Usage     `json:"original"`
	Replay   *Usage    `json:"replay,omitempty"`
}

// Comparison sets a case's replay beside its original, message by message,
// numbered as in the original. The cost, calls, tokens and context of either
// are what the gateway measured; the tools, what the runtime traced. For
// messages of the original whose calls did not go through the gateway, the
// tokens come from the recording and the cost is estimated at the cost per
// token the gateway measured for the rest of the conversation (Estimated).
type Comparison struct {
	Result   Result              `json:"result"`
	Messages []MessageComparison `json:"messages"`
	Original Usage               `json:"original"`
	Replay   Usage               `json:"replay"`
	Compared int                 `json:"compared_messages"`
}

type usageEvent struct {
	at int64
	u  Usage
}

func (s *Store) usageOf(ctx context.Context, session string) ([]usageEvent, error) {
	rows, err := s.pool.Query(ctx, `SELECT created_at, COALESCE(agent_role, ''), prompt_tokens, completion_tokens, COALESCE(cache_read_tokens, 0), COALESCE(total_cost_usd, 0)::float8
		FROM gateway_usage_events WHERE external_sid = $1 OR external_sid LIKE $2 ESCAPE '\' ORDER BY created_at`, session, subSessions(session))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []usageEvent
	for rows.Next() {
		var at time.Time
		var role string
		var e usageEvent
		if err := rows.Scan(&at, &role, &e.u.TokensIn, &e.u.TokensOut, &e.u.CacheRead, &e.u.CostUSD); err != nil {
			return nil, err
		}
		e.at, e.u.Calls, e.u.Measured = at.UnixNano(), 1, true
		if role == "compaction" {
			e.u.CompactionUSD = e.u.CostUSD
		} else {
			e.u.PeakContext = e.u.TokensIn
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// toolsOf reads the tool calls the runtime traced for a conversation, with
// the tokens of their results.
func (s *Store) toolsOf(ctx context.Context, session string) ([]usageEvent, error) {
	rows, err := s.pool.Query(ctx, `SELECT name, start_ns, attributes FROM gateway_trace_spans
		WHERE (session_id = $1 OR session_id LIKE $2 ESCAPE '\') AND name LIKE 'tool %' ORDER BY start_ns`, session, subSessions(session))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []usageEvent
	for rows.Next() {
		var name string
		var at int64
		var attrs []byte
		if err := rows.Scan(&name, &at, &attrs); err != nil {
			return nil, err
		}
		out = append(out, usageEvent{at: at, u: Usage{Tools: []Tool{{Name: strings.TrimPrefix(name, "tool "), Calls: 1, Tokens: resultTokens(attrs)}}}})
	}
	return out, rows.Err()
}

// resultTokens reads the tokens of a tool's result from its span, whatever
// prefix the runtime gives its attributes.
func resultTokens(attrs []byte) int64 {
	var m map[string]any
	if json.Unmarshal(attrs, &m) != nil {
		return 0
	}
	for k, v := range m {
		if k == "tool.result_tokens" || strings.HasSuffix(k, ".tool.result_tokens") {
			if n, ok := v.(float64); ok {
				return int64(n)
			}
		}
	}
	return 0
}

// bucket sums the events of each message: from its start to the next one's,
// or to until after the last.
func bucket(events []usageEvent, starts []int64, until int64) []Usage {
	out := make([]Usage, len(starts))
	starts = toStoredPrecision(starts)
	if until > 0 {
		until = toStoredPrecision([]int64{until})[0]
	}
	for _, e := range events {
		i := sort.Search(len(starts), func(i int) bool { return starts[i] > e.at }) - 1
		if i < 0 || (until > 0 && e.at >= until) {
			continue
		}
		out[i].add(e.u)
	}
	return out
}

// toStoredPrecision floors message times to the millisecond, the precision
// a call's time is stored at on SQLite: a call that ends in the millisecond a
// message starts then belongs to that message, not to the one before it.
func toStoredPrecision(ns []int64) []int64 {
	out := make([]int64, len(ns))
	for i, v := range ns {
		out[i] = v - v%int64(time.Millisecond)
	}
	return out
}

func (s *Store) measured(ctx context.Context, session string, starts []int64, until int64) ([]Usage, error) {
	usage, err := s.usageOf(ctx, session)
	if err != nil {
		return nil, err
	}
	tools, err := s.toolsOf(ctx, session)
	if err != nil {
		return nil, err
	}
	out := bucket(usage, starts, until)
	for i, t := range bucket(tools, starts, until) {
		out[i].Tools = t.Tools
	}
	return out, nil
}

// Compare sets a case's replay beside its original.
func (s *Store) Compare(ctx context.Context, run, caseID int64) (Comparison, error) {
	r, results, err := s.Get(ctx, run)
	if err != nil {
		return Comparison{}, err
	}
	var res *Result
	for i := range results {
		if results[i].CaseID == caseID {
			res = &results[i]
		}
	}
	if res == nil {
		return Comparison{}, ErrNotFound
	}
	all, err := s.originalMessages(ctx, r.DatasetID, caseID)
	if err != nil {
		return Comparison{}, err
	}
	from := max(r.FromMessage, 1)
	picked := window(all, from, r.Messages)
	out := Comparison{Result: *res, Messages: []MessageComparison{}}
	starts := make([]int64, len(picked))
	for i, m := range picked {
		starts[i] = m.AtNs
	}
	until := int64(0)
	if next := from - 1 + len(picked); next < len(all) {
		until = all[next].AtNs
	}
	origUsage, err := s.measured(ctx, res.SourceSessionID, starts, until)
	if err != nil {
		return Comparison{}, err
	}
	rate, err := s.originalRate(ctx, res.SourceSessionID)
	if err != nil {
		return Comparison{}, err
	}
	var replayUsage []Usage
	if res.ReplaySessionID != "" && len(res.MessageStarts) > 0 {
		if replayUsage, err = s.measured(ctx, res.ReplaySessionID, res.MessageStarts, 0); err != nil {
			return Comparison{}, err
		}
		for i := range replayUsage {
			if i < len(res.MessageDurations) {
				replayUsage[i].DurationMs = res.MessageDurations[i]
			}
		}
	}
	for i, m := range picked {
		o := origUsage[i]
		o.DurationMs = m.DurationMs
		if !o.Measured {
			o.TokensIn, o.TokensOut = m.TokensIn, m.TokensOut
			o.CostUSD = m.CostUSD
			if o.CostUSD == 0 && rate > 0 {
				o.CostUSD, o.Estimated = float64(m.TokensIn+m.TokensOut)*rate, true
			}
		}
		mc := MessageComparison{N: from + i, At: time.Unix(0, m.AtNs).UTC(), Original: o}
		if i < len(replayUsage) {
			rep := replayUsage[i]
			mc.Replay = &rep
			out.Compared++
			out.Original.add(o)
			out.Replay.add(rep)
		}
		out.Messages = append(out.Messages, mc)
	}
	return out, nil
}
