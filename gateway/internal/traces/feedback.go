package traces

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Feedback is a judgement on a trace or one of its steps: a user's rating
// sent by the application, or a reviewer's note written in the dashboard.
type Feedback struct {
	ID         int64      `json:"id"`
	TraceID    string     `json:"trace_id"`
	SpanID     string     `json:"span_id,omitempty"`
	Kind       string     `json:"kind"`
	Score      *int       `json:"score,omitempty"`
	Label      string     `json:"label,omitempty"`
	Comment    string     `json:"comment,omitempty"`
	Author     string     `json:"author"`
	UserID     string     `json:"user_id,omitempty"`
	SessionID  string     `json:"session_id,omitempty"`
	AppID      string     `json:"app_id,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	ReviewedAt *time.Time `json:"reviewed_at,omitempty"`
	ReviewedBy string     `json:"reviewed_by,omitempty"`
}

const (
	FeedbackFromUser   = "feedback"
	FeedbackFromReview = "note"
)

var ErrNoTrace = errors.New("traces: no stored trace with this id")

// TraceOwner returns who exported a trace, and its user, conversation and app.
// A trace nobody exported belongs to the caller of its model calls.
func (s *Store) TraceOwner(ctx context.Context, traceID string) (owner, user, session, app string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT owner_id, COALESCE(user_id, ''), COALESCE(session_id, ''), COALESCE(app_id, '')
		FROM gateway_trace_spans WHERE trace_id = $1
		ORDER BY CASE WHEN service = $2 THEN 1 ELSE 0 END, CASE WHEN parent_span_id IS NULL THEN 0 ELSE 1 END, start_ns ASC, span_id ASC LIMIT 1`, traceID, gatewayService).Scan(&owner, &user, &session, &app)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && owner == "") {
		err = ErrNoTrace
	}
	return
}

// LatestTrace returns the most recent trace of a conversation exported by owner.
func (s *Store) LatestTrace(ctx context.Context, owner, session string) (string, error) {
	var id string
	err := s.pool.QueryRow(ctx, `SELECT trace_id FROM gateway_trace_spans
		WHERE owner_id = $1 AND (session_id = $2 OR session_id LIKE $3) AND parent_span_id IS NULL
		ORDER BY start_ns DESC LIMIT 1`, owner, session, session+"::%").Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNoTrace
	}
	return id, err
}

// AddFeedback stores a rating or a note on a stored trace.
func (s *Store) AddFeedback(ctx context.Context, f Feedback) (Feedback, error) {
	owner, user, session, app, err := s.TraceOwner(ctx, f.TraceID)
	if err != nil {
		return f, err
	}
	f.UserID, f.SessionID, f.AppID = user, session, app
	if root, _, ok := strings.Cut(f.SessionID, "::"); ok {
		f.SessionID = root
	}
	now := time.Now()
	err = s.pool.QueryRow(ctx, `INSERT INTO gateway_trace_feedback (trace_id, span_id, kind, score, label, comment, author, owner_id, user_id, session_id, app_id, created_ns)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING id`,
		f.TraceID, f.SpanID, f.Kind, f.Score, f.Label, f.Comment, f.Author, owner, f.UserID, f.SessionID, f.AppID, now.UnixNano()).Scan(&f.ID)
	f.CreatedAt = now.UTC()
	return f, err
}

// FeedbackQuery picks feedback, newest first. BeforeID pages.
type FeedbackQuery struct {
	OwnerID  string
	SinceNs  int64
	UntilNs  int64
	BeforeID int64
	TraceID  string
	Kind     string
	Rating   string
	Status   string
	Label    string
	AppID    string
	UserID   string
	Limit    int
}

const feedbackColumns = `id, trace_id, span_id, kind, score, label, comment, author, user_id, session_id, app_id, created_ns, reviewed_ns, COALESCE(reviewed_by, '')`

func scanFeedback(row pgx.Row) (Feedback, error) {
	var f Feedback
	var score, reviewed *int64
	var created int64
	err := row.Scan(&f.ID, &f.TraceID, &f.SpanID, &f.Kind, &score, &f.Label, &f.Comment, &f.Author, &f.UserID, &f.SessionID, &f.AppID, &created, &reviewed, &f.ReviewedBy)
	if score != nil {
		v := int(*score)
		f.Score = &v
	}
	f.CreatedAt = time.Unix(0, created).UTC()
	if reviewed != nil {
		t := time.Unix(0, *reviewed).UTC()
		f.ReviewedAt = &t
	}
	return f, err
}

// ListFeedback returns one page of feedback and the BeforeID of the next page, 0 on the last one.
func (s *Store) ListFeedback(ctx context.Context, q FeedbackQuery) ([]Feedback, int64, error) {
	where := []string{"created_ns >= $1"}
	args := []any{q.SinceNs}
	if q.UntilNs > 0 {
		args = append(args, q.UntilNs)
		where = append(where, "created_ns < $2")
	}
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	if q.BeforeID > 0 {
		add("id < ?", q.BeforeID)
	}
	if q.OwnerID != "" {
		add("owner_id = ?", q.OwnerID)
	}
	if q.TraceID != "" {
		add("trace_id = ?", q.TraceID)
	}
	if q.Kind != "" {
		add("kind = ?", q.Kind)
	}
	switch q.Rating {
	case "negative":
		where = append(where, "score < 0")
	case "positive":
		where = append(where, "score > 0")
	}
	switch q.Status {
	case "to_review":
		where = append(where, "reviewed_ns IS NULL", "kind = 'feedback'")
	case "reviewed":
		where = append(where, "reviewed_ns IS NOT NULL")
	}
	if q.Label != "" {
		add("label = ?", q.Label)
	}
	if q.AppID != "" {
		add("app_id = ?", q.AppID)
	}
	if q.UserID != "" {
		add("user_id = ?", q.UserID)
	}
	args = append(args, q.Limit+1)
	rows, err := s.pool.Query(ctx, `SELECT `+feedbackColumns+` FROM gateway_trace_feedback WHERE `+strings.Join(where, " AND ")+` ORDER BY id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Feedback{}
	for rows.Next() {
		f, err := scanFeedback(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(out) > q.Limit {
		out = out[:q.Limit]
		return out, out[len(out)-1].ID, nil
	}
	return out, 0, nil
}

// FeedbackSummary counts the feedback of a window.
type FeedbackSummary struct {
	Positive int                       `json:"positive"`
	Negative int                       `json:"negative"`
	Notes    int                       `json:"notes"`
	ToReview int                       `json:"to_review"`
	Labels   map[string]int            `json:"labels"`
	PerDay   map[string]map[string]int `json:"per_day"`
}

func (s *Store) SummarizeFeedback(ctx context.Context, sinceNs, untilNs int64) (FeedbackSummary, error) {
	return s.SummarizeFeedbackFiltered(ctx, sinceNs, untilNs, "")
}

func (s *Store) SummarizeFeedbackFiltered(ctx context.Context, sinceNs, untilNs int64, ownerID string) (FeedbackSummary, error) {
	sum := FeedbackSummary{Labels: map[string]int{}, PerDay: map[string]map[string]int{}}
	var q string
	var args []any
	if ownerID != "" {
		q = `SELECT kind, COALESCE(score, 0), label, reviewed_ns IS NULL, created_ns
			FROM gateway_trace_feedback WHERE owner_id = $3 AND created_ns >= $1 AND created_ns < $2`
		args = []any{sinceNs, untilNs, ownerID}
	} else {
		q = `SELECT kind, COALESCE(score, 0), label, reviewed_ns IS NULL, created_ns
			FROM gateway_trace_feedback WHERE created_ns >= $1 AND created_ns < $2`
		args = []any{sinceNs, untilNs}
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return sum, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, label string
		var score, created int64
		var open bool
		if err := rows.Scan(&kind, &score, &label, &open, &created); err != nil {
			return sum, err
		}
		day := time.Unix(0, created).UTC().Format("2006-01-02")
		d := sum.PerDay[day]
		if d == nil {
			d = map[string]int{}
			sum.PerDay[day] = d
		}
		switch {
		case kind == FeedbackFromReview:
			sum.Notes++
			d["notes"]++
		case score < 0:
			sum.Negative++
			d["negative"]++
		case score > 0:
			sum.Positive++
			d["positive"]++
		}
		if open && kind == FeedbackFromUser && score < 0 {
			sum.ToReview++
		}
		if label != "" {
			sum.Labels[label]++
		}
	}
	return sum, rows.Err()
}

// ReviewFeedback marks a feedback reviewed or not, and may set its label.
func (s *Store) ReviewFeedback(ctx context.Context, id int64, reviewed *bool, label *string, by string) (Feedback, error) {
	mark := 0
	if reviewed != nil {
		mark = 2
		if *reviewed {
			mark = 1
		}
	}
	row := s.pool.QueryRow(ctx, `UPDATE gateway_trace_feedback SET
			reviewed_ns = CASE WHEN $2::int = 1 THEN COALESCE(reviewed_ns, $5::bigint) WHEN $2::int = 2 THEN NULL ELSE reviewed_ns END,
			reviewed_by = CASE WHEN $2::int = 1 THEN COALESCE(reviewed_by, $4::text) WHEN $2::int = 2 THEN NULL ELSE reviewed_by END,
			label = COALESCE($3::text, label)
		WHERE id = $1 RETURNING `+feedbackColumns, id, mark, label, by, time.Now().UnixNano())
	f, err := scanFeedback(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrNoFeedback
	}
	return f, err
}

var ErrNoFeedback = errors.New("traces: no feedback with this id")

func (s *Store) DeleteFeedback(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_trace_feedback WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNoFeedback
	}
	return err
}
