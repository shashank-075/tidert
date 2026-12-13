package alerts

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

const examples = 3

// listed is how many of the latest reports or bad ratings a rule remembers
// having told, to tell only the new ones while it is firing.
const listed = 500

// measure counts what a rule watches over its window, with the latest
// records behind the count. For reports and bad ratings it also lists the
// latest records' keys, so the ones not told yet are told while the rule is
// firing, whenever they arrive.
func (s *Store) measure(ctx context.Context, r Rule, now time.Time) (Measure, error) {
	since := now.Add(-time.Duration(r.WindowMinutes) * time.Minute)
	switch r.Kind {
	case Cost:
		return s.cost(ctx, r, since)
	case Failures:
		return s.spans(ctx, r, since, `is_error`)
	case Reports:
		return s.spans(ctx, r, since, `name LIKE 'tool %report_problem'`)
	case BadFeedback:
		return s.badRatings(ctx, r, since)
	}
	return Measure{}, ErrBadRule
}

func (s *Store) cost(ctx context.Context, r Rule, since time.Time) (Measure, error) {
	var m Measure
	rows, err := s.pool.Query(ctx, `SELECT COALESCE(user_id, ''), COALESCE(SUM(total_cost_usd), 0)::double precision
		FROM gateway_usage_events WHERE created_at >= $1 AND ($2 = '' OR app_id = $2)
		GROUP BY user_id ORDER BY 2 DESC`, since.UTC(), r.AppID)
	if err != nil {
		return m, err
	}
	defer rows.Close()
	for rows.Next() {
		var user string
		var spent float64
		if err := rows.Scan(&user, &spent); err != nil {
			return m, err
		}
		m.Value += spent
		if len(m.Examples) < examples && spent > 0 {
			who := user
			if who == "" {
				who = "calls without a user"
			}
			m.Examples = append(m.Examples, Example{UserID: user, What: who, Detail: amount(Cost, spent)})
		}
	}
	return m, rows.Err()
}

func (s *Store) spans(ctx context.Context, r Rule, since time.Time, match string) (Measure, error) {
	var m Measure
	cond := `start_ns >= $1 AND ($2 = '' OR app_id = $2) AND ` + match
	var n int64
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM gateway_trace_spans WHERE `+cond, since.UnixNano(), r.AppID).Scan(&n); err != nil {
		return m, err
	}
	m.Value = float64(n)
	if n == 0 {
		return m, nil
	}
	limit := examples
	if r.Kind == Reports {
		limit = listed
	}
	rows, err := s.pool.Query(ctx, `SELECT s.trace_id, s.span_id, s.name, COALESCE(s.status_message, ''),
			COALESCE(NULLIF(s.user_id, ''), (SELECT t.user_id FROM gateway_trace_spans t WHERE t.trace_id = s.trace_id AND t.parent_span_id IS NULL AND t.user_id <> '' LIMIT 1), ''),
			COALESCE(s.app_id, ''), s.start_ns, s.attributes
		FROM gateway_trace_spans s WHERE `+strings.ReplaceAll(cond, "start_ns", "s.start_ns")+` ORDER BY s.start_ns DESC LIMIT `+strconv.Itoa(limit), since.UnixNano(), r.AppID)
	if err != nil {
		return m, err
	}
	defer rows.Close()
	for rows.Next() {
		var x Example
		var span, name, msg string
		var attrs []byte
		if err := rows.Scan(&x.TraceID, &span, &name, &msg, &x.UserID, &x.AppID, &x.AtNs, &attrs); err != nil {
			return m, err
		}
		x.Key = x.TraceID + ":" + span
		x.What, x.Detail = step(name), msg
		if r.Kind == Reports {
			summary, severity := reportOf(attrs)
			x.What, x.Detail = "agent report", summary
			if severity != "" {
				x.What += " (" + severity + ")"
			}
		}
		m.Examples = append(m.Examples, x)
	}
	return m, rows.Err()
}

func (s *Store) badRatings(ctx context.Context, r Rule, since time.Time) (Measure, error) {
	var m Measure
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM gateway_trace_feedback
		WHERE kind = 'feedback' AND score < 0 AND created_ns >= $1 AND ($2 = '' OR app_id = $2)`, since.UnixNano(), r.AppID).Scan(&m.Value); err != nil {
		return m, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id, trace_id, comment, user_id, app_id, created_ns FROM gateway_trace_feedback
		WHERE kind = 'feedback' AND score < 0 AND created_ns >= $1 AND ($2 = '' OR app_id = $2) ORDER BY id DESC LIMIT `+strconv.Itoa(listed), since.UnixNano(), r.AppID)
	if err != nil {
		return m, err
	}
	defer rows.Close()
	for rows.Next() {
		var x Example
		var id int64
		if err := rows.Scan(&id, &x.TraceID, &x.Detail, &x.UserID, &x.AppID, &x.AtNs); err != nil {
			return m, err
		}
		x.Key, x.What = strconv.FormatInt(id, 10), "bad rating"
		m.Examples = append(m.Examples, x)
	}
	return m, rows.Err()
}

func step(name string) string {
	switch {
	case strings.HasPrefix(name, "tool "):
		return "tool " + strings.TrimPrefix(name, "tool ") + " failed"
	case strings.HasPrefix(name, "chat "):
		return "model call " + strings.TrimPrefix(name, "chat ") + " failed"
	}
	return name + " failed"
}

func reportOf(raw []byte) (summary, severity string) {
	var attrs map[string]any
	if json.Unmarshal(raw, &attrs) != nil {
		return "", ""
	}
	for k, v := range attrs {
		s, _ := v.(string)
		switch {
		case strings.HasSuffix(k, ".report.summary"):
			summary = s
		case strings.HasSuffix(k, ".report.severity"):
			severity = s
		}
	}
	return summary, severity
}
