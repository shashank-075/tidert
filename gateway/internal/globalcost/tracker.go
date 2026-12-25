// Package globalcost enforces an org-wide spend ceiling. When the
// running daily / monthly cost reaches the configured cap the gateway
// short-circuits with HTTP 402 BEFORE dispatching anything upstream.
//
// Allow is one atomic load when no cap is set. Record only adds in memory:
// every syncEvery, each instance adds what it spent to its own row of
// gateway_global_cost and reads the total of all the instances.
package globalcost

import (
	"context"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/safego"
)

// Period is the rollover window. Anything other than "daily" is
// treated as "monthly".
type Period string

const (
	PeriodDaily   Period = "daily"
	PeriodMonthly Period = "monthly"
)

func ParsePeriod(s string) Period {
	if s == string(PeriodDaily) {
		return PeriodDaily
	}
	return PeriodMonthly
}

type Tracker struct {
	// cap is the dollar ceiling, packed as math.Float64bits in a
	// uint64. Atomic so SetCap() (called from the admin endpoint) is
	// race-free against concurrent Allow()/Record() on the hot path.
	cap atomic.Uint64
	// period is held as a string pointer so it can be swapped atomically
	// when the operator flips daily↔monthly via the admin endpoint.
	// Wrapped in atomic.Pointer to keep reads lock-free.
	period atomic.Pointer[Period]
	pool   *db.Pool

	// spent holds the running total of the current period, packed as
	// uint64 (math.Float64bits). Lock-free read in Allow().
	spent       atomic.Uint64
	periodStart atomic.Int64 // unix seconds

	// mu guards pending and every change of spent and periodStart.
	mu      sync.Mutex
	pending map[window]float64

	// syncMu guards rows, the row this instance adds to in each period.
	syncMu sync.Mutex
	rows   map[window]int64
}

// window is one period: its kind and when it started.
type window struct {
	period Period
	start  int64
}

// syncEvery is how often an instance shares its spending with the others.
const syncEvery = 5 * time.Second

// New constructs a tracker. capUSD <= 0 disables enforcement but the
// tracker is still returned and operable (e.g. SetCap from the admin
// endpoint can enable it at runtime).
func New(capUSD float64, period Period, pool *db.Pool) *Tracker {
	t := &Tracker{pool: pool, pending: map[window]float64{}, rows: map[window]int64{}}
	t.cap.Store(math.Float64bits(capUSD))
	t.period.Store(&period)
	t.periodStart.Store(periodStart(time.Now().UTC(), period).Unix())
	return t
}

// Period returns the current rollover window.
func (t *Tracker) Period() Period {
	if t == nil {
		return PeriodMonthly
	}
	if p := t.period.Load(); p != nil {
		return *p
	}
	return PeriodMonthly
}

// PeriodStart returns the wall-clock start of the current period.
func (t *Tracker) PeriodStart() time.Time {
	if t == nil {
		return time.Time{}
	}
	return time.Unix(t.periodStart.Load(), 0).UTC()
}

// SetCap mutates the cap and optionally the period. Pass capUSD <= 0
// to disable enforcement (Allow() reverts to always-true). Changing
// the period resets the running total because the counting basis has
// changed (a daily counter is meaningless against a monthly cap).
// The new value is also persisted into gateway_runtime_settings so it
// survives restart; peers pick it up on the next runtime_settings
// notify sweep.
func (t *Tracker) SetCap(ctx context.Context, capUSD float64, p Period) error {
	if t == nil {
		return nil
	}
	if capUSD < 0 {
		capUSD = 0
	}
	oldPeriod := t.Period()
	t.cap.Store(math.Float64bits(capUSD))
	if p != oldPeriod {
		t.mu.Lock()
		t.period.Store(&p)
		t.spent.Store(0)
		t.periodStart.Store(periodStart(time.Now().UTC(), p).Unix())
		t.mu.Unlock()
		log.Info().Str("from", string(oldPeriod)).Str("to", string(p)).Msg("global cost tracker period changed (spent reset)")
	}
	if t.pool != nil {
		if _, err := t.pool.Exec(ctx, `
			INSERT INTO gateway_runtime_settings (key, value, updated_at)
			VALUES ('global_cost_cap_usd', $1::jsonb, NOW())
			ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=NOW()
		`, capUSD); err != nil {
			return err
		}
		if _, err := t.pool.Exec(ctx, `
			INSERT INTO gateway_runtime_settings (key, value, updated_at)
			VALUES ('global_cost_period', $1::jsonb, NOW())
			ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=NOW()
		`, `"`+string(p)+`"`); err != nil {
			return err
		}
	}
	log.Info().Float64("cap_usd", capUSD).Str("period", string(p)).Msg("global cost tracker cap updated")
	return nil
}

// Allow reports whether the next request can proceed. Returns
// (allowed, spent, cap). When cap <= 0 the tracker is disabled and
// allowed is always true.
func (t *Tracker) Allow() (bool, float64, float64) {
	if t == nil {
		return true, 0, 0
	}
	cap := math.Float64frombits(t.cap.Load())
	if cap <= 0 {
		return true, 0, 0
	}
	t.rolloverIfNeeded(time.Now().UTC())
	spent := math.Float64frombits(t.spent.Load())
	return spent < cap, spent, cap
}

// Record adds a charge to the running total, in memory only.
func (t *Tracker) Record(costUSD float64) {
	if t == nil || costUSD <= 0 {
		return
	}
	t.rolloverIfNeeded(time.Now().UTC())
	t.mu.Lock()
	defer t.mu.Unlock()
	t.spent.Store(math.Float64bits(math.Float64frombits(t.spent.Load()) + costUSD))
	if t.pool != nil {
		t.pending[t.windowLocked()] += costUSD
	}
}

func (t *Tracker) windowLocked() window {
	return window{t.Period(), t.periodStart.Load()}
}

// Spent returns the current running total. Cheap read.
func (t *Tracker) Spent() float64 {
	if t == nil {
		return 0
	}
	return math.Float64frombits(t.spent.Load())
}

// Cap returns the configured cap (0 = disabled).
func (t *Tracker) Cap() float64 {
	if t == nil {
		return 0
	}
	return math.Float64frombits(t.cap.Load())
}

// Hydrate restores the running total from the DB at boot. Also pulls
// the dashboard-stored cap + period from gateway_runtime_settings so
// admin changes survive restarts. Safe to call before Start.
func (t *Tracker) Hydrate(ctx context.Context) error {
	if t == nil || t.pool == nil {
		return nil
	}
	// Step 1: pull admin-stored cap + period (if present) and apply
	// BEFORE summing the spent rows so the period filter matches the
	// freshly-loaded period.
	var capVal *float64
	_ = t.pool.QueryRow(ctx, `
		SELECT (value)::float8
		FROM gateway_runtime_settings WHERE key = 'global_cost_cap_usd'
	`).Scan(&capVal)
	if capVal != nil && *capVal >= 0 {
		t.cap.Store(math.Float64bits(*capVal))
	}
	var periodVal *string
	_ = t.pool.QueryRow(ctx, `
		SELECT (value #>> '{}')::text
		FROM gateway_runtime_settings WHERE key = 'global_cost_period'
	`).Scan(&periodVal)
	if periodVal != nil {
		p := ParsePeriod(*periodVal)
		t.period.Store(&p)
		t.periodStart.Store(periodStart(time.Now().UTC(), p).Unix())
	}
	// Step 2: sum the spent rows for the active period.
	ps := time.Unix(t.periodStart.Load(), 0).UTC()
	var spent float64
	err := t.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(cost_usd), 0)
		FROM gateway_global_cost
		WHERE period = $1 AND period_start = $2
	`, string(t.Period()), ps).Scan(&spent)
	if err != nil {
		return err
	}
	t.spent.Store(math.Float64bits(spent))
	log.Info().
		Float64("spent_usd", spent).
		Float64("cap_usd", t.Cap()).
		Str("period", string(t.Period())).
		Time("period_start", ps).
		Msg("global cost tracker hydrated from db")
	return nil
}

func (t *Tracker) rolloverIfNeeded(now time.Time) {
	p := t.Period()
	currStart := time.Unix(t.periodStart.Load(), 0).UTC()
	expectedStart := periodStart(now, p)
	if !expectedStart.After(currStart) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	// Re-check under lock.
	currStart = time.Unix(t.periodStart.Load(), 0).UTC()
	expectedStart = periodStart(now, p)
	if !expectedStart.After(currStart) {
		return
	}
	t.spent.Store(0)
	t.periodStart.Store(expectedStart.Unix())
	log.Info().
		Time("new_period_start", expectedStart).
		Str("period", string(p)).
		Msg("global cost tracker rolled over")
}

// Start shares the spending with the other instances until ctx ends.
func (t *Tracker) Start(ctx context.Context) {
	if t == nil || t.pool == nil {
		return
	}
	safego.GoForever(ctx, "globalcost.sync", func() {
		tick := time.NewTicker(syncEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if err := t.Sync(ctx); err != nil {
					log.Warn().Err(err).Msg("global cost not shared; trying again")
				}
			}
		}
	})
}

// Sync writes what this instance spent since the last call. When a cap is set
// it also reads the total of all the instances.
func (t *Tracker) Sync(ctx context.Context) error {
	if t == nil || t.pool == nil {
		return nil
	}
	t.syncMu.Lock()
	defer t.syncMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	t.mu.Lock()
	taken := t.pending
	t.pending = map[window]float64{}
	t.mu.Unlock()
	for w, usd := range taken {
		if err := t.add(ctx, w, usd); err != nil {
			t.mu.Lock()
			for w, usd := range taken {
				t.pending[w] += usd
			}
			t.mu.Unlock()
			return err
		}
		delete(taken, w)
	}
	if t.Cap() <= 0 {
		return nil
	}

	t.mu.Lock()
	w := t.windowLocked()
	t.mu.Unlock()
	total, err := t.total(ctx, w)
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if w == t.windowLocked() {
		t.spent.Store(math.Float64bits(total + t.pending[w]))
	}
	return nil
}

func (t *Tracker) add(ctx context.Context, w window, usd float64) error {
	if id, ok := t.rows[w]; ok {
		err := t.pool.QueryRow(ctx, `
			UPDATE gateway_global_cost SET cost_usd = cost_usd + $2, recorded_at = NOW()
			WHERE id = $1 RETURNING id
		`, id, usd).Scan(&id)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	var id int64
	err := t.pool.QueryRow(ctx, `
		INSERT INTO gateway_global_cost (period, period_start, cost_usd, recorded_at)
		VALUES ($1, $2, $3, NOW()) RETURNING id
	`, string(w.period), time.Unix(w.start, 0).UTC(), usd).Scan(&id)
	if err != nil {
		return err
	}
	t.rows[w] = id
	return nil
}

func (t *Tracker) total(ctx context.Context, w window) (float64, error) {
	var usd float64
	err := t.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(cost_usd), 0)::float8
		FROM gateway_global_cost
		WHERE period = $1 AND period_start = $2
	`, string(w.period), time.Unix(w.start, 0).UTC()).Scan(&usd)
	return usd, err
}

func periodStart(t time.Time, p Period) time.Time {
	t = t.UTC()
	if p == PeriodDaily {
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	}
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}
