package routes

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

var sessionRuntimeEventNames = map[string]bool{
	"context compacting": true,
	"context compacted":  true,
	"summary prepared":   true,
	"segment summarized": true,
	"model call retried": true,
	"context measured":   true,
}

type runtimeEvent struct {
	Name    string             `json:"name"`
	At      string             `json:"at"`
	TraceID string             `json:"trace_id"`
	Values  map[string]float64 `json:"values"`
	at      time.Time
}

func (h *AdminHandler) sessionRuntimeEvents(ctx context.Context, sid string, limit int) []runtimeEvent {
	out := []runtimeEvent{}
	rows, err := h.DB.Query(ctx, `
		SELECT trace_id, events
		FROM gateway_trace_spans
		WHERE (session_id = $1 OR session_id LIKE $2 ESCAPE '\') AND events IS NOT NULL
		ORDER BY start_ns ASC
		LIMIT $3
	`, sid, subSessionPattern(sid), limit)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var traceID string
		var raw *string
		if rows.Scan(&traceID, &raw) != nil || raw == nil {
			continue
		}
		var evs []struct {
			Name       string         `json:"name"`
			TimeNs     int64          `json:"time_ns"`
			Attributes map[string]any `json:"attributes"`
		}
		if json.Unmarshal([]byte(*raw), &evs) != nil {
			continue
		}
		for _, e := range evs {
			if !sessionRuntimeEventNames[e.Name] {
				continue
			}
			values := map[string]float64{}
			for k, v := range e.Attributes {
				f, ok := v.(float64)
				if !ok {
					if b, isBool := v.(bool); isBool && b {
						f, ok = 1, true
					}
				}
				if ok {
					values[k[strings.Index(k, ".")+1:]] = f
				}
			}
			t := time.Unix(0, e.TimeNs).UTC()
			out = append(out, runtimeEvent{Name: e.Name, At: t.Format(time.RFC3339Nano), TraceID: traceID, Values: values, at: t})
		}
	}
	return out
}

func runtimeSignals(evs []runtimeEvent, turns int) []sessionSignal {
	var compactions, freedNothing, summaries int
	for _, e := range evs {
		switch e.Name {
		case "context compacted":
			compactions++
			if freed, ok := e.Values["compact.tokens_freed"]; ok && freed == 0 {
				freedNothing++
			}
		case "summary prepared", "segment summarized":
			summaries++
		}
	}
	out := []sessionSignal{}
	if freedNothing > 0 {
		out = append(out, sessionSignal{Kind: "compaction_freed_nothing", Severity: "bad", Values: map[string]any{"count": freedNothing, "compactions": compactions}})
	}
	if turns > 0 && compactions >= 5 && float64(compactions)/float64(turns) >= 0.25 {
		out = append(out, sessionSignal{Kind: "compactions_frequent", Severity: "bad", Values: map[string]any{"compactions": compactions, "turns": turns}})
	}
	if turns > 0 && summaries >= 5 && float64(summaries) >= 0.8*float64(turns) {
		out = append(out, sessionSignal{Kind: "summaries_every_turn", Severity: "warn", Values: map[string]any{"summaries": summaries, "turns": turns}})
	}
	return out
}
