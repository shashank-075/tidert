package datasets

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tidert/tidert/gateway/internal/db"
)

var (
	ErrNotFound  = errors.New("datasets: not found")
	ErrNameTaken = errors.New("datasets: a dataset already has this name")
	ErrBadInput  = errors.New("datasets: bad input")
	ErrNoSession = errors.New("datasets: no stored conversation with this id")
	ErrDuplicate = errors.New("datasets: this conversation is already in the dataset")
	ErrTooLarge  = errors.New("datasets: the recording is larger than the configured limit")
	errNoPool    = errors.New("datasets: no database")
)

// Reasons say why a conversation was added to a dataset.
var Reasons = map[string]bool{"manual": true, "failure": true, "report": true, "bad_feedback": true, "sample": true}

// Dataset is a named set of frozen conversations.
type Dataset struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Cases       int       `json:"cases"`
	Complete    int       `json:"complete_cases"`
	WithEvents  int       `json:"cases_with_events"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// CaseInfo describes a case without its recording.
type CaseInfo struct {
	ID          int64      `json:"id"`
	DatasetID   int64      `json:"dataset_id"`
	SessionID   string     `json:"session_id"`
	TraceID     string     `json:"trace_id,omitempty"`
	AppID       string     `json:"app_id,omitempty"`
	UserID      string     `json:"user_id,omitempty"`
	Title       string     `json:"title"`
	Reason      string     `json:"reason"`
	Note        string     `json:"note,omitempty"`
	Turns       int        `json:"turns"`
	ToolCalls   int        `json:"tool_calls"`
	Complete    bool       `json:"complete"`
	Gaps        []string   `json:"gaps"`
	SourceCost  float64    `json:"source_cost_usd"`
	EventsBytes int        `json:"events_bytes"`
	CreatedAt   time.Time  `json:"created_at"`
	FrozenAt    *time.Time `json:"frozen_at,omitempty"`
}

// NewCase is what a caller gives to add a conversation to a dataset: the
// conversation, or one trace of it, and why.
type NewCase struct {
	SessionID string `json:"session_id"`
	TraceID   string `json:"trace_id"`
	Title     string `json:"title"`
	Reason    string `json:"reason"`
	Note      string `json:"note"`
}

// Store reads and writes datasets.
type Store struct {
	pool *db.Pool
	// MaxEventsBytes caps an uploaded runtime recording (0 = no cap).
	MaxEventsBytes int
	now            func() time.Time
}

func NewStore(pool *db.Pool) *Store { return &Store{pool: pool, now: time.Now} }

func (s *Store) Datasets(ctx context.Context) ([]Dataset, error) {
	if s.pool == nil {
		return nil, errNoPool
	}
	rows, err := s.pool.Query(ctx, `SELECT d.id, d.name, d.description, d.created_ns, d.updated_ns,
			COUNT(c.id), COALESCE(SUM(CASE WHEN c.complete THEN 1 ELSE 0 END), 0), COALESCE(SUM(CASE WHEN c.events_bytes > 0 THEN 1 ELSE 0 END), 0)
		FROM gateway_datasets d LEFT JOIN gateway_dataset_cases c ON c.dataset_id = d.id
		GROUP BY d.id, d.name, d.description, d.created_ns, d.updated_ns
		ORDER BY d.updated_ns DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Dataset{}
	for rows.Next() {
		var d Dataset
		var created, updated int64
		if err := rows.Scan(&d.ID, &d.Name, &d.Description, &created, &updated, &d.Cases, &d.Complete, &d.WithEvents); err != nil {
			return nil, err
		}
		d.CreatedAt, d.UpdatedAt = time.Unix(0, created).UTC(), time.Unix(0, updated).UTC()
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) Dataset(ctx context.Context, id int64) (Dataset, error) {
	all, err := s.Datasets(ctx)
	if err != nil {
		return Dataset{}, err
	}
	for _, d := range all {
		if d.ID == id {
			return d, nil
		}
	}
	return Dataset{}, ErrNotFound
}

func (s *Store) CreateDataset(ctx context.Context, name, description string) (Dataset, error) {
	name, description = strings.TrimSpace(name), strings.TrimSpace(description)
	if name == "" || len(name) > 120 || len(description) > 2000 {
		return Dataset{}, ErrBadInput
	}
	var taken int
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM gateway_datasets WHERE name = $1`, name).Scan(&taken); err != nil {
		return Dataset{}, err
	}
	if taken > 0 {
		return Dataset{}, ErrNameTaken
	}
	now := s.now().UnixNano()
	var id int64
	if err := s.pool.QueryRow(ctx, `INSERT INTO gateway_datasets (name, description, created_ns, updated_ns) VALUES ($1, $2, $3, $3) RETURNING id`,
		name, description, now).Scan(&id); err != nil {
		return Dataset{}, err
	}
	return s.Dataset(ctx, id)
}

func (s *Store) UpdateDataset(ctx context.Context, id int64, name, description *string) (Dataset, error) {
	d, err := s.Dataset(ctx, id)
	if err != nil {
		return d, err
	}
	if name != nil {
		n := strings.TrimSpace(*name)
		if n == "" || len(n) > 120 {
			return d, ErrBadInput
		}
		if n != d.Name {
			var taken int
			if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM gateway_datasets WHERE name = $1`, n).Scan(&taken); err != nil {
				return d, err
			}
			if taken > 0 {
				return d, ErrNameTaken
			}
		}
		d.Name = n
	}
	if description != nil {
		if len(*description) > 2000 {
			return d, ErrBadInput
		}
		d.Description = strings.TrimSpace(*description)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_datasets SET name = $2, description = $3, updated_ns = $4 WHERE id = $1`, id, d.Name, d.Description, s.now().UnixNano()); err != nil {
		return d, err
	}
	return s.Dataset(ctx, id)
}

func (s *Store) DeleteDataset(ctx context.Context, id int64) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM gateway_dataset_cases WHERE dataset_id = $1`, id); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_datasets WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Cases lists a dataset's cases, newest first, beforeID pages.
func (s *Store) Cases(ctx context.Context, dataset, beforeID int64, limit int) ([]CaseInfo, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `SELECT `+caseColumns+` FROM gateway_dataset_cases
		WHERE dataset_id = $1 AND ($2::bigint = 0 OR id < $2::bigint) ORDER BY id DESC LIMIT $3`, dataset, beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CaseInfo{}
	for rows.Next() {
		c, err := scanCase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

const caseColumns = `id, dataset_id, session_id, trace_id, app_id, user_id, title, reason, note, turns, tool_calls, complete, gaps, source_cost_usd, events_bytes, created_ns, frozen_ns`

func scanCase(row pgx.Row) (CaseInfo, error) {
	var c CaseInfo
	var gaps string
	var created int64
	var frozen *int64
	if err := row.Scan(&c.ID, &c.DatasetID, &c.SessionID, &c.TraceID, &c.AppID, &c.UserID, &c.Title, &c.Reason, &c.Note,
		&c.Turns, &c.ToolCalls, &c.Complete, &gaps, &c.SourceCost, &c.EventsBytes, &created, &frozen); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return c, ErrNotFound
		}
		return c, err
	}
	c.Gaps = []string{}
	_ = json.Unmarshal([]byte(gaps), &c.Gaps)
	c.CreatedAt = time.Unix(0, created).UTC()
	if frozen != nil {
		t := time.Unix(0, *frozen).UTC()
		c.FrozenAt = &t
	}
	return c, nil
}

// Case returns a case with its view: the turns as the gateway saw them.
func (s *Store) Case(ctx context.Context, dataset, id int64) (CaseInfo, *Case, error) {
	c, err := scanCase(s.pool.QueryRow(ctx, `SELECT `+caseColumns+` FROM gateway_dataset_cases WHERE dataset_id = $1 AND id = $2`, dataset, id))
	if err != nil {
		return c, nil, err
	}
	var raw []byte
	if err := s.pool.QueryRow(ctx, `SELECT view FROM gateway_dataset_cases WHERE id = $1`, id).Scan(&raw); err != nil {
		return c, nil, err
	}
	if len(raw) == 0 {
		return c, nil, nil
	}
	b, err := gunzip(raw)
	if err != nil {
		return c, nil, err
	}
	var view Case
	if err := json.Unmarshal(b, &view); err != nil {
		return c, nil, err
	}
	return c, &view, nil
}

// AddCase adds a conversation to a dataset and freezes what the gateway kept
// of it. A trace id alone stands for its conversation; with a session id it
// keeps only that turn.
func (s *Store) AddCase(ctx context.Context, dataset int64, in NewCase) (CaseInfo, error) {
	if _, err := s.Dataset(ctx, dataset); err != nil {
		return CaseInfo{}, err
	}
	in.SessionID, in.TraceID = strings.TrimSpace(in.SessionID), strings.TrimSpace(in.TraceID)
	if in.Reason == "" {
		in.Reason = "manual"
	}
	if !Reasons[in.Reason] || (in.SessionID == "" && in.TraceID == "") || len(in.Title) > 200 || len(in.Note) > 4000 {
		return CaseInfo{}, ErrBadInput
	}
	var app, user string
	q := `SELECT COALESCE(MAX(session_id), ''), COALESCE(MAX(app_id), ''), COALESCE(MAX(user_id), '') FROM gateway_trace_spans WHERE `
	var err error
	if in.SessionID == "" {
		err = s.pool.QueryRow(ctx, q+`trace_id = $1`, in.TraceID).Scan(&in.SessionID, &app, &user)
		in.TraceID = ""
	} else {
		var ignored string
		err = s.pool.QueryRow(ctx, q+`session_id = $1`, in.SessionID).Scan(&ignored, &app, &user)
	}
	if err != nil {
		return CaseInfo{}, err
	}
	if root, _, ok := strings.Cut(in.SessionID, "::"); ok {
		in.SessionID = root
	}
	if in.SessionID == "" {
		return CaseInfo{}, ErrNoSession
	}
	var dup int
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM gateway_dataset_cases WHERE dataset_id = $1 AND session_id = $2 AND trace_id = $3`,
		dataset, in.SessionID, in.TraceID).Scan(&dup); err != nil {
		return CaseInfo{}, err
	}
	if dup > 0 {
		return CaseInfo{}, ErrDuplicate
	}
	now := s.now()
	view, snapErr := Snapshot(ctx, s.pool, in.SessionID, now)
	if snapErr != nil && !errors.Is(snapErr, ErrNoContent) {
		return CaseInfo{}, snapErr
	}
	if in.TraceID != "" && snapErr == nil {
		kept := view.Turns[:0]
		for _, t := range view.Turns {
			if t.TraceID == in.TraceID {
				kept = append(kept, t)
			}
		}
		view.Turns = kept
	}
	view.Source.AppID, view.Source.UserID = app, user
	title := strings.TrimSpace(in.Title)
	if title == "" && len(view.Turns) > 0 {
		title = firstLine(view.Turns[0].User, 120)
	}
	gaps := view.Source.Gaps
	if snapErr != nil {
		gaps = []string{"the gateway kept no model call content for this conversation: turn content capture on (TIDE_GATEWAY_TRACES_CONTENT), or upload the runtime's recording"}
	}
	gapsJSON, _ := json.Marshal(nonNil(gaps))
	var viewBlob []byte
	var frozen *int64
	cost := 0.0
	if snapErr == nil && len(view.Turns) > 0 {
		b, _ := json.Marshal(view)
		viewBlob = gzipped(b)
		n := now.UnixNano()
		frozen = &n
		for _, t := range view.Turns {
			cost += t.CostUSD
		}
	}
	complete := snapErr == nil && view.Source.Complete && len(view.Turns) > 0
	var id int64
	err = s.pool.QueryRow(ctx, `INSERT INTO gateway_dataset_cases (dataset_id, session_id, trace_id, app_id, user_id, title, reason, note, turns, tool_calls, complete, gaps, source_cost_usd, view, created_ns, frozen_ns)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16) RETURNING id`,
		dataset, in.SessionID, in.TraceID, app, user, title, in.Reason, strings.TrimSpace(in.Note), len(view.Turns), view.ToolCalls(), complete, string(gapsJSON), cost, viewBlob, now.UnixNano(), frozen).Scan(&id)
	if err != nil {
		return CaseInfo{}, err
	}
	s.touch(ctx, dataset)
	c, _, err := s.Case(ctx, dataset, id)
	return c, err
}

// SetEvents stores the runtime's own recording of a case's conversation (its
// session events, one JSON object per line), which a replay prefers to the
// gateway's view.
func (s *Store) SetEvents(ctx context.Context, dataset, id int64, events []byte) (CaseInfo, error) {
	if s.MaxEventsBytes > 0 && len(events) > s.MaxEventsBytes {
		return CaseInfo{}, ErrTooLarge
	}
	if len(bytes.TrimSpace(events)) == 0 {
		return CaseInfo{}, ErrBadInput
	}
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_dataset_cases SET events = $3, events_bytes = $4, frozen_ns = COALESCE(frozen_ns, $5) WHERE dataset_id = $1 AND id = $2`,
		dataset, id, gzipped(events), len(events), s.now().UnixNano())
	if err != nil {
		return CaseInfo{}, err
	}
	if tag.RowsAffected() == 0 {
		return CaseInfo{}, ErrNotFound
	}
	s.touch(ctx, dataset)
	c, _, err := s.Case(ctx, dataset, id)
	return c, err
}

// Events returns the runtime's recording of a case, or nil when none was uploaded.
func (s *Store) Events(ctx context.Context, dataset, id int64) ([]byte, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT events FROM gateway_dataset_cases WHERE dataset_id = $1 AND id = $2`, dataset, id).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	return gunzip(raw)
}

func (s *Store) DeleteCase(ctx context.Context, dataset, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_dataset_cases WHERE dataset_id = $1 AND id = $2`, dataset, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	s.touch(ctx, dataset)
	return nil
}

func (s *Store) touch(ctx context.Context, dataset int64) {
	_, _ = s.pool.Exec(ctx, `UPDATE gateway_datasets SET updated_ns = $2 WHERE id = $1`, dataset, s.now().UnixNano())
}

func gzipped(b []byte) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, _ = w.Write(b)
	_ = w.Close()
	return buf.Bytes()
}

func gunzip(b []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

func firstLine(s string, max int) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if r := []rune(s); len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return s
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}
