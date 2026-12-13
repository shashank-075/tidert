// Package evals runs a dataset's conversations again on another version of an
// agent and compares each with its original. The gateway keeps the runs and
// their results; a runner next to the runtime under test claims a run, plays
// its cases and reports back, so the gateway never calls a runtime.
package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tidert/tidert/gateway/internal/datasets"
	"github.com/tidert/tidert/gateway/internal/db"
)

var (
	ErrNotFound = errors.New("evals: not found")
	ErrBadInput = errors.New("evals: bad input")
	ErrNoCases  = errors.New("evals: the dataset has no case")
	ErrFinished = errors.New("evals: the run is over")
)

// Run statuses.
const (
	StatusQueued  = "queued"
	StatusRunning = "running"
	StatusDone    = "done"
	StatusStopped = "stopped"
	StatusFailed  = "failed"
)

// Case statuses.
const (
	CasePending = "pending"
	CaseRunning = "running"
	CaseDone    = "done"
	CaseFailed  = "failed"
	CaseSkipped = "skipped"
)

// Run is one replay of a dataset's cases on a version of the agent.
type Run struct {
	ID            int64      `json:"id"`
	DatasetID     int64      `json:"dataset_id"`
	DatasetName   string     `json:"dataset_name"`
	Name          string     `json:"name"`
	Mode          string     `json:"mode"`
	Model         string     `json:"model,omitempty"`
	FromMessage   int        `json:"from_message"`
	Messages      int        `json:"messages"`
	BudgetUSD     float64    `json:"budget_usd"`
	EstimateUSD   float64    `json:"estimate_usd"`
	SpentUSD      float64    `json:"spent_usd"`
	Status        string     `json:"status"`
	StopRequested bool       `json:"stop_requested"`
	Error         string     `json:"error,omitempty"`
	Runner        string     `json:"runner,omitempty"`
	CreatedBy     string     `json:"created_by,omitempty"`
	Cases         int        `json:"cases"`
	Done          int        `json:"done"`
	Failed        int        `json:"failed"`
	Experiment    string     `json:"experiment"`
	CreatedAt     time.Time  `json:"created_at"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
}

// Result is one case of a run.
type Result struct {
	CaseID           int64          `json:"case_id"`
	Position         int            `json:"position"`
	Title            string         `json:"title"`
	SourceSessionID  string         `json:"source_session_id"`
	EstimateUSD      float64        `json:"estimate_usd"`
	Status           string         `json:"status"`
	ReplaySessionID  string         `json:"replay_session_id,omitempty"`
	SpentUSD         float64        `json:"spent_usd"`
	Verdicts         map[string]int `json:"verdicts"`
	Matches          map[string]int `json:"matches"`
	MessageStarts    []int64        `json:"message_starts,omitempty"`
	MessageDurations []int64        `json:"message_durations_ms,omitempty"`
	Error            string         `json:"error,omitempty"`
	StartedAt        *time.Time     `json:"started_at,omitempty"`
	FinishedAt       *time.Time     `json:"finished_at,omitempty"`
}

// NewRun is what an administrator asks for.
type NewRun struct {
	DatasetID   int64   `json:"dataset_id"`
	Name        string  `json:"name"`
	Mode        string  `json:"mode"`
	Model       string  `json:"model"`
	FromMessage int     `json:"from_message"`
	Messages    int     `json:"messages"`
	BudgetUSD   float64 `json:"budget_usd"`
}

// Store reads and writes runs.
type Store struct {
	pool     *db.Pool
	datasets *datasets.Store
	now      func() time.Time
}

func NewStore(pool *db.Pool, ds *datasets.Store) *Store {
	return &Store{pool: pool, datasets: ds, now: time.Now}
}

// Experiment names the gateway experiment a run's replays and their
// originals join, so the Experiments page compares them too.
func Experiment(runID int64) string { return fmt.Sprintf("eval-%d", runID) }

// Variant names a run's replays in its experiment.
func Variant(model string) string {
	if model == "" {
		return "replay"
	}
	return model
}

func (s *Store) validate(in NewRun) error {
	if in.DatasetID < 1 || (in.Mode != "live" && in.Mode != "recorded") || in.Messages < 0 || in.FromMessage < 0 || in.BudgetUSD <= 0 || len(in.Name) > 200 || len(in.Model) > 200 {
		return ErrBadInput
	}
	return nil
}

// Create queues a run of every case of a dataset, with its estimate.
func (s *Store) Create(ctx context.Context, in NewRun, by string) (Run, error) {
	if err := s.validate(in); err != nil {
		return Run{}, err
	}
	in.FromMessage = max(in.FromMessage, 1)
	est, err := s.Estimate(ctx, in.DatasetID, in.Model, in.FromMessage, in.Messages)
	if err != nil {
		return Run{}, err
	}
	if len(est.Cases) == 0 {
		return Run{}, ErrNoCases
	}
	now := s.now().UnixNano()
	var id int64
	if err := s.pool.QueryRow(ctx, `INSERT INTO gateway_eval_runs (dataset_id, name, mode, model, from_message, messages, budget_usd, estimate_usd, status, created_by, created_ns)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) RETURNING id`,
		in.DatasetID, strings.TrimSpace(in.Name), in.Mode, strings.TrimSpace(in.Model), in.FromMessage, in.Messages, in.BudgetUSD, est.TotalUSD, StatusQueued, by, now).Scan(&id); err != nil {
		return Run{}, err
	}
	for i, c := range est.Cases {
		if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_eval_results (run_id, case_id, position, title, source_session_id, estimate_usd, status) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			id, c.CaseID, i+1, c.Title, c.SessionID, c.USD, CasePending); err != nil {
			return Run{}, err
		}
	}
	r, _, err := s.Get(ctx, id)
	return r, err
}

const runColumns = `r.id, r.dataset_id, COALESCE(d.name, ''), r.name, r.mode, r.model, r.from_message, r.messages, r.budget_usd, r.estimate_usd, r.status, r.stop_requested, r.error, r.runner, r.created_by, r.created_ns, r.started_ns, r.finished_ns,
	(SELECT COUNT(*) FROM gateway_eval_results x WHERE x.run_id = r.id),
	(SELECT COUNT(*) FROM gateway_eval_results x WHERE x.run_id = r.id AND x.status = 'done'),
	(SELECT COUNT(*) FROM gateway_eval_results x WHERE x.run_id = r.id AND x.status = 'failed')`

func scanRun(row pgx.Row) (Run, error) {
	var r Run
	var created int64
	var started, finished *int64
	if err := row.Scan(&r.ID, &r.DatasetID, &r.DatasetName, &r.Name, &r.Mode, &r.Model, &r.FromMessage, &r.Messages, &r.BudgetUSD, &r.EstimateUSD, &r.Status, &r.StopRequested, &r.Error, &r.Runner, &r.CreatedBy,
		&created, &started, &finished, &r.Cases, &r.Done, &r.Failed); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return r, ErrNotFound
		}
		return r, err
	}
	r.CreatedAt = time.Unix(0, created).UTC()
	r.StartedAt, r.FinishedAt = nsTime(started), nsTime(finished)
	r.Experiment = Experiment(r.ID)
	return r, nil
}

func nsTime(ns *int64) *time.Time {
	if ns == nil {
		return nil
	}
	t := time.Unix(0, *ns).UTC()
	return &t
}

// List returns runs newest first, beforeID pages.
func (s *Store) List(ctx context.Context, beforeID int64, limit int) ([]Run, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `SELECT `+runColumns+` FROM gateway_eval_runs r LEFT JOIN gateway_datasets d ON d.id = r.dataset_id
		WHERE ($1::bigint = 0 OR r.id < $1::bigint) ORDER BY r.id DESC LIMIT $2`, beforeID, limit)
	if err != nil {
		return nil, err
	}
	var out []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		_, results, err := s.Get(ctx, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].SpentUSD = spentOf(results)
	}
	if out == nil {
		out = []Run{}
	}
	return out, nil
}

func spentOf(results []Result) float64 {
	t := 0.0
	for _, r := range results {
		t += r.SpentUSD
	}
	return t
}

// Get returns a run and its results, each with what the gateway measured for
// its replay.
func (s *Store) Get(ctx context.Context, id int64) (Run, []Result, error) {
	r, err := scanRun(s.pool.QueryRow(ctx, `SELECT `+runColumns+` FROM gateway_eval_runs r LEFT JOIN gateway_datasets d ON d.id = r.dataset_id WHERE r.id = $1`, id))
	if err != nil {
		return r, nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT case_id, position, title, source_session_id, estimate_usd, status, replay_session_id, message_starts, message_durations, verdicts, matches, error, started_ns, finished_ns
		FROM gateway_eval_results WHERE run_id = $1 ORDER BY position`, id)
	if err != nil {
		return r, nil, err
	}
	var results []Result
	for rows.Next() {
		var x Result
		var starts, durations, verdicts, matches string
		var started, finished *int64
		if err := rows.Scan(&x.CaseID, &x.Position, &x.Title, &x.SourceSessionID, &x.EstimateUSD, &x.Status, &x.ReplaySessionID, &starts, &durations, &verdicts, &matches, &x.Error, &started, &finished); err != nil {
			rows.Close()
			return r, nil, err
		}
		_ = json.Unmarshal([]byte(starts), &x.MessageStarts)
		_ = json.Unmarshal([]byte(durations), &x.MessageDurations)
		x.Verdicts, x.Matches = map[string]int{}, map[string]int{}
		_ = json.Unmarshal([]byte(verdicts), &x.Verdicts)
		_ = json.Unmarshal([]byte(matches), &x.Matches)
		x.StartedAt, x.FinishedAt = nsTime(started), nsTime(finished)
		results = append(results, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return r, nil, err
	}
	for i := range results {
		if results[i].ReplaySessionID == "" {
			continue
		}
		if err := s.pool.QueryRow(ctx, `SELECT COALESCE(SUM(total_cost_usd), 0)::float8 FROM gateway_usage_events WHERE external_sid = $1 OR external_sid LIKE $2 ESCAPE '\'`,
			results[i].ReplaySessionID, subSessions(results[i].ReplaySessionID)).Scan(&results[i].SpentUSD); err != nil {
			return r, nil, err
		}
	}
	r.SpentUSD = spentOf(results)
	if results == nil {
		results = []Result{}
	}
	return r, results, nil
}

func subSessions(sid string) string {
	return strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(sid) + "::%"
}

// RequestStop asks the runner to stop before its next case.
func (s *Store) RequestStop(ctx context.Context, id int64) (Run, error) {
	now := s.now().UnixNano()
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_eval_runs SET stop_requested = true,
		status = CASE WHEN status = 'queued' THEN 'stopped' ELSE status END,
		finished_ns = CASE WHEN status = 'queued' THEN $2::bigint ELSE finished_ns END
		WHERE id = $1`, id, now); err != nil {
		return Run{}, err
	}
	r, _, err := s.Get(ctx, id)
	return r, err
}

// Claim gives the oldest queued run to a runner, or nothing.
func (s *Store) Claim(ctx context.Context, runner string) (*Run, []Result, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `UPDATE gateway_eval_runs SET status = 'running', runner = $1, started_ns = $2
		WHERE id = (SELECT id FROM gateway_eval_runs WHERE status = 'queued' ORDER BY id LIMIT 1) AND status = 'queued'
		RETURNING id`, runner, s.now().UnixNano()).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	r, results, err := s.Get(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	return &r, results, nil
}

func (s *Store) running(ctx context.Context, run int64) (Run, error) {
	r, _, err := s.Get(ctx, run)
	if err != nil {
		return r, err
	}
	if r.Status != StatusRunning {
		return r, ErrFinished
	}
	return r, nil
}

// CaseStarted records the conversation a case's replay runs in, and puts it
// and its original in the run's experiment.
func (s *Store) CaseStarted(ctx context.Context, run, caseID int64, replaySession string) error {
	r, err := s.running(ctx, run)
	if err != nil {
		return err
	}
	if strings.TrimSpace(replaySession) == "" {
		return ErrBadInput
	}
	var source string
	if err := s.pool.QueryRow(ctx, `SELECT source_session_id FROM gateway_eval_results WHERE run_id = $1 AND case_id = $2`, run, caseID).Scan(&source); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if _, err := s.pool.Exec(ctx, `UPDATE gateway_eval_results SET status = 'running', replay_session_id = $3, started_ns = $4 WHERE run_id = $1 AND case_id = $2`,
		run, caseID, replaySession, s.now().UnixNano()); err != nil {
		return err
	}
	exp := Experiment(run)
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_experiment_sessions (experiment, session_id, variant, source_session_id) VALUES ($1, $2, $3, $4)
		ON CONFLICT (experiment, session_id) DO UPDATE SET variant = excluded.variant, source_session_id = excluded.source_session_id`,
		exp, replaySession, Variant(r.Model), source); err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO gateway_experiment_sessions (experiment, session_id, variant, source_session_id) VALUES ($1, $2, 'original', NULL)
		ON CONFLICT (experiment, session_id) DO NOTHING`, exp, source)
	return err
}

// CaseOutcome is what a runner reports when a case ends.
type CaseOutcome struct {
	Status           string         `json:"status"`
	MessageStarts    []int64        `json:"message_starts"`
	MessageDurations []int64        `json:"message_durations_ms"`
	Verdicts         map[string]int `json:"verdicts"`
	Matches          map[string]int `json:"matches"`
	Error            string         `json:"error"`
}

func (s *Store) CaseFinished(ctx context.Context, run, caseID int64, out CaseOutcome) error {
	if _, err := s.running(ctx, run); err != nil {
		return err
	}
	if out.Status != CaseDone && out.Status != CaseFailed && out.Status != CaseSkipped {
		return ErrBadInput
	}
	starts, _ := json.Marshal(nonNilInts(out.MessageStarts))
	durations, _ := json.Marshal(nonNilInts(out.MessageDurations))
	verdicts, _ := json.Marshal(nonNilMap(out.Verdicts))
	matches, _ := json.Marshal(nonNilMap(out.Matches))
	tag, err := s.pool.Exec(ctx, `UPDATE gateway_eval_results SET status = $3, message_starts = $4, message_durations = $5, verdicts = $6, matches = $7, error = $8, finished_ns = $9 WHERE run_id = $1 AND case_id = $2`,
		run, caseID, out.Status, string(starts), string(durations), string(verdicts), string(matches), out.Error, s.now().UnixNano())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Finish ends a run.
func (s *Store) Finish(ctx context.Context, run int64, status, errText string) error {
	if status != StatusDone && status != StatusStopped && status != StatusFailed {
		return ErrBadInput
	}
	if _, err := s.running(ctx, run); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `UPDATE gateway_eval_runs SET status = $2, error = $3, finished_ns = $4 WHERE id = $1`, run, status, errText, s.now().UnixNano())
	return err
}

// Source returns what a runner replays for a case: the runtime's recording
// when one was uploaded, else the turns the gateway froze.
func (s *Store) Source(ctx context.Context, run, caseID int64) ([]byte, string, error) {
	if _, err := s.running(ctx, run); err != nil {
		return nil, "", err
	}
	var dataset int64
	if err := s.pool.QueryRow(ctx, `SELECT r.dataset_id FROM gateway_eval_runs r JOIN gateway_eval_results x ON x.run_id = r.id WHERE r.id = $1 AND x.case_id = $2`, run, caseID).Scan(&dataset); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", ErrNotFound
		}
		return nil, "", err
	}
	events, err := s.datasets.Events(ctx, dataset, caseID)
	if err != nil {
		return nil, "", err
	}
	if events != nil {
		return events, "application/x-ndjson", nil
	}
	_, view, err := s.datasets.Case(ctx, dataset, caseID)
	if err != nil {
		return nil, "", err
	}
	if view == nil {
		return nil, "", ErrNotFound
	}
	b, err := json.Marshal(view)
	return b, "application/json", err
}

func nonNilInts(v []int64) []int64 {
	if v == nil {
		return []int64{}
	}
	return v
}

func nonNilMap(m map[string]int) map[string]int {
	if m == nil {
		return map[string]int{}
	}
	return m
}
