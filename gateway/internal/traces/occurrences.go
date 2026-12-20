package traces

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
)

// OccurrenceQuery picks the failures of one cause, newest first. BeforeNs
// pages: pass the NextBeforeNs of the previous page.
type OccurrenceQuery struct {
	OwnerID  string
	SinceNs  int64
	BeforeNs int64
	Kind     string
	Step     string
	Code     string
	Message  string
	UserID   string
	Session  string
	Limit    int
}

// Occurrence is one failed step, with what a developer needs to find and
// replay it: who, which conversation, which agent and model, and the model
// calls that asked for the step and received its result.
type Occurrence struct {
	TraceID       string `json:"trace_id"`
	SpanID        string `json:"span_id"`
	StartNs       int64  `json:"start_ns"`
	DurationMs    int64  `json:"duration_ms"`
	Error         string `json:"error"`
	UserID        string `json:"user_id"`
	AppID         string `json:"app_id"`
	SessionID     string `json:"session_id"`
	Conversation  string `json:"conversation"`
	Agent         string `json:"agent"`
	SubAgent      bool   `json:"sub_agent"`
	Model         string `json:"model"`
	CallID        string `json:"call_id"`
	RequestSpanID string `json:"request_span_id"`
	NextSpanID    string `json:"next_span_id"`
	parentSpanID  string
	key           [4]string
}

const occurrenceScan = 500

func spanNameOf(kind, step string) string {
	switch kind {
	case "tool":
		return "tool " + step
	case "model":
		return "chat " + step
	}
	return step
}

// Occurrences lists the failed steps of one cause. It reads stored spans only.
// The second value is the BeforeNs of the next page, 0 on the last one.
func (s *Store) Occurrences(ctx context.Context, q OccurrenceQuery) ([]Occurrence, int64, error) {
	want := [4]string{q.Kind, q.Step, q.Code, q.Message}
	name := spanNameOf(q.Kind, q.Step)
	before := q.BeforeNs
	var out []Occurrence
	for len(out) <= q.Limit {
		batch, scanned, err := s.failedSpans(ctx, q.Kind == "reported", name, q.OwnerID, q.SinceNs, before)
		if err != nil {
			return nil, 0, err
		}
		if scanned > 0 {
			before = batch.last
		}
		var match []Occurrence
		for _, o := range batch.spans {
			if o.key == want {
				match = append(match, o)
			}
		}
		if err := s.describe(ctx, match, q.OwnerID); err != nil {
			return nil, 0, err
		}
		for _, o := range match {
			if (q.UserID == "" || o.UserID == q.UserID) && (q.Session == "" || o.Conversation == q.Session) {
				out = append(out, o)
			}
		}
		if scanned < occurrenceScan {
			break
		}
	}
	if len(out) > q.Limit {
		out = out[:q.Limit]
		return out, out[len(out)-1].StartNs, nil
	}
	return out, 0, nil
}

type spanBatch struct {
	spans []Occurrence
	last  int64
}

// failedSpans reads a batch of the failed spans named name or, for
// problems agents report, of the report spans, with each one's cause.
func (s *Store) failedSpans(ctx context.Context, reported bool, name, ownerID string, sinceNs, beforeNs int64) (spanBatch, int, error) {
	var b spanBatch
	which := `is_error AND name = $1`
	if reported {
		which = `name LIKE 'tool %report_problem' AND $1 <> ''`
	}
	var q string
	var args []any
	if ownerID != "" {
		q = `SELECT trace_id, span_id, COALESCE(parent_span_id, ''), start_ns, end_ns, COALESCE(status_message, ''),
				COALESCE(session_id, ''), COALESCE(user_id, ''), COALESCE(app_id, ''), attributes, name
			FROM gateway_trace_spans
			WHERE owner_id = $5 AND ` + which + ` AND start_ns >= $2 AND start_ns < $3
			ORDER BY start_ns DESC LIMIT $4`
		args = []any{name, sinceNs, beforeNs, occurrenceScan, ownerID}
	} else {
		q = `SELECT trace_id, span_id, COALESCE(parent_span_id, ''), start_ns, end_ns, COALESCE(status_message, ''),
				COALESCE(session_id, ''), COALESCE(user_id, ''), COALESCE(app_id, ''), attributes, name
			FROM gateway_trace_spans
			WHERE ` + which + ` AND start_ns >= $2 AND start_ns < $3
			ORDER BY start_ns DESC LIMIT $4`
		args = []any{name, sinceNs, beforeNs, occurrenceScan}
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return b, 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var o Occurrence
		var end int64
		var raw []byte
		var spanName string
		if err := rows.Scan(&o.TraceID, &o.SpanID, &o.parentSpanID, &o.StartNs, &end, &o.Error, &o.SessionID, &o.UserID, &o.AppID, &raw, &spanName); err != nil {
			return b, 0, err
		}
		o.key = causeOf(spanName, o.Error)
		if reported {
			r := reportOf(raw)
			if r == nil {
				r = &problemReport{}
			}
			o.key = [4]string{"reported", r.Tool, r.Severity, errorKey(r.Summary)}
			o.Error = r.Summary
		}
		var attrs map[string]any
		_ = json.Unmarshal(raw, &attrs)
		o.CallID = attrString(attrs, "tool.call_id")
		n++
		b.last = o.StartNs
		o.DurationMs = (end - o.StartNs) / 1e6
		b.spans = append(b.spans, o)
	}
	return b, n, rows.Err()
}

type around struct {
	spanID, parent, name string
	start, end           int64
	attrs                map[string]any
}

// describe fills each occurrence from the spans around it: its agent turn,
// the model calls of that turn, and the trace's user and conversation.
func (s *Store) describe(ctx context.Context, occ []Occurrence, ownerID string) error {
	if len(occ) == 0 {
		return nil
	}
	traceSet, parentSet := map[string]bool{}, map[string]bool{}
	for _, o := range occ {
		traceSet[o.TraceID] = true
		if o.parentSpanID != "" {
			parentSet[o.parentSpanID] = true
		}
	}
	traceIDs, parents := keys(traceSet), keys(parentSet)
	q1 := `SELECT trace_id, span_id, COALESCE(parent_span_id, ''), name, start_ns, end_ns, attributes
		FROM gateway_trace_spans
		WHERE trace_id = ANY($1) AND (span_id = ANY($2) OR (parent_span_id = ANY($2) AND name LIKE 'chat %'))`
	a1 := []any{traceIDs, parents}
	if ownerID != "" {
		q1 += " AND owner_id = $3"
		a1 = append(a1, ownerID)
	}
	rows, err := s.pool.Query(ctx, q1, a1...)
	if err != nil {
		return err
	}
	byTrace := map[string][]around{}
	for rows.Next() {
		var trace string
		var a around
		var raw []byte
		if err := rows.Scan(&trace, &a.spanID, &a.parent, &a.name, &a.start, &a.end, &raw); err != nil {
			rows.Close()
			return err
		}
		_ = json.Unmarshal(raw, &a.attrs)
		byTrace[trace] = append(byTrace[trace], a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	who := map[string][3]string{}
	q2 := `SELECT trace_id, COALESCE(MAX(user_id), ''), COALESCE(MAX(session_id), ''), COALESCE(MAX(app_id), '')
		FROM gateway_trace_spans WHERE trace_id = ANY($1)`
	a2 := []any{traceIDs}
	if ownerID != "" {
		q2 += " AND owner_id = $2"
		a2 = append(a2, ownerID)
	}
	q2 += " GROUP BY trace_id"
	rows, err = s.pool.Query(ctx, q2, a2...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var trace string
		var w [3]string
		if err := rows.Scan(&trace, &w[0], &w[1], &w[2]); err != nil {
			rows.Close()
			return err
		}
		who[trace] = w
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range occ {
		o := &occ[i]
		w := who[o.TraceID]
		if o.UserID == "" {
			o.UserID = w[0]
		}
		if o.AppID == "" {
			o.AppID = w[2]
		}
		var calls []around
		for _, a := range byTrace[o.TraceID] {
			switch {
			case a.spanID == o.parentSpanID:
				o.Agent = attrString(a.attrs, "agent_id")
				if sid := attrString(a.attrs, "session_id"); sid != "" && o.SessionID == "" {
					o.SessionID = sid
				}
			case a.parent == o.parentSpanID:
				calls = append(calls, a)
			}
		}
		if o.SessionID == "" {
			o.SessionID = w[1]
		}
		root, _, sub := strings.Cut(o.SessionID, "::")
		o.Conversation, o.SubAgent = root, sub
		sort.Slice(calls, func(a, b int) bool { return calls[a].start < calls[b].start })
		for _, c := range calls {
			if c.start <= o.StartNs {
				o.RequestSpanID = c.spanID
				o.Model = attrString(c.attrs, "request.model")
				if o.Model == "" {
					o.Model = strings.TrimPrefix(c.name, "chat ")
				}
			} else if o.NextSpanID == "" {
				o.NextSpanID = c.spanID
			}
		}
	}
	return nil
}

func attrString(attrs map[string]any, suffix string) string {
	for k, v := range attrs {
		if k == suffix || strings.HasSuffix(k, "."+suffix) {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return ""
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
