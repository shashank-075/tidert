package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrLeaseLost means Complete/ExtendLease/Fail targeted a job whose claim
// token no longer matches (reclaimed by another worker, or already finished).
var ErrLeaseLost = errors.New("background: lease lost")

type Store struct{ db *gorm.DB }

func New(db *gorm.DB) *Store { return &Store{db: db} }

func (s *Store) DB() *gorm.DB { return s.db }

func (s *Store) Migrate() error { return s.db.AutoMigrate(&Trigger{}, &Job{}, &Run{}) }

type NewJob struct {
	AppID     string
	TriggerID string
	Provider  string
	DedupKey  string
	Payload   []byte
}

func (s *Store) Enqueue(ctx context.Context, n NewJob) (Job, bool, error) {
	job := Job{
		ID:          uuid.NewString(),
		AppID:       n.AppID,
		TriggerID:   n.TriggerID,
		Provider:    n.Provider,
		DedupKey:    n.DedupKey,
		PayloadJSON: string(n.Payload),
		State:       JobPending,
		RunAfter:    time.Now().UTC(),
	}
	res := s.db.WithContext(ctx).
		Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "dedup_key"}}, DoNothing: true}).
		Create(&job)
	if res.Error != nil {
		return Job{}, false, res.Error
	}
	if res.RowsAffected == 1 {
		return job, true, nil
	}

	var existing Job
	if err := s.db.WithContext(ctx).Where("dedup_key = ?", n.DedupKey).First(&existing).Error; err != nil {
		return Job{}, false, err
	}
	return existing, false, nil
}

const claimablePredicate = "(state = ? OR (state = ? AND locked_until < ?)) AND run_after <= ?"

func claimableArgs(now time.Time) []any { return []any{JobPending, JobLeased, now, now} }

func (s *Store) Claim(ctx context.Context, max int, leaseTTL time.Duration) ([]Job, error) {
	if max <= 0 {
		return nil, nil
	}
	now := time.Now().UTC()
	until := now.Add(leaseTTL)
	token := uuid.NewString()

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []string
		sel := tx.Model(&Job{}).
			Where(claimablePredicate, claimableArgs(now)...).
			Order("created_at").Limit(max)
		if tx.Dialector.Name() == "postgres" {
			sel = sel.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"})
		}
		if err := sel.Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		return tx.Model(&Job{}).
			Where("id IN ?", ids).
			Where(claimablePredicate, claimableArgs(now)...).
			Updates(map[string]any{
				"state":        JobLeased,
				"locked_until": until,
				"claim_token":  token,
				"attempts":     gorm.Expr("attempts + 1"),
			}).Error
	})
	if err != nil {
		return nil, err
	}

	var leased []Job
	if err := s.db.WithContext(ctx).
		Where("claim_token = ?", token).Order("created_at").Find(&leased).Error; err != nil {
		return nil, err
	}
	return leased, nil
}

func (s *Store) Complete(ctx context.Context, id, claimToken string) error {
	res := s.db.WithContext(ctx).Model(&Job{}).
		Where("id = ? AND state = ? AND claim_token = ?", id, JobLeased, claimToken).
		Updates(map[string]any{
			"state":        JobDone,
			"locked_until": nil,
			"claim_token":  "",
			"last_error":   "",
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrLeaseLost
	}
	return nil
}

// Fail marks a job failed or re-queues it. When claimToken is non-empty, the
// update only applies if this worker still holds the lease (prevents a slow
// worker from clobbering a reclaimed job). Empty claimToken is the ops/admin
// path (tests, DLQ seeding) and matches any state.
func (s *Store) Fail(ctx context.Context, id, reason string, retryIn time.Duration, claimToken string) error {
	upd := map[string]any{
		"last_error":   reason,
		"locked_until": nil,
		"claim_token":  "",
	}
	if retryIn > 0 {
		upd["state"] = JobPending
		upd["run_after"] = time.Now().UTC().Add(retryIn)
	} else {
		upd["state"] = JobFailed
	}
	q := s.db.WithContext(ctx).Model(&Job{}).Where("id = ?", id)
	if claimToken != "" {
		q = q.Where("state = ? AND claim_token = ?", JobLeased, claimToken)
	}
	res := q.Updates(upd)
	if res.Error != nil {
		return res.Error
	}
	if claimToken != "" && res.RowsAffected == 0 {
		return ErrLeaseLost
	}
	return nil
}

// ExtendLease pushes locked_until forward for the worker that still owns the
// claim. Used as a heartbeat so long WaitForReply turns are not reclaimed.
func (s *Store) ExtendLease(ctx context.Context, id, claimToken string, ttl time.Duration) error {
	if ttl <= 0 {
		return errors.New("background: extend lease ttl must be positive")
	}
	res := s.db.WithContext(ctx).Model(&Job{}).
		Where("id = ? AND state = ? AND claim_token = ?", id, JobLeased, claimToken).
		Update("locked_until", time.Now().UTC().Add(ttl))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrLeaseLost
	}
	return nil
}

func (s *Store) Get(ctx context.Context, id string) (Job, error) {
	var j Job
	err := s.db.WithContext(ctx).Where("id = ?", id).First(&j).Error
	return j, err
}

type Counts struct {
	Pending int64 `json:"pending"`
	Leased  int64 `json:"leased"`
	Done    int64 `json:"done"`
	Failed  int64 `json:"failed"`
}

func (s *Store) Counts(ctx context.Context) (Counts, error) {
	var rows []struct {
		State JobState
		N     int64
	}
	if err := s.db.WithContext(ctx).Model(&Job{}).
		Select("state, count(*) as n").Group("state").Scan(&rows).Error; err != nil {
		return Counts{}, err
	}
	var c Counts
	for _, r := range rows {
		switch r.State {
		case JobPending:
			c.Pending = r.N
		case JobLeased:
			c.Leased = r.N
		case JobDone:
			c.Done = r.N
		case JobFailed:
			c.Failed = r.N
		}
	}
	return c, nil
}

func (s *Store) UpsertTrigger(ctx context.Context, t *Trigger) error {
	if t.ID == "" {
		t.ID = uuid.NewString()
	}
	return s.db.WithContext(ctx).
		Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, UpdateAll: true}).
		Create(t).Error
}

func (s *Store) GetTrigger(ctx context.Context, id string) (Trigger, error) {
	var t Trigger
	err := s.db.WithContext(ctx).Where("id = ?", id).First(&t).Error
	return t, err
}

func (s *Store) ListTriggers(ctx context.Context, appID string) ([]Trigger, error) {
	q := s.db.WithContext(ctx).Where("enabled = ? AND app_paused = ?", true, false)
	if appID != "" {
		q = q.Where("app_id = ?", appID)
	}
	var out []Trigger
	return out, q.Order("created_at").Find(&out).Error
}

func (s *Store) SetCursor(ctx context.Context, triggerID, cursor string) error {
	return s.db.WithContext(ctx).Model(&Trigger{}).
		Where("id = ?", triggerID).Update("cursor", cursor).Error
}

func (s *Store) SetAppPaused(ctx context.Context, appID string, paused bool) error {
	return s.db.WithContext(ctx).Model(&Trigger{}).Where("app_id = ?", appID).Update("app_paused", paused).Error
}
