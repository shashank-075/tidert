package quota

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"github.com/tidert/tidert/gateway/internal/db"
)

const registryUserShardCount = 256

var registryShardSeed = maphash.MakeSeed()

type planRecord struct {
	ID        string
	Name      string
	IsDefault bool
	Quota     *Definition
}

type planSnapshot struct {
	plans     map[string]*planRecord
	defaultID string
	loaded    time.Time
	gen       uint64
}

type userPlanRecord struct {
	UserID      string
	PlanID      string
	Override    *Definition
	Effective   *Definition
	ExtraUsage  []byte
	OverrideRaw []byte
	HasOverride bool
	CachedAt    time.Time
}

type resolvedUserPlan struct {
	gen uint64
	rec userPlanRecord
}

type userEntry struct {
	hasRow      bool
	planID      string
	override    *Definition
	extra       *Definition
	overrideRaw []byte
	extraRaw    []byte
	fetched     time.Time
	resolved    atomic.Pointer[resolvedUserPlan]
	lastUsed    atomic.Int64
	refreshing  atomic.Bool
}

type registryUserShard struct {
	mu    sync.RWMutex
	users map[string]*userEntry
	sf    singleflight.Group
}

type Registry struct {
	pool *db.Pool

	mu          sync.RWMutex
	plans       map[string]*planRecord
	defaultID   string
	gen         uint64
	plansLoaded time.Time
	planSnap    atomic.Pointer[planSnapshot]

	userShards [registryUserShardCount]registryUserShard

	reloading atomic.Bool
	userTTL   time.Duration
	plansTTL  time.Duration

	testProjectOwner func(id string) (string, bool)
}

func NewRegistry(pool *db.Pool, userTTL, plansTTL time.Duration) *Registry {
	if userTTL <= 0 {
		userTTL = 60 * time.Second
	}
	if plansTTL <= 0 {
		plansTTL = 5 * time.Minute
	}
	r := &Registry{
		pool:     pool,
		plans:    make(map[string]*planRecord),
		userTTL:  userTTL,
		plansTTL: plansTTL,
	}
	for i := range r.userShards {
		r.userShards[i].users = make(map[string]*userEntry)
	}
	return r
}

func (r *Registry) userShard(userID string) *registryUserShard {
	return &r.userShards[maphash.String(registryShardSeed, userID)&(registryUserShardCount-1)]
}

func (r *Registry) hasCachedUser(userID string) bool {
	sh := r.userShard(userID)
	sh.mu.RLock()
	_, ok := sh.users[userID]
	sh.mu.RUnlock()
	return ok
}

func (r *Registry) currentPlans() *planSnapshot {
	if snap := r.planSnap.Load(); snap != nil {
		return snap
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if snap := r.planSnap.Load(); snap != nil {
		return snap
	}
	if r.plansLoaded.IsZero() {
		return nil
	}
	def := r.defaultID
	if def == "" {
		for id, p := range r.plans {
			if p != nil && p.IsDefault {
				def = id
				break
			}
		}
		r.defaultID = def
	}
	cp := make(map[string]*planRecord, len(r.plans))
	for k, v := range r.plans {
		cp[k] = v
	}
	snap := &planSnapshot{
		plans:     cp,
		defaultID: def,
		loaded:    r.plansLoaded,
		gen:       r.gen,
	}
	r.planSnap.Store(snap)
	return snap
}

func (r *Registry) ensurePlansFresh(ctx context.Context) (*planSnapshot, error) {
	snap := r.currentPlans()
	if snap == nil {
		if err := r.ReloadPlans(ctx); err != nil {
			return nil, err
		}
		return r.currentPlans(), nil
	}
	if time.Since(snap.loaded) >= r.plansTTL && r.reloading.CompareAndSwap(false, true) {
		go func() {
			defer r.reloading.Store(false)
			bctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = r.ReloadPlans(bctx)
		}()
	}
	return snap, nil
}

func (r *Registry) ReloadPlans(ctx context.Context) error {
	rows, err := r.pool.Query(ctx, `
		SELECT id, name, is_default, COALESCE(quota_def, '{}'::jsonb)
		FROM gateway_plans
		WHERE archived_at IS NULL
	`)
	if err != nil {
		return fmt.Errorf("quota: load plans: %w", err)
	}
	defer rows.Close()

	plans := make(map[string]*planRecord, 16)
	var def string
	for rows.Next() {
		var id, name string
		var isDef bool
		var quotaBytes []byte
		if err := rows.Scan(&id, &name, &isDef, &quotaBytes); err != nil {
			return err
		}
		q, perr := ParseDefinition(quotaBytes)
		if perr != nil {
			return perr
		}
		plans[id] = &planRecord{ID: id, Name: name, IsDefault: isDef, Quota: q}
		if isDef {
			def = id
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	now := time.Now()
	r.mu.Lock()
	r.plans = plans
	r.defaultID = def
	r.plansLoaded = now
	r.gen++
	snap := &planSnapshot{
		plans:     plans,
		defaultID: def,
		loaded:    now,
		gen:       r.gen,
	}
	r.planSnap.Store(snap)
	r.mu.Unlock()
	return nil
}

func (r *Registry) InvalidateUser(userID string) {
	if userID == "" {
		return
	}
	sh := r.userShard(userID)
	sh.mu.Lock()
	delete(sh.users, userID)
	sh.mu.Unlock()
}

func (r *Registry) InvalidateAllUsers() {
	for i := range r.userShards {
		sh := &r.userShards[i]
		sh.mu.Lock()
		sh.users = make(map[string]*userEntry)
		sh.mu.Unlock()
	}
}

func (r *Registry) Sweep(maxIdle time.Duration) int {
	cutoff := time.Now().Add(-maxIdle).UnixNano()
	n := 0
	for i := range r.userShards {
		sh := &r.userShards[i]
		sh.mu.Lock()
		for id, e := range sh.users {
			if e.lastUsed.Load() < cutoff {
				delete(sh.users, id)
				n++
			}
		}
		sh.mu.Unlock()
	}
	return n
}

func (r *Registry) ResolveForUser(ctx context.Context, userID string) (*Definition, string, error) {
	if IsProjectIdentity(userID) {
		owner, ok := "", false
		if r.testProjectOwner != nil {
			owner, ok = r.testProjectOwner(userID)
		}
		if !ok {
			return nil, "", nil
		}
		userID = owner
	}
	snap, err := r.ensurePlansFresh(ctx)
	if err != nil {
		return nil, "", err
	}

	now := time.Now()
	sh := r.userShard(userID)
	sh.mu.RLock()
	e := sh.users[userID]
	sh.mu.RUnlock()

	if e == nil {
		val, ferr, _ := sh.sf.Do(userID, func() (any, error) {
			sh.mu.RLock()
			existing := sh.users[userID]
			sh.mu.RUnlock()
			if existing != nil {
				return existing, nil
			}
			fresh, qerr := r.fetchUser(ctx, userID, snap)
			if qerr != nil {
				return nil, qerr
			}
			sh.mu.Lock()
			if cur := sh.users[userID]; cur != nil && !cur.fetched.Before(fresh.fetched) {
				existing = cur
			} else {
				sh.users[userID] = fresh
				existing = fresh
			}
			sh.mu.Unlock()
			return existing, nil
		})
		if ferr != nil {
			rec := effectiveFromSnap(snap, userID, &userEntry{fetched: now})
			return rec.Effective, rec.PlanID, nil
		}
		e = val.(*userEntry)
	} else if now.Sub(e.fetched) >= r.userTTL && e.refreshing.CompareAndSwap(false, true) {
		go r.refreshUser(userID, e)
	}

	e.lastUsed.Store(now.UnixNano())
	res := e.resolved.Load()
	if res == nil || (snap != nil && res.gen != snap.gen) {
		rec := effectiveFromSnap(snap, userID, e)
		var gen uint64
		if snap != nil {
			gen = snap.gen
		}
		res = &resolvedUserPlan{gen: gen, rec: rec}
		e.resolved.Store(res)
	}
	return res.rec.Effective, res.rec.PlanID, nil
}

func (r *Registry) fetchUser(ctx context.Context, userID string, snap *planSnapshot) (*userEntry, error) {
	row := r.pool.QueryRow(ctx, `
		SELECT plan_id, COALESCE(override_quota_def, '{}'::jsonb),
		       COALESCE(extra_usage_def, '{}'::jsonb)
		FROM gateway_user_plans
		WHERE user_id = $1
	`, userID)
	e := &userEntry{fetched: time.Now()}
	var overrideBytes, extraBytes []byte
	err := row.Scan(&e.planID, &overrideBytes, &extraBytes)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, err
	default:
		e.hasRow = true
		e.overrideRaw, e.extraRaw = overrideBytes, extraBytes
		if len(overrideBytes) > 0 && string(overrideBytes) != "{}" {
			if ov, oerr := ParseDefinition(overrideBytes); oerr == nil {
				e.override = ov
			}
		}
		if len(extraBytes) > 0 && string(extraBytes) != "{}" {
			if ex, eerr := ParseDefinition(extraBytes); eerr == nil {
				e.extra = ex
			}
		}
	}
	if snap == nil {
		snap = r.currentPlans()
	}
	var gen uint64
	if snap != nil {
		gen = snap.gen
	}
	e.resolved.Store(&resolvedUserPlan{
		gen: gen,
		rec: effectiveFromSnap(snap, userID, e),
	})
	return e, nil
}

func (r *Registry) refreshUser(userID string, old *userEntry) {
	defer old.refreshing.Store(false)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	fresh, err := r.fetchUser(ctx, userID, r.currentPlans())
	if err != nil {
		return
	}
	fresh.lastUsed.Store(old.lastUsed.Load())
	sh := r.userShard(userID)
	sh.mu.Lock()
	if sh.users[userID] == old {
		sh.users[userID] = fresh
	}
	sh.mu.Unlock()
}

func effectiveFromSnap(snap *planSnapshot, userID string, e *userEntry) userPlanRecord {
	if snap == nil {
		return userPlanRecord{UserID: userID, CachedAt: e.fetched}
	}
	planID := e.planID
	if !e.hasRow {
		planID = snap.defaultID
	}
	plan, ok := snap.plans[planID]
	if !ok && snap.defaultID != "" {
		plan, planID = snap.plans[snap.defaultID], snap.defaultID
	}
	if plan == nil {
		return userPlanRecord{UserID: userID, CachedAt: e.fetched}
	}
	effective := plan.Quota
	if e.override != nil {
		effective = mergeDefs(plan.Quota, e.override)
	}
	if e.extra != nil {
		effective = addExtraUsage(effective, e.extra)
	}
	return userPlanRecord{
		UserID:      userID,
		PlanID:      planID,
		Effective:   effective,
		ExtraUsage:  e.extraRaw,
		OverrideRaw: e.overrideRaw,
		HasOverride: e.override != nil,
		CachedAt:    e.fetched,
	}
}

func (r *Registry) UserPlanSnapshot(ctx context.Context, userID string) (effective *Definition, planID string, hasOverride bool, overrideRaw, extraUsageRaw []byte) {
	_, _, _ = r.ResolveForUser(ctx, userID)
	sh := r.userShard(userID)
	sh.mu.RLock()
	e := sh.users[userID]
	sh.mu.RUnlock()
	if e != nil {
		if res := e.resolved.Load(); res != nil && res.rec.Effective != nil {
			u := res.rec
			return u.Effective, u.PlanID, u.HasOverride, u.OverrideRaw, u.ExtraUsage
		}
	}
	return nil, "", false, nil, nil
}

func mergeDefs(base, override *Definition) *Definition {
	if base == nil {
		return override
	}
	if override == nil {
		return base
	}
	out := *base
	if override.Requests != nil {
		out.Requests = mergeMetric(out.Requests, override.Requests)
	}
	if override.TokensTotal != nil {
		out.TokensTotal = mergeMetric(out.TokensTotal, override.TokensTotal)
	}
	if override.TokensInput != nil {
		out.TokensInput = mergeMetric(out.TokensInput, override.TokensInput)
	}
	if override.TokensOutput != nil {
		out.TokensOutput = mergeMetric(out.TokensOutput, override.TokensOutput)
	}
	if override.CostUSD != nil {
		out.CostUSD = mergeMetric(out.CostUSD, override.CostUSD)
	}
	if override.Messages != nil {
		out.Messages = mergeMetric(out.Messages, override.Messages)
	}
	if override.AudioSeconds != nil {
		out.AudioSeconds = mergeMetric(out.AudioSeconds, override.AudioSeconds)
	}
	if override.Transcriptions != nil {
		out.Transcriptions = mergeMetric(out.Transcriptions, override.Transcriptions)
	}
	if override.PrepaidOnly != nil {
		out.PrepaidOnly = override.PrepaidOnly
	}
	if override.ConcurrentSessions != nil {
		out.ConcurrentSessions = override.ConcurrentSessions
	}
	if override.SessionIdleSecs != nil {
		out.SessionIdleSecs = override.SessionIdleSecs
	}
	if len(override.Models) > 0 {
		models := make(map[string]*ModelOverride, len(base.Models)+len(override.Models))
		for alias, m := range base.Models {
			models[alias] = m
		}
		for alias, ov := range override.Models {
			if ov == nil {
				continue
			}
			merged := &ModelOverride{}
			if b := models[alias]; b != nil {
				*merged = *b
			}
			merged.Requests = mergeMetric(merged.Requests, ov.Requests)
			merged.TokensTotal = mergeMetric(merged.TokensTotal, ov.TokensTotal)
			merged.TokensInput = mergeMetric(merged.TokensInput, ov.TokensInput)
			merged.TokensOutput = mergeMetric(merged.TokensOutput, ov.TokensOutput)
			merged.CostUSD = mergeMetric(merged.CostUSD, ov.CostUSD)
			merged.Messages = mergeMetric(merged.Messages, ov.Messages)
			merged.AudioSeconds = mergeMetric(merged.AudioSeconds, ov.AudioSeconds)
			merged.Transcriptions = mergeMetric(merged.Transcriptions, ov.Transcriptions)
			models[alias] = merged
		}
		out.Models = models
	}
	return &out
}

func mergeMetric(base, override *Metric) *Metric {
	if base == nil {
		return override
	}
	if override == nil {
		return base
	}
	out := *base
	if override.PerMinute != nil {
		out.PerMinute = override.PerMinute
	}
	if override.PerHour != nil {
		out.PerHour = override.PerHour
	}
	if override.PerDay != nil {
		out.PerDay = override.PerDay
	}
	if override.PerWeek != nil {
		out.PerWeek = override.PerWeek
	}
	if override.PerMonth != nil {
		out.PerMonth = override.PerMonth
	}
	if override.PerCycle != nil {
		out.PerCycle = override.PerCycle
	}
	return &out
}

// addExtraUsage adds a per-user overage grant (gateway_user_plans.extra_usage_def)
// ON TOP of the plan+override limit, additively - unlike mergeDefs (which
// REPLACES a rule when the override defines one), an extra-usage rule
// increases the existing limit for that metric/window. A window the base
// definition doesn't cap at all is left uncapped: granting extra capacity
// must never introduce a new ceiling where none existed.
func addExtraUsage(base, extra *Definition) *Definition {
	if extra == nil {
		return base
	}
	if base == nil {
		base = &Definition{}
	}
	out := *base
	out.Requests = addExtraMetric(out.Requests, extra.Requests)
	out.TokensTotal = addExtraMetric(out.TokensTotal, extra.TokensTotal)
	out.TokensInput = addExtraMetric(out.TokensInput, extra.TokensInput)
	out.TokensOutput = addExtraMetric(out.TokensOutput, extra.TokensOutput)
	out.CostUSD = addExtraMetric(out.CostUSD, extra.CostUSD)
	out.Messages = addExtraMetric(out.Messages, extra.Messages)
	out.AudioSeconds = addExtraMetric(out.AudioSeconds, extra.AudioSeconds)
	out.Transcriptions = addExtraMetric(out.Transcriptions, extra.Transcriptions)
	return &out
}

func addExtraMetric(base, extra *Metric) *Metric {
	if extra == nil {
		return base
	}
	if base == nil {
		// Nothing capped this metric at all - stay uncapped rather than
		// introduce a brand-new ceiling the extra grant never intended.
		return base
	}
	out := *base
	out.PerMinute = addExtraRule(out.PerMinute, extra.PerMinute)
	out.PerHour = addExtraRule(out.PerHour, extra.PerHour)
	out.PerDay = addExtraRule(out.PerDay, extra.PerDay)
	out.PerWeek = addExtraRule(out.PerWeek, extra.PerWeek)
	out.PerMonth = addExtraRule(out.PerMonth, extra.PerMonth)
	out.PerCycle = addExtraRule(out.PerCycle, extra.PerCycle)
	return &out
}

func addExtraRule(base, extra *Rule) *Rule {
	if extra == nil || extra.Limit <= 0 {
		return base
	}
	if base == nil {
		// Base has no cap for this window - leave it uncapped.
		return base
	}
	out := *base
	out.Limit += extra.Limit
	return &out
}
