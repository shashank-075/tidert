package routes

import (
	"context"
	"sort"
	"time"
)

// backgroundRoles are calls an agent makes for itself, outside the answer the
// user waits for: summaries kept ready for compaction, session titles.
var backgroundRoles = map[string]bool{"compaction": true, "session_title": true}

type roleCost struct {
	Role         string  `json:"role"`
	Background   bool    `json:"background"`
	Calls        int     `json:"calls"`
	CostUSD      float64 `json:"cost_usd"`
	PromptTokens int64   `json:"prompt_tokens"`
	CacheRead    int64   `json:"cache_read_tokens"`
	CacheWrite   int64   `json:"cache_write_tokens"`
	Completion   int64   `json:"completion_tokens"`
}

type sessionTurn struct {
	TraceID           string  `json:"trace_id"`
	Start             string  `json:"start"`
	End               string  `json:"end"`
	Calls             int     `json:"calls"`
	BackgroundCalls   int     `json:"background_calls"`
	CostUSD           float64 `json:"cost_usd"`
	BackgroundCostUSD float64 `json:"background_cost_usd"`
	PeakPromptTokens  int64   `json:"peak_prompt_tokens"`
	start, end        time.Time
}

type sessionSignal struct {
	Kind     string         `json:"kind"`
	Severity string         `json:"severity"`
	Values   map[string]any `json:"values"`
}

type sessionAnalysis struct {
	CostUSD          float64         `json:"cost_usd"`
	ByRole           []roleCost      `json:"by_role"`
	Window           int64           `json:"window_tokens"`
	PeakPromptTokens int64           `json:"peak_prompt_tokens"`
	Turns            []sessionTurn   `json:"turns"`
	Signals          []sessionSignal `json:"signals"`
	RuntimeEvents    []runtimeEvent  `json:"runtime_events"`
}

func roleOf(e usageDetailEvent) string {
	if e.agentRole == nil || *e.agentRole == "" {
		return "worker"
	}
	return *e.agentRole
}

func analyzeSession(events []usageDetailEvent, window int64) sessionAnalysis {
	a := sessionAnalysis{Window: window, ByRole: []roleCost{}, Turns: []sessionTurn{}, Signals: []sessionSignal{}, RuntimeEvents: []runtimeEvent{}}
	roles := map[string]*roleCost{}
	var order []string
	turns := map[string]*sessionTurn{}
	var turnOrder []string
	for _, e := range events {
		role := roleOf(e)
		rc := roles[role]
		if rc == nil {
			rc = &roleCost{Role: role, Background: backgroundRoles[role]}
			roles[role] = rc
			order = append(order, role)
		}
		rc.Calls++
		rc.CostUSD += e.cost
		rc.PromptTokens += e.promptTok
		rc.CacheRead += e.cacheRead
		rc.CacheWrite += e.cacheWrite
		rc.Completion += e.complTok
		a.CostUSD += e.cost
		if !rc.Background && e.promptTok > a.PeakPromptTokens {
			a.PeakPromptTokens = e.promptTok
		}
		if e.traceID != nil && *e.traceID != "" && !rc.Background {
			t := turns[*e.traceID]
			start := e.ts.Add(-time.Duration(e.latency) * time.Millisecond)
			if t == nil {
				t = &sessionTurn{TraceID: *e.traceID, start: start, end: e.ts}
				turns[*e.traceID] = t
				turnOrder = append(turnOrder, *e.traceID)
			}
			t.Calls++
			t.CostUSD += e.cost
			t.PeakPromptTokens = max(t.PeakPromptTokens, e.promptTok)
			if start.Before(t.start) {
				t.start = start
			}
			if e.ts.After(t.end) {
				t.end = e.ts
			}
		}
	}
	byStart := make([]*sessionTurn, 0, len(turnOrder))
	for _, id := range turnOrder {
		byStart = append(byStart, turns[id])
	}
	sort.SliceStable(byStart, func(i, j int) bool { return byStart[i].start.Before(byStart[j].start) })
	for _, e := range events {
		if !backgroundRoles[roleOf(e)] || len(byStart) == 0 {
			continue
		}
		var owner *sessionTurn
		began := e.ts.Add(-time.Duration(e.latency) * time.Millisecond)
		for _, t := range byStart {
			if t.start.After(began) {
				break
			}
			owner = t
		}
		if owner == nil {
			owner = byStart[0]
		}
		if owner != nil {
			owner.BackgroundCalls++
			owner.BackgroundCostUSD += e.cost
		}
	}
	for _, r := range order {
		a.ByRole = append(a.ByRole, *roles[r])
	}
	sort.SliceStable(a.ByRole, func(i, j int) bool { return a.ByRole[i].CostUSD > a.ByRole[j].CostUSD })
	for _, id := range turnOrder {
		t := turns[id]
		t.Start, t.End = t.start.Format(time.RFC3339Nano), t.end.Format(time.RFC3339Nano)
		a.Turns = append(a.Turns, *t)
	}
	sort.SliceStable(a.Turns, func(i, j int) bool { return a.Turns[i].start.Before(a.Turns[j].start) })
	a.Signals = sessionSignals(a)
	return a
}

func sessionSignals(a sessionAnalysis) []sessionSignal {
	out := []sessionSignal{}
	if a.CostUSD <= 0 {
		return out
	}
	var bg, fg roleCost
	for _, r := range a.ByRole {
		dst := &fg
		if r.Background {
			dst = &bg
		}
		dst.Calls += r.Calls
		dst.CostUSD += r.CostUSD
		dst.PromptTokens += r.PromptTokens
		dst.CacheRead += r.CacheRead
		dst.Completion += r.Completion
	}
	ratio := func(n, d int64) float64 {
		if d <= 0 {
			return 0
		}
		return float64(n) / float64(d)
	}
	peakShare := 0.0
	if a.Window > 0 {
		peakShare = float64(a.PeakPromptTokens) / float64(a.Window)
	}
	if share := bg.CostUSD / a.CostUSD; share >= 0.15 && bg.Calls > 0 {
		out = append(out, sessionSignal{Kind: "background_cost", Severity: "high", Values: map[string]any{
			"cost_usd": bg.CostUSD, "share": share, "calls": bg.Calls, "turns": len(a.Turns),
			"peak_prompt_tokens": a.PeakPromptTokens, "window_tokens": a.Window, "peak_share": peakShare,
		}})
	}
	if bg.Calls >= 3 && ratio(bg.CacheRead, bg.PromptTokens) < 0.2 {
		out = append(out, sessionSignal{Kind: "background_cache_low", Severity: "high", Values: map[string]any{
			"cache_ratio": ratio(bg.CacheRead, bg.PromptTokens), "prompt_tokens": bg.PromptTokens,
		}})
	}
	if bg.Completion > fg.Completion && bg.Calls > 0 {
		out = append(out, sessionSignal{Kind: "background_output_heavy", Severity: "medium", Values: map[string]any{
			"background_completion_tokens": bg.Completion, "answer_completion_tokens": fg.Completion,
		}})
	}
	if a.Window > 0 && peakShare >= 0.8 {
		out = append(out, sessionSignal{Kind: "context_near_window", Severity: "high", Values: map[string]any{
			"peak_prompt_tokens": a.PeakPromptTokens, "window_tokens": a.Window, "peak_share": peakShare,
		}})
	}
	if len(a.Turns) > 1 {
		heavy := 0
		for i, t := range a.Turns {
			if t.CostUSD+t.BackgroundCostUSD > a.Turns[heavy].CostUSD+a.Turns[heavy].BackgroundCostUSD {
				heavy = i
			}
		}
		t := a.Turns[heavy]
		out = append(out, sessionSignal{Kind: "heaviest_turn", Severity: "info", Values: map[string]any{
			"index": heavy + 1, "trace_id": t.TraceID, "cost_usd": t.CostUSD + t.BackgroundCostUSD, "calls": t.Calls, "peak_prompt_tokens": t.PeakPromptTokens,
		}})
	}
	if fg.Calls >= 3 {
		c := ratio(fg.CacheRead, fg.PromptTokens)
		kind, sev := "cache_working", "good"
		if c < 0.5 {
			kind, sev = "cache_low", "high"
		}
		out = append(out, sessionSignal{Kind: kind, Severity: sev, Values: map[string]any{"cache_ratio": c, "calls": fg.Calls}})
	}
	return out
}

// modelWindow is the context window of the session's main model, from the
// gateway's catalog; 0 when unknown.
func (h *AdminHandler) modelWindow(ctx context.Context, events []usageDetailEvent) int64 {
	counts := map[string]int{}
	main := ""
	for _, e := range events {
		if backgroundRoles[roleOf(e)] {
			continue
		}
		counts[e.model]++
		if counts[e.model] > counts[main] {
			main = e.model
		}
	}
	if main == "" || h.DB == nil {
		return 0
	}
	var w *int64
	if err := h.DB.QueryRow(ctx, `SELECT max_context_tokens FROM gateway_models WHERE alias = $1 AND archived_at IS NULL LIMIT 1`, main).Scan(&w); err != nil || w == nil {
		return 0
	}
	return *w
}
