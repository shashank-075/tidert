package evals

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/datasets"
)

// Message is one user message of an original conversation and what the
// model calls of its turn consumed, as the conversation's recording says.
type Message struct {
	AtNs       int64   `json:"at_ns"`
	TokensIn   int64   `json:"tokens_in"`
	TokensOut  int64   `json:"tokens_out"`
	CostUSD    float64 `json:"cost_usd,omitempty"`
	DurationMs int64   `json:"duration_ms,omitempty"`
}

// runtimeMessages reads the user messages of a runtime's session events, one
// JSON object per line: the root conversation's non-empty user messages, as
// the runtime counts them, the tokens counted until the next one, sub-agents
// included, and how long its turns took, from the first start to the last end.
func runtimeMessages(events []byte) []Message {
	var out []Message
	root := ""
	var turnStart int64
	rd := bufio.NewReaderSize(bytes.NewReader(events), 256<<10)
	for {
		line, err := rd.ReadBytes('\n')
		if t := bytes.TrimSpace(line); len(t) > 0 {
			var ev struct {
				Type      string `json:"type"`
				Ts        int64  `json:"ts"`
				SessionID string `json:"session_id"`
				Message   *struct {
					Content string `json:"content"`
					Parts   []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"message"`
				Cost *struct {
					TokensIn  int64 `json:"tokens_in"`
					TokensOut int64 `json:"tokens_out"`
				} `json:"cost"`
			}
			if json.Unmarshal(t, &ev) == nil {
				if root == "" {
					root, _, _ = strings.Cut(ev.SessionID, "::")
				}
				switch {
				case ev.Type == "user_message" && ev.SessionID == root && ev.Message != nil:
					text := ev.Message.Content
					if text == "" {
						for _, p := range ev.Message.Parts {
							if p.Type == "text" {
								text += p.Text
							}
						}
					}
					if strings.TrimSpace(text) != "" {
						out = append(out, Message{AtNs: ev.Ts})
						turnStart = 0
					}
				case ev.Type == "turn_started" && ev.SessionID == root && len(out) > 0 && turnStart == 0:
					turnStart = ev.Ts
				case ev.Type == "turn_ended" && ev.SessionID == root && len(out) > 0 && turnStart > 0:
					out[len(out)-1].DurationMs = (ev.Ts - turnStart) / 1e6
				case ev.Type == "token_usage" && ev.Cost != nil && len(out) > 0:
					out[len(out)-1].TokensIn += ev.Cost.TokensIn
					out[len(out)-1].TokensOut += ev.Cost.TokensOut
				}
			}
		}
		if err != nil {
			break
		}
	}
	return out
}

// viewMessages reads the turns the gateway froze for a case.
func viewMessages(view *datasets.Case) []Message {
	if view == nil {
		return nil
	}
	var out []Message
	for _, t := range view.Turns {
		if strings.TrimSpace(t.User) == "" {
			continue
		}
		at, _ := time.Parse(time.RFC3339, t.At)
		out = append(out, Message{AtNs: at.UnixNano(), CostUSD: t.CostUSD})
	}
	return out
}

// window returns count messages from the from-th (1-based), or all that
// follow when count is 0.
func window(m []Message, from, count int) []Message {
	start := max(from, 1) - 1
	if start >= len(m) {
		return nil
	}
	m = m[start:]
	if count > 0 && count < len(m) {
		m = m[:count]
	}
	return m
}
