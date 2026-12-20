package traces

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"time"
)

type Cause struct {
	Kind     string         `json:"kind"`
	Step     string         `json:"step"`
	Code     string         `json:"code"`
	Message  string         `json:"message"`
	Count    int            `json:"count"`
	Traces   int            `json:"traces"`
	Sessions int            `json:"sessions"`
	Users    int            `json:"users"`
	FirstNs  int64          `json:"first_ns"`
	LastNs   int64          `json:"last_ns"`
	PerDay   map[string]int `json:"per_day"`
	Recent   []string       `json:"recent_traces"`
	Tried    string         `json:"tried,omitempty"`
	Blocker  string         `json:"blocker,omitempty"`
	Needs    string         `json:"needs,omitempty"`
	Reporter string         `json:"reporter,omitempty"`
	// Status: open, resolved, archived, or regressed (resolved, then failed
	// again). SinceStatus counts the failures after StatusNs.
	Status      string `json:"status"`
	StatusNote  string `json:"status_note,omitempty"`
	StatusFix   string `json:"status_fix,omitempty"`
	StatusBy    string `json:"status_by,omitempty"`
	StatusNs    int64  `json:"status_ns,omitempty"`
	SinceStatus int    `json:"since_status,omitempty"`
	// For a resolved cause: failures a day before and after the fix, the failures the fix avoided at the rate
	// before, and whether it held long enough to be verified (VerifiedNs: since when).
	RateBefore float64        `json:"rate_before,omitempty"`
	RateAfter  float64        `json:"rate_after,omitempty"`
	Avoided    int            `json:"avoided,omitempty"`
	Verified   bool           `json:"verified,omitempty"`
	VerifiedNs int64          `json:"verified_ns,omitempty"`
	History    []FailureEvent `json:"history,omitempty"`
	starts     []int64
	traces     map[string]bool
	sessions   map[string]bool
	users      map[string]bool
}

var codeField = regexp.MustCompile(`"code"\s*:\s*"([^"]{1,80})"`)

func stepOf(name string) (kind, step string) {
	switch {
	case strings.HasPrefix(name, "tool "):
		return "tool", strings.TrimPrefix(name, "tool ")
	case strings.HasPrefix(name, "chat "):
		return "model", strings.TrimPrefix(name, "chat ")
	case strings.HasPrefix(name, "agent"):
		return "agent", name
	}
	return "runtime", name
}

func codeOf(kind, msg string) string {
	if m := codeField.FindStringSubmatch(msg); m != nil {
		return m[1]
	}
	if kind == "model" {
		head, _, _ := strings.Cut(msg, " — ")
		return strings.TrimSpace(head)
	}
	return ""
}

func messageOf(kind, msg string) string {
	if kind == "model" {
		if _, detail, ok := strings.Cut(msg, " — "); ok {
			msg = detail
		} else {
			return msg
		}
	}
	return errorKey(msg)
}

// causeOf names what failed and why: the key failures are grouped by.
func causeOf(name, msg string) [4]string {
	kind, step := stepOf(name)
	if strings.TrimSpace(msg) == "" {
		return [4]string{kind, step, codeOf(kind, msg), noReason}
	}
	return [4]string{kind, step, codeOf(kind, msg), messageOf(kind, msg)}
}

const noReason = "no reason recorded"

func (s *Store) Failures(ctx context.Context, sinceNs, untilNs int64, limit int) ([]Cause, int, error) {
	return s.FailuresFiltered(ctx, sinceNs, untilNs, "", limit)
}

func (s *Store) FailuresFiltered(ctx context.Context, sinceNs, untilNs int64, ownerID string, limit int) ([]Cause, int, error) {
	var q string
	var args []any
	if ownerID != "" {
		q = `WITH e AS (
				SELECT trace_id, name, start_ns, status_message, session_id, user_id, CASE WHEN is_error THEN NULL ELSE attributes END AS attributes
				FROM gateway_trace_spans
				WHERE owner_id = $4 AND start_ns >= $1 AND start_ns < $3 AND (is_error OR name LIKE 'tool %report_problem')
				ORDER BY start_ns DESC LIMIT $2
			), t AS (
				SELECT trace_id, MAX(session_id) AS session_id, MAX(user_id) AS user_id
				FROM gateway_trace_spans
				WHERE owner_id = $4 AND trace_id IN (SELECT DISTINCT trace_id FROM e)
				GROUP BY trace_id
			)
			SELECT e.trace_id, e.name, e.start_ns, COALESCE(e.status_message, ''),
			       COALESCE(NULLIF(e.session_id, ''), t.session_id, ''), COALESCE(NULLIF(e.user_id, ''), t.user_id, ''), e.attributes
			FROM e LEFT JOIN t ON t.trace_id = e.trace_id
			ORDER BY e.start_ns DESC`
		args = []any{sinceNs, limit, untilNs, ownerID}
	} else {
		q = `WITH e AS (
				SELECT trace_id, name, start_ns, status_message, session_id, user_id, CASE WHEN is_error THEN NULL ELSE attributes END AS attributes
				FROM gateway_trace_spans
				WHERE start_ns >= $1 AND start_ns < $3 AND (is_error OR name LIKE 'tool %report_problem')
				ORDER BY start_ns DESC LIMIT $2
			), t AS (
				SELECT trace_id, MAX(session_id) AS session_id, MAX(user_id) AS user_id
				FROM gateway_trace_spans
				WHERE trace_id IN (SELECT DISTINCT trace_id FROM e)
				GROUP BY trace_id
			)
			SELECT e.trace_id, e.name, e.start_ns, COALESCE(e.status_message, ''),
			       COALESCE(NULLIF(e.session_id, ''), t.session_id, ''), COALESCE(NULLIF(e.user_id, ''), t.user_id, ''), e.attributes
			FROM e LEFT JOIN t ON t.trace_id = e.trace_id
			ORDER BY e.start_ns DESC`
		args = []any{sinceNs, limit, untilNs}
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	byKey := map[[4]string]*Cause{}
	sampled := 0
	for rows.Next() {
		var traceID, name, msg, session, user string
		var start int64
		var attrs []byte
		if err := rows.Scan(&traceID, &name, &start, &msg, &session, &user, &attrs); err != nil {
			return nil, 0, err
		}
		sampled++
		var report *problemReport
		if len(attrs) > 0 {
			report = reportOf(attrs)
			if report == nil {
				continue
			}
		}
		k := causeOf(name, msg)
		if report != nil {
			k = [4]string{"reported", report.Tool, report.Severity, errorKey(report.Summary)}
		}
		kind, step, code, message := k[0], k[1], k[2], k[3]
		c := byKey[k]
		if c == nil {
			c = &Cause{Kind: kind, Step: step, Code: code, Message: message, FirstNs: start, LastNs: start, PerDay: map[string]int{}, Recent: []string{}, traces: map[string]bool{}, sessions: map[string]bool{}, users: map[string]bool{}}
			byKey[k] = c
			if report != nil {
				c.Tried, c.Blocker, c.Needs, c.Reporter = report.Tried, report.Blocker, report.Needs, strings.TrimPrefix(name, "tool ")
			}
		}
		c.Count++
		c.starts = append(c.starts, start)
		c.FirstNs = min(c.FirstNs, start)
		c.LastNs = max(c.LastNs, start)
		c.PerDay[time.Unix(0, start).UTC().Format("2006-01-02")]++
		if !c.traces[traceID] {
			c.traces[traceID] = true
			if len(c.Recent) < 5 {
				c.Recent = append(c.Recent, traceID)
			}
		}
		if session != "" {
			root, _, _ := strings.Cut(session, "::")
			c.sessions[root] = true
		}
		if user != "" {
			c.users[user] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	out := make([]Cause, 0, len(byKey))
	for _, c := range byKey {
		c.Traces, c.Sessions, c.Users = len(c.traces), len(c.sessions), len(c.users)
		out = append(out, *c)
	}
	if ownerID == "" {
		states, err := s.failureStates(ctx)
		if err != nil {
			return nil, 0, err
		}
		out = applyStates(out, states, sinceNs, s.opt.Now().UnixNano(), s.opt.VerifyAfter)
	} else {
		for i := range out {
			out[i].Status = "open"
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].LastNs > out[j].LastNs
	})
	return out, sampled, nil
}

type problemReport struct {
	Summary, Tried, Blocker, Severity, Needs, Tool string
}

func reportOf(raw []byte) *problemReport {
	var a map[string]any
	if json.Unmarshal(raw, &a) != nil {
		return nil
	}
	text := func(k string) string {
		for key, v := range a {
			if strings.HasSuffix(key, ".report."+k) {
				s, _ := v.(string)
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	r := &problemReport{Summary: text("summary"), Tried: text("tried"), Blocker: text("blocker"), Severity: text("severity"), Needs: text("needs"), Tool: text("tool")}
	if r.Summary == "" {
		return nil
	}
	if r.Tool == "" {
		r.Tool = "the agent"
	}
	return r
}
