package traces

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ToolInsights is everything the stored traces say about how agents use their tools in a window: how often each tool
// runs and in how many turns, how it fails, how the agent reacts to a failure, how much of the context its results
// take, how long it runs, which tools come before and after it, and how much the agents search for tools. Findings
// turn the numbers into the few things a developer should look at first.
type ToolInsights struct {
	Hours        int            `json:"hours"`
	AppID        string         `json:"app_id,omitempty"`
	Spans        int            `json:"spans"`
	Complete     bool           `json:"complete"`
	Bucket       string         `json:"bucket"`
	Turns        int            `json:"turns"`
	ToolTurns    int            `json:"turns_with_tools"`
	Calls        int            `json:"calls"`
	Errors       int            `json:"errors"`
	ResultTokens int64          `json:"result_tokens"`
	ToolMs       float64        `json:"tool_ms"`
	CallsPerTurn float64        `json:"calls_per_turn"`
	Trend        []TrendPoint   `json:"trend"`
	Tools        []ToolUsage    `json:"tools"`
	Discovery    ToolDiscovery  `json:"discovery"`
	Findings     []ToolFinding  `json:"findings"`
	Rules        ToolFindingSet `json:"rules"`
}

type TrendPoint struct {
	AtNs   int64 `json:"at_ns"`
	Calls  int   `json:"calls"`
	Errors int   `json:"errors"`
}

type NameCount struct {
	Name    string `json:"name"`
	Count   int    `json:"count"`
	TraceID string `json:"trace_id,omitempty"`
}

type ToolTokens struct {
	Avg      float64 `json:"avg"`
	P50      float64 `json:"p50"`
	P95      float64 `json:"p95"`
	Max      float64 `json:"max"`
	Total    int64   `json:"total"`
	Share    float64 `json:"share"`
	MaxTrace string  `json:"max_trace,omitempty"`
	// Sizes counts the calls per result size: up to 500, 2k, 8k, 32k tokens, and above.
	Sizes [5]int `json:"sizes"`
}

type ToolLatency struct {
	Avg          float64 `json:"avg"`
	P50          float64 `json:"p50"`
	P95          float64 `json:"p95"`
	Max          float64 `json:"max"`
	Total        float64 `json:"total"`
	Share        float64 `json:"share"`
	SlowestTrace string  `json:"slowest_trace,omitempty"`
	// ApprovalWait is the time the calls waited for a person's decision, kept out of the other timings.
	ApprovalWait float64 `json:"approval_wait"`
}

type ToolUsage struct {
	Name         string  `json:"name"`
	Kind         string  `json:"kind"`
	Calls        int     `json:"calls"`
	Direct       int     `json:"direct"`
	ViaDiscovery int     `json:"via_discovery"`
	Share        float64 `json:"share"`
	Turns        int     `json:"turns"`
	TurnShare    float64 `json:"turn_share"`
	Sessions     int     `json:"sessions"`
	Users        int     `json:"users"`
	PerTurnAvg   float64 `json:"per_turn_avg"`
	PerTurnMax   int     `json:"per_turn_max"`
	PerTurnTrace string  `json:"per_turn_max_trace,omitempty"`
	LoopTurns    int     `json:"loop_turns"`
	Errors       int     `json:"errors"`
	ErrorRate    float64 `json:"error_rate"`
	Retried      int     `json:"retried_after_failure"`
	Recovered    int     `json:"recovered_after_failure"`
	Declined     int     `json:"declined"`
	// Interrupted counts the calls that had no result when their turn ended (a new message, a restart): neither
	// failures nor timings of the tool.
	Interrupted int          `json:"interrupted"`
	Pending     int          `json:"pending"`
	Tokens      ToolTokens   `json:"tokens"`
	Latency     ToolLatency  `json:"latency"`
	ErrorGroups []ErrorCount `json:"error_groups"`
	Before      []NameCount  `json:"before"`
	After       []NameCount  `json:"after"`
	Trend       []TrendPoint `json:"trend"`
	FirstNs     int64        `json:"first_ns"`
	LastNs      int64        `json:"last_ns"`
	Recent      []string     `json:"recent_traces"`
}

type SearchQuery struct {
	Query   string `json:"query"`
	Count   int    `json:"count"`
	TraceID string `json:"trace_id"`
}

type ToolDiscovery struct {
	Searches        int           `json:"searches"`
	SearchTurns     int           `json:"search_turns"`
	SearchesPerTurn float64       `json:"searches_per_turn"`
	Executes        int           `json:"executes"`
	ExecuteErrors   int           `json:"execute_errors"`
	Reached         []NameCount   `json:"reached"`
	Queries         []SearchQuery `json:"queries"`
	Unknown         []NameCount   `json:"unknown_tools"`
}

// ToolFinding is one thing worth a developer's attention, with the trace that shows it.
type ToolFinding struct {
	Severity string  `json:"severity"`
	Kind     string  `json:"kind"`
	Tool     string  `json:"tool,omitempty"`
	Title    string  `json:"title"`
	Detail   string  `json:"detail"`
	TraceID  string  `json:"trace_id,omitempty"`
	Impact   float64 `json:"-"`
}

// ToolFindingSet holds when a number becomes a finding. The defaults suit most agents; a caller can pass its own.
type ToolFindingSet struct {
	MinCalls          int     `json:"min_calls"`
	FailRate          float64 `json:"fail_rate"`
	HighFailRate      float64 `json:"high_fail_rate"`
	RetryRate         float64 `json:"retry_rate"`
	LoopCalls         int     `json:"loop_calls"`
	LoopTurns         int     `json:"loop_turns"`
	TokenShare        float64 `json:"token_share"`
	LargeResultTokens float64 `json:"large_result_tokens"`
	SlowMs            float64 `json:"slow_ms"`
	SearchesPerTurn   float64 `json:"searches_per_turn"`
	DeclineRate       float64 `json:"decline_rate"`
}

func DefaultToolFindings() ToolFindingSet {
	return ToolFindingSet{
		MinCalls: 5, FailRate: 0.2, HighFailRate: 0.5, RetryRate: 0.5, LoopCalls: 5, LoopTurns: 2,
		TokenShare: 0.3, LargeResultTokens: 8000, SlowMs: 10000, SearchesPerTurn: 1, DeclineRate: 0.3,
	}
}

type toolCall struct {
	trace, name, session, user, msg, query string
	start, end                             int64
	failed, discovered, notOwned           bool
	interrupted                            bool
	approval                               string
	tokens, waitMs                         float64
}

type turnInfo struct {
	app, session, user, status string
	calls                      []*toolCall
}

var discoveryTools = []string{"search_tools", "execute_tool", "get_tool", "list_categories", "browse_category"}

var executedTarget = regexp.MustCompile(`^tool=([^:\s]+):`)

func builtinName(name, tool string) bool {
	n := strings.ToLower(name)
	return n == tool || strings.HasSuffix(n, "."+tool) || strings.HasSuffix(n, "__"+tool)
}

func attrSuffix(attrs map[string]any, suffix string) any {
	for k, v := range attrs {
		if k == suffix || strings.HasSuffix(k, "."+suffix) {
			return v
		}
	}
	return nil
}

func attrNumber(attrs map[string]any, suffix string) float64 {
	switch v := attrSuffix(attrs, suffix).(type) {
	case float64:
		return v
	case string:
		var f float64
		_, _ = fmt.Sscan(v, &f)
		return f
	}
	return 0
}

// ToolInsights reads the tool calls started since sinceNs (at most limit, the most recent first) and the turns they
// belong to, for one app or all of them, and sums them up.
func (s *Store) ToolInsights(ctx context.Context, sinceNs int64, appID string, limit int, rules ToolFindingSet) (*ToolInsights, error) {
	rows, err := s.pool.Query(ctx, `SELECT trace_id, name, start_ns, end_ns, is_error, COALESCE(status_message, ''),
		COALESCE(session_id, ''), COALESCE(user_id, ''), attributes
		FROM gateway_trace_spans
		WHERE start_ns >= $1 AND name LIKE 'tool %'
		ORDER BY start_ns DESC LIMIT $2`, sinceNs, limit)
	if err != nil {
		return nil, err
	}
	var calls []*toolCall
	traceSet := map[string]bool{}
	for rows.Next() {
		var c toolCall
		var raw []byte
		if err := rows.Scan(&c.trace, &c.name, &c.start, &c.end, &c.failed, &c.msg, &c.session, &c.user, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		var attrs map[string]any
		_ = json.Unmarshal(raw, &attrs)
		c.name = strings.TrimPrefix(c.name, "tool ")
		c.tokens = attrNumber(attrs, "tool.result_tokens")
		c.approval = strings.TrimSpace(attrString(attrs, "tool.approval"))
		c.waitMs = attrNumber(attrs, "tool.approval_wait_ms")
		if c.approval == "" && strings.HasPrefix(c.msg, "The user has not answered yet") {
			c.approval, c.failed = "pending", false
		}
		c.query = attrString(attrs, "tool.query")
		if builtinName(c.name, "execute_tool") {
			target := attrString(attrs, "tool.target")
			if target == "" {
				if m := executedTarget.FindStringSubmatch(c.msg); m != nil {
					target = m[1]
				}
			}
			if target != "" {
				c.name, c.discovered = target, true
			}
		}
		c.notOwned = c.failed && strings.Contains(c.msg, "is not one of this agent's tools")
		if attrSuffix(attrs, "tool.interrupted") == true || c.msg == "no result before the turn ended" {
			c.interrupted, c.failed = true, false
		}
		calls = append(calls, &c)
		traceSet[c.trace] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	turns, err := s.toolTurns(ctx, sinceNs, traceSet)
	if err != nil {
		return nil, err
	}
	turnCount, err := s.countTurns(ctx, sinceNs, appID)
	if err != nil {
		return nil, err
	}
	mergeWireNames(calls)
	kept := calls[:0]
	for _, c := range calls {
		t := turns[c.trace]
		if t == nil {
			t = &turnInfo{session: c.session, user: c.user}
			turns[c.trace] = t
		}
		if appID != "" && t.app != appID {
			continue
		}
		if c.session == "" {
			c.session = t.session
		}
		if c.user == "" {
			c.user = t.user
		}
		t.calls = append(t.calls, c)
		kept = append(kept, c)
	}
	in := &ToolInsights{AppID: appID, Spans: len(calls), Complete: len(calls) < limit, Turns: turnCount, Rules: rules}
	in.build(kept, turns, sinceNs)
	return in, nil
}

// toolTurns reads the root span of each trace: the turn, with its app, session, user and status.
func (s *Store) toolTurns(ctx context.Context, sinceNs int64, traceSet map[string]bool) (map[string]*turnInfo, error) {
	turns := map[string]*turnInfo{}
	if len(traceSet) == 0 {
		return turns, nil
	}
	ids := make([]string, 0, len(traceSet))
	for id := range traceSet {
		ids = append(ids, id)
	}
	rows, err := s.pool.Query(ctx, `SELECT trace_id, COALESCE(app_id, ''), COALESCE(session_id, ''), COALESCE(user_id, ''), is_error, attributes
		FROM gateway_trace_spans
		WHERE trace_id = ANY($1) AND parent_span_id IS NULL AND start_ns >= $2`, ids, sinceNs-int64(24*time.Hour))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var t turnInfo
		var failed bool
		var raw []byte
		if err := rows.Scan(&id, &t.app, &t.session, &t.user, &failed, &raw); err != nil {
			return nil, err
		}
		var attrs map[string]any
		_ = json.Unmarshal(raw, &attrs)
		t.status = attrString(attrs, "turn.status")
		if failed {
			t.status = "errored"
		}
		turns[id] = &t
	}
	return turns, rows.Err()
}

func (s *Store) countTurns(ctx context.Context, sinceNs int64, appID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM gateway_trace_spans
		WHERE start_ns >= $1 AND parent_span_id IS NULL AND name = 'agent turn' AND ($2 = '' OR app_id = $2)`, sinceNs, appID).Scan(&n)
	return n, err
}

// mergeWireNames counts under one name a tool the model called by its wire name (module_tool) and by its dotted
// name (module.tool).
func mergeWireNames(calls []*toolCall) {
	dotted := map[string]string{}
	for _, c := range calls {
		if strings.Contains(c.name, ".") {
			dotted[strings.ReplaceAll(c.name, ".", "_")] = c.name
		}
	}
	for _, c := range calls {
		if name, ok := dotted[c.name]; ok {
			c.name = name
		}
	}
}

type toolAcc struct {
	u        *ToolUsage
	turns    map[string]int
	sessions map[string]bool
	users    map[string]bool
	tokens   []float64
	durs     []float64
	groups   map[string]*ErrorCount
	before   map[string]int
	after    map[string]int
	trend    map[int64]*TrendPoint
}

func (in *ToolInsights) build(calls []*toolCall, turns map[string]*turnInfo, sinceNs int64) {
	step := int64(time.Hour)
	in.Bucket = "hour"
	if time.Since(time.Unix(0, sinceNs)) > 48*time.Hour {
		step, in.Bucket = int64(24*time.Hour), "day"
	}
	bucket := func(ns int64) int64 { return ns - ns%step }
	accs := map[string]*toolAcc{}
	acc := func(name string) *toolAcc {
		a := accs[name]
		if a == nil {
			kind := "tool"
			for _, d := range discoveryTools {
				if builtinName(name, d) {
					kind = "discovery"
				}
			}
			a = &toolAcc{u: &ToolUsage{Name: name, Kind: kind, ErrorGroups: []ErrorCount{}, Recent: []string{}}, turns: map[string]int{},
				sessions: map[string]bool{}, users: map[string]bool{}, groups: map[string]*ErrorCount{}, before: map[string]int{},
				after: map[string]int{}, trend: map[int64]*TrendPoint{}}
			accs[name] = a
		}
		return a
	}
	overall := map[int64]*TrendPoint{}
	queries := map[string]*SearchQuery{}
	reached, unknown := map[string]*NameCount{}, map[string]*NameCount{}
	searchTurns := map[string]bool{}

	for trace, t := range turns {
		if len(t.calls) == 0 {
			continue
		}
		in.ToolTurns++
		sort.Slice(t.calls, func(i, j int) bool { return t.calls[i].start < t.calls[j].start })
		for i, c := range t.calls {
			a := acc(c.name)
			u := a.u
			u.Calls++
			in.Calls++
			if c.discovered {
				u.ViaDiscovery++
				in.Discovery.Executes++
				r := reached[c.name]
				if r == nil {
					r = &NameCount{Name: c.name, TraceID: trace}
					reached[c.name] = r
				}
				r.Count++
				if c.failed {
					in.Discovery.ExecuteErrors++
				}
			} else {
				u.Direct++
			}
			if u.Kind == "discovery" && builtinName(c.name, "search_tools") {
				in.Discovery.Searches++
				searchTurns[trace] = true
				if q := strings.ToLower(c.query); q != "" {
					sq := queries[q]
					if sq == nil {
						sq = &SearchQuery{Query: c.query, TraceID: trace}
						queries[q] = sq
					}
					sq.Count++
				}
			}
			a.turns[trace]++
			if c.session != "" {
				a.sessions[c.session] = true
			}
			if c.user != "" {
				a.users[c.user] = true
			}
			if u.FirstNs == 0 || c.start < u.FirstNs {
				u.FirstNs = c.start
			}
			if c.start > u.LastNs {
				u.LastNs = c.start
			}
			if len(u.Recent) < 5 && !contains(u.Recent, trace) {
				u.Recent = append(u.Recent, trace)
			}
			if c.interrupted {
				u.Interrupted++
			} else if c.approval == "pending" {
				u.Latency.ApprovalWait += float64(c.end-c.start) / 1e6
			} else {
				ms := float64(c.end-c.start) / 1e6
				wait := min(c.waitMs, ms)
				u.Latency.ApprovalWait += wait
				ms -= wait
				a.durs = append(a.durs, ms)
				in.ToolMs += ms
				if ms >= u.Latency.Max {
					u.Latency.Max, u.Latency.SlowestTrace = ms, trace
				}
			}
			if c.tokens > 0 {
				a.tokens = append(a.tokens, c.tokens)
				in.ResultTokens += int64(c.tokens)
				if c.tokens >= u.Tokens.Max {
					u.Tokens.Max, u.Tokens.MaxTrace = c.tokens, trace
				}
				u.Tokens.Sizes[sizeBucket(c.tokens)]++
			}
			b := bucket(c.start)
			for _, m := range []map[int64]*TrendPoint{a.trend, overall} {
				p := m[b]
				if p == nil {
					p = &TrendPoint{AtNs: b}
					m[b] = p
				}
				p.Calls++
				if c.failed {
					p.Errors++
				}
			}
			switch c.approval {
			case "declined":
				u.Declined++
			case "pending":
				u.Pending++
			}
			if i > 0 {
				a.before[t.calls[i-1].name]++
			}
			if i+1 < len(t.calls) {
				a.after[t.calls[i+1].name]++
			}
			if c.failed {
				u.Errors++
				in.Errors++
				key := errorKey(c.msg)
				if c.notOwned {
					key = "not one of this agent's tools"
				}
				g := a.groups[key]
				if g == nil {
					g = &ErrorCount{Message: key, TraceID: trace, LastNs: c.start}
					a.groups[key] = g
				}
				g.Count++
				if c.start > g.LastNs {
					g.LastNs, g.TraceID = c.start, trace
				}
				if c.notOwned {
					n := unknown[c.name]
					if n == nil {
						n = &NameCount{Name: c.name, TraceID: trace}
						unknown[c.name] = n
					}
					n.Count++
				}
				if retriedLater(t.calls, i) {
					u.Retried++
				}
				if t.status == "done" {
					u.Recovered++
				}
			}
		}
	}

	in.Tools = make([]ToolUsage, 0, len(accs))
	for _, a := range accs {
		u := a.u
		u.Turns, u.Sessions, u.Users = len(a.turns), len(a.sessions), len(a.users)
		for trace, n := range a.turns {
			if n > u.PerTurnMax {
				u.PerTurnMax, u.PerTurnTrace = n, trace
			}
			if n >= in.Rules.LoopCalls {
				u.LoopTurns++
			}
		}
		u.PerTurnAvg = ratio(float64(u.Calls), float64(u.Turns))
		u.ErrorRate = ratio(float64(u.Errors), float64(u.Calls))
		u.Share = ratio(float64(u.Calls), float64(in.Calls))
		u.TurnShare = ratio(float64(u.Turns), float64(max(in.Turns, in.ToolTurns)))
		sort.Float64s(a.durs)
		u.Latency.Avg, u.Latency.P50, u.Latency.P95 = mean(a.durs), quantile(a.durs, 0.5), quantile(a.durs, 0.95)
		u.Latency.Total = sum(a.durs)
		u.Latency.Share = ratio(u.Latency.Total, in.ToolMs)
		sort.Float64s(a.tokens)
		u.Tokens.Avg, u.Tokens.P50, u.Tokens.P95 = mean(a.tokens), quantile(a.tokens, 0.5), quantile(a.tokens, 0.95)
		u.Tokens.Total = int64(sum(a.tokens))
		u.Tokens.Share = ratio(float64(u.Tokens.Total), float64(in.ResultTokens))
		for _, g := range a.groups {
			u.ErrorGroups = append(u.ErrorGroups, *g)
		}
		sort.Slice(u.ErrorGroups, func(i, j int) bool { return u.ErrorGroups[i].Count > u.ErrorGroups[j].Count })
		u.ErrorGroups = firstN(u.ErrorGroups, 10)
		u.Before, u.After = topCounts(a.before, 5), topCounts(a.after, 5)
		u.Trend = series(a.trend, sinceNs, step)
		in.Tools = append(in.Tools, *u)
	}
	sort.Slice(in.Tools, func(i, j int) bool {
		if in.Tools[i].Calls != in.Tools[j].Calls {
			return in.Tools[i].Calls > in.Tools[j].Calls
		}
		return in.Tools[i].Name < in.Tools[j].Name
	})
	in.Trend = series(overall, sinceNs, step)
	in.CallsPerTurn = ratio(float64(in.Calls), float64(in.ToolTurns))
	d := &in.Discovery
	d.SearchTurns = len(searchTurns)
	d.SearchesPerTurn = ratio(float64(d.Searches), float64(max(in.Turns, in.ToolTurns)))
	d.Reached, d.Unknown = sortedCounts(reached, 10), sortedCounts(unknown, 10)
	d.Queries = make([]SearchQuery, 0, len(queries))
	for _, q := range queries {
		d.Queries = append(d.Queries, *q)
	}
	sort.Slice(d.Queries, func(i, j int) bool {
		if d.Queries[i].Count != d.Queries[j].Count {
			return d.Queries[i].Count > d.Queries[j].Count
		}
		return d.Queries[i].Query < d.Queries[j].Query
	})
	d.Queries = firstN(d.Queries, 20)
	in.Findings = in.findings()
}

// retriedLater reports whether the turn calls the failed tool again after the failure.
func retriedLater(calls []*toolCall, i int) bool {
	for _, c := range calls[i+1:] {
		if c.name == calls[i].name {
			return true
		}
	}
	return false
}

func (in *ToolInsights) findings() []ToolFinding {
	r := in.Rules
	out := []ToolFinding{}
	for _, u := range in.Tools {
		if u.Kind != "discovery" && u.Calls >= r.MinCalls && u.ErrorRate >= r.FailRate {
			sev := "medium"
			if u.ErrorRate >= r.HighFailRate {
				sev = "high"
			}
			detail := fmt.Sprintf("%d of %d calls failed.", u.Errors, u.Calls)
			trace := ""
			if len(u.ErrorGroups) > 0 {
				detail += fmt.Sprintf(" Most often: %q (%d×).", u.ErrorGroups[0].Message, u.ErrorGroups[0].Count)
				trace = u.ErrorGroups[0].TraceID
			}
			out = append(out, ToolFinding{Severity: sev, Kind: "failing", Tool: u.Name, Title: fmt.Sprintf("%s fails %s of its calls", u.Name, pct(u.ErrorRate)), Detail: detail, TraceID: trace, Impact: float64(u.Errors)})
		}
		if u.Kind != "discovery" && u.Errors >= 3 && ratio(float64(u.Retried), float64(u.Errors)) >= r.RetryRate {
			out = append(out, ToolFinding{Severity: "medium", Kind: "retry", Tool: u.Name,
				Title:  fmt.Sprintf("After %s fails, the agent calls it again (%s of failures)", u.Name, pct(ratio(float64(u.Retried), float64(u.Errors)))),
				Detail: "An error that says what to change lets the agent fix the call at once instead of trying again.", TraceID: firstTrace(u.ErrorGroups), Impact: float64(u.Retried)})
		}
		if u.LoopTurns >= r.LoopTurns {
			out = append(out, ToolFinding{Severity: "medium", Kind: "loop", Tool: u.Name,
				Title:  fmt.Sprintf("%s runs %d or more times in one turn, in %d turns", u.Name, r.LoopCalls, u.LoopTurns),
				Detail: fmt.Sprintf("Up to %d calls in a single turn. A tool that takes several items at once, or a clearer result, saves those model calls.", u.PerTurnMax), TraceID: u.PerTurnTrace, Impact: float64(u.LoopTurns * u.PerTurnMax)})
		}
		if len(in.Tools) > 1 && u.Tokens.Share >= r.TokenShare {
			out = append(out, ToolFinding{Severity: "medium", Kind: "context", Tool: u.Name,
				Title:  fmt.Sprintf("%s fills %s of the context that tool results take", u.Name, pct(u.Tokens.Share)),
				Detail: fmt.Sprintf("%s tokens a call on average, %s at most. Returning only the fields the agent needs cuts every later model call of the turn.", tokens(u.Tokens.Avg), tokens(u.Tokens.Max)), TraceID: u.Tokens.MaxTrace, Impact: float64(u.Tokens.Total)})
		} else if u.Tokens.P95 >= r.LargeResultTokens {
			out = append(out, ToolFinding{Severity: "medium", Kind: "context", Tool: u.Name,
				Title:  fmt.Sprintf("%s returns large results: %s tokens at p95", u.Name, tokens(u.Tokens.P95)),
				Detail: "Each such result is read again by every later model call of the turn.", TraceID: u.Tokens.MaxTrace, Impact: u.Tokens.P95})
		}
		if u.Kind != "discovery" && u.Calls >= r.MinCalls && u.Latency.P95 >= r.SlowMs {
			out = append(out, ToolFinding{Severity: "info", Kind: "slow", Tool: u.Name,
				Title:  fmt.Sprintf("%s is slow: %s at p95", u.Name, seconds(u.Latency.P95)),
				Detail: fmt.Sprintf("It takes %s of the time spent in tools.", pct(u.Latency.Share)), TraceID: u.Latency.SlowestTrace, Impact: u.Latency.Total / 1000})
		}
		if u.Interrupted >= 3 {
			out = append(out, ToolFinding{Severity: "info", Kind: "interrupted", Tool: u.Name,
				Title:  fmt.Sprintf("%d calls of %s had no result when their turn ended", u.Interrupted, u.Name),
				Detail: "The turn was cut, by a new message or a restart, while they ran or waited for approval. Check whether they acted.", TraceID: firstString(u.Recent), Impact: float64(u.Interrupted)})
		}
		if u.Declined >= 3 && ratio(float64(u.Declined), float64(u.Calls)) >= r.DeclineRate {
			out = append(out, ToolFinding{Severity: "info", Kind: "declined", Tool: u.Name,
				Title:  fmt.Sprintf("People decline %s %s of the time", u.Name, pct(ratio(float64(u.Declined), float64(u.Calls)))),
				Detail: "The agent may call it when people do not expect it: say in its description when to use it.", Impact: float64(u.Declined)})
		}
	}
	d := in.Discovery
	if d.Searches >= r.MinCalls && d.SearchesPerTurn >= r.SearchesPerTurn {
		names := []string{}
		for _, n := range firstN(d.Reached, 5) {
			names = append(names, fmt.Sprintf("%s (%d)", n.Name, n.Count))
		}
		detail := "Each search is one more model call in the turn."
		if len(names) > 0 {
			detail += " Reached most through discovery: " + strings.Join(names, ", ") + ". Loading them with the agent's first tools (tool_focus.core) saves the search."
		}
		out = append(out, ToolFinding{Severity: "medium", Kind: "discovery", Title: fmt.Sprintf("Agents search for tools %.1f times a turn", d.SearchesPerTurn), Detail: detail, Impact: float64(d.Searches)})
	}
	for _, n := range d.Unknown {
		out = append(out, ToolFinding{Severity: "high", Kind: "unknown_tool", Tool: n.Name, Title: fmt.Sprintf("Agents called %s, a tool they do not have (%d×)", n.Name, n.Count),
			Detail: "The model invented the name or used a tool of another agent. Searching for tools, or naming the right one in the prompt, avoids it.", TraceID: n.TraceID, Impact: float64(n.Count) * 10})
	}
	rank := map[string]int{"high": 0, "medium": 1, "info": 2}
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i].Severity] != rank[out[j].Severity] {
			return rank[out[i].Severity] < rank[out[j].Severity]
		}
		return out[i].Impact > out[j].Impact
	})
	return out
}

func sizeBucket(t float64) int {
	switch {
	case t <= 500:
		return 0
	case t <= 2000:
		return 1
	case t <= 8000:
		return 2
	case t <= 32000:
		return 3
	}
	return 4
}

func series(m map[int64]*TrendPoint, sinceNs, step int64) []TrendPoint {
	out := []TrendPoint{}
	now := time.Now().UnixNano()
	for b := sinceNs - sinceNs%step; b <= now; b += step {
		if p := m[b]; p != nil {
			out = append(out, *p)
		} else {
			out = append(out, TrendPoint{AtNs: b})
		}
	}
	return out
}

func topCounts(m map[string]int, n int) []NameCount {
	out := make([]NameCount, 0, len(m))
	for name, c := range m {
		out = append(out, NameCount{Name: name, Count: c})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return firstN(out, n)
}

func sortedCounts(m map[string]*NameCount, n int) []NameCount {
	out := make([]NameCount, 0, len(m))
	for _, c := range m {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return firstN(out, n)
}

func firstN[T any](s []T, n int) []T {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func firstString(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func firstTrace(g []ErrorCount) string {
	if len(g) == 0 {
		return ""
	}
	return g[0].TraceID
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func ratio(a, b float64) float64 {
	if b == 0 {
		return 0
	}
	return a / b
}

func sum(s []float64) float64 {
	t := 0.0
	for _, v := range s {
		t += v
	}
	return t
}

func mean(s []float64) float64 { return ratio(sum(s), float64(len(s))) }

func pct(r float64) string { return fmt.Sprintf("%d%%", int(math.Round(r*100))) }

func tokens(t float64) string {
	if t >= 1000 {
		return fmt.Sprintf("%.1fk", t/1000)
	}
	return fmt.Sprintf("%d", int(t))
}

func seconds(ms float64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%.1f s", ms/1000)
	}
	return fmt.Sprintf("%d ms", int(ms))
}
