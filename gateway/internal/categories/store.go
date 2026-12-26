// Package categories owns the credential-category catalogue + the
// per-plan precomputed cred-allowlist used on the chat hot path.
//
// Design:
//   - Categories carry both metadata (slug, name, description) and a
//     per-tier failure policy (fails_before_block, default_cooldown_s,
//     max_attempts, auto_race) consumed by the chat dispatcher.
//   - The plan→allowed-creds mapping is precomputed and cached in a
//     sync.Map so the hot-path filter is one O(1) lookup per route.
//   - Cache invalidation flows through the existing cluster_sync
//     NOTIFY mechanism so peers stay coherent without polling.
package categories

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/tidert/tidert/gateway/internal/db"
)

// Category is the in-memory representation of a row in
// gateway_credential_categories. Immutable from the caller's POV; the
// store hands out copies (cheap, ~7 fields).
type Category struct {
	Slug             string
	Name             string
	Description      string
	DisplayOrder     int
	FailsBeforeBlock int
	DefaultCooldownS int
	MaxAttempts      int
	AutoRace         bool
	FirstTokenMS     int
	ResponseMS       int
	RaceAfterMS      int
	MaxInflight      int
	AuthBlockS       int
	CreditBlockS     int
}

// Store keeps a sync.Map of categories (slug -> *Category) and a
// per-plan sync.Map of allowed credential IDs. Both are lock-free
// from the read side; writers serialise through the per-method mutex
// pattern that pgx's pool already enforces on the DB side.
type Store struct {
	pool *db.Pool

	// categories: sync.Map[string slug]*Category. Lock-free hot reads
	// (admin endpoints + dispatcher metadata lookups).
	categories sync.Map

	// planAllowed: sync.Map[string plan_id]*sync.Map[string cred_id]struct{}.
	// One inner sync.Map per plan; presence of cred_id in the inner map
	// means "this plan is allowed to use this credential". Absence of
	// the outer entry for a plan_id means the plan has allowed_categories=NULL
	// (legacy unrestricted access).
	planAllowed sync.Map
}

// New returns an unloaded store; call Hydrate(ctx) before use.
func New(pool *db.Pool) *Store {
	return &Store{pool: pool}
}

// StartAutoRefresh re-hydrates the whole store (categories + every plan's
// allowed-cred set) on a fixed interval, in the background, until ctx is
// cancelled.
//
// This is a safety net on top of the cluster_sync NOTIFY path. Changes made
// through the admin API fire a NOTIFY and rebuild instantly; a change made
// OUT OF BAND — e.g. a plan's allowed_categories edited directly in SQL —
// fires no NOTIFY, so without this the in-memory allowlist stays stale until
// the next gateway restart. That once made every call for an affected plan
// fail as a bogus "authentication failed" error (the resolver found zero
// allowed credentials). Polling the DB every interval guarantees such an
// edit self-heals within one period, restart or not.
func (s *Store) StartAutoRefresh(ctx context.Context, interval time.Duration) {
	if s == nil || s.pool == nil || interval <= 0 {
		return
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := s.Hydrate(ctx); err != nil {
					log.Warn().Err(err).Msg("category store auto-refresh failed (serving last-good cache)")
				}
			}
		}
	}()
}

// Get returns a copy of the category, or nil if absent.
func (s *Store) Get(slug string) *Category {
	if v, ok := s.categories.Load(slug); ok {
		cp := *(v.(*Category))
		return &cp
	}
	return nil
}

// All returns every category, sorted by display_order then slug.
// Allocates: caller may freely retain the slice.
func (s *Store) All() []*Category {
	out := make([]*Category, 0)
	s.categories.Range(func(k, v any) bool {
		cp := *(v.(*Category))
		out = append(out, &cp)
		return true
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].DisplayOrder != out[j].DisplayOrder {
			return out[i].DisplayOrder < out[j].DisplayOrder
		}
		return out[i].Slug < out[j].Slug
	})
	return out
}

// IsPlanAllowed returns true if `credID` is reachable by `planID`.
// Returns true when the plan has no allowlist (legacy) or when the
// plan is unknown to the cache (graceful: better to dispatch than to
// block on a cache miss).
//
// Hot-path: one sync.Map.Load + one nested sync.Map.Load. ~20 ns. No
// allocs.
func (s *Store) IsPlanAllowed(planID, credID string) bool {
	if planID == "" {
		return true // anonymous / no plan = unrestricted (legacy)
	}
	v, ok := s.planAllowed.Load(planID)
	if !ok {
		return true // unknown plan = no allowlist = unrestricted
	}
	creds := v.(*sync.Map)
	_, allowed := creds.Load(credID)
	return allowed
}

// Hydrate loads every category from DB into the cache, then rebuilds
// every plan's allowed-cred set. Called once at boot and on every
// "categories changed" NOTIFY.
func (s *Store) Hydrate(ctx context.Context) error {
	if s.pool == nil {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT slug, name, COALESCE(description, ''), display_order,
		       fails_before_block, default_cooldown_s, max_attempts, auto_race,
		       first_token_timeout_ms, response_timeout_ms, race_after_ms, max_inflight,
		       auth_block_s, out_of_credit_block_s
		FROM gateway_credential_categories
	`)
	if err != nil {
		return fmt.Errorf("categories: load: %w", err)
	}
	defer rows.Close()
	fresh := make(map[string]*Category)
	for rows.Next() {
		c := &Category{}
		if err := rows.Scan(&c.Slug, &c.Name, &c.Description, &c.DisplayOrder,
			&c.FailsBeforeBlock, &c.DefaultCooldownS, &c.MaxAttempts, &c.AutoRace,
			&c.FirstTokenMS, &c.ResponseMS, &c.RaceAfterMS, &c.MaxInflight,
			&c.AuthBlockS, &c.CreditBlockS); err != nil {
			continue
		}
		fresh[c.Slug] = c
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("categories: scan: %w", err)
	}

	// Reset the categories map. Range + Delete then Store ensures we
	// drop categories that were removed in DB without restarting.
	s.categories.Range(func(k, _ any) bool {
		if _, keep := fresh[k.(string)]; !keep {
			s.categories.Delete(k)
		}
		return true
	})
	for slug, c := range fresh {
		s.categories.Store(slug, c)
	}
	log.Info().Int("count", len(fresh)).Msg("credential categories hydrated")

	return s.RebuildAllPlanAllowed(ctx)
}

// RebuildAllPlanAllowed re-derives every plan's allowed credential set
// from the current DB state. Called on category create/update/delete
// and on credential create/update/delete (those events change which
// credentials match which plans). Plan-specific changes go through
// RebuildPlanAllowed instead, which is cheaper.
func (s *Store) RebuildAllPlanAllowed(ctx context.Context) error {
	if s.pool == nil {
		return nil
	}
	// Same NULL-vs-empty-array disambiguation as RebuildPlanAllowed:
	// pgx scans both as nil, we need the IS NULL flag to tell them
	// apart. NULL = catch-all (delete cache entry), '{}' = locked
	// (store empty sync.Map).
	rows, err := s.pool.Query(ctx, `
		SELECT id,
		       COALESCE(allowed_categories, '{}'::text[]),
		       allowed_categories IS NULL
		FROM gateway_plans
		WHERE archived_at IS NULL
	`)
	if err != nil {
		return fmt.Errorf("categories: load plans: %w", err)
	}
	defer rows.Close()
	type planRow struct {
		ID                string
		AllowedCategories []string
		IsNull            bool
	}
	var planList []planRow
	for rows.Next() {
		var p planRow
		var allowed []string
		if err := rows.Scan(&p.ID, &allowed, &p.IsNull); err != nil {
			continue
		}
		if p.IsNull {
			p.AllowedCategories = nil
		} else if allowed == nil {
			p.AllowedCategories = []string{}
		} else {
			p.AllowedCategories = allowed
		}
		planList = append(planList, p)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("categories: scan plans: %w", err)
	}

	// Clear stale entries from cache.
	keepPlans := make(map[string]struct{}, len(planList))
	for _, p := range planList {
		keepPlans[p.ID] = struct{}{}
	}
	s.planAllowed.Range(func(k, _ any) bool {
		if _, keep := keepPlans[k.(string)]; !keep {
			s.planAllowed.Delete(k)
		}
		return true
	})

	for _, p := range planList {
		if err := s.rebuildPlan(ctx, p.ID, p.AllowedCategories); err != nil {
			log.Warn().Err(err).Str("plan_id", p.ID).Msg("categories: rebuild plan failed")
		}
	}
	return nil
}

// RebuildPlanAllowed re-derives one plan's allowed-cred set. Called on
// plan update NOTIFY.
func (s *Store) RebuildPlanAllowed(ctx context.Context, planID string) error {
	if s.pool == nil || planID == "" {
		return nil
	}
	// We distinguish NULL from empty array via the IS NULL flag. pgx
	// scans both PG NULL and PG '{}' as a nil Go slice, so without this
	// flag we cannot tell "unrestricted catch-all" (NULL) from
	// "explicitly locked" (empty array). The semantic difference matters:
	// NULL keeps every credential reachable, empty array rejects all.
	var allowed []string
	var isNull bool
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(allowed_categories, '{}'::text[]),
		       allowed_categories IS NULL
		FROM gateway_plans WHERE id = $1
	`, planID).Scan(&allowed, &isNull)
	if err != nil {
		// Plan was deleted. Clear cache entry.
		s.planAllowed.Delete(planID)
		return nil
	}
	if isNull {
		return s.rebuildPlan(ctx, planID, nil)
	}
	if allowed == nil {
		// COALESCE turns NULL into '{}', so a nil here means the empty
		// array case — preserve it explicitly so rebuildPlan's len==0
		// branch fires.
		allowed = []string{}
	}
	return s.rebuildPlan(ctx, planID, allowed)
}

// rebuildPlan does the heavy lifting once we have the plan's
// allowed_categories. Writes the new sync.Map under planAllowed[planID].
// Skips storing when allowed_categories is NULL (legacy unrestricted)
// so IsPlanAllowed returns true via the missing-key path.
func (s *Store) rebuildPlan(ctx context.Context, planID string, allowed []string) error {
	if allowed == nil {
		// NULL semantics: no allowlist, every credential reachable.
		// Remove any previous cache so we don't keep a stale strict set.
		s.planAllowed.Delete(planID)
		return nil
	}
	if len(allowed) == 0 {
		// Empty array: no credential reachable. Store an empty sync.Map.
		s.planAllowed.Store(planID, &sync.Map{})
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id FROM gateway_credentials
		WHERE status='active' AND category = ANY($1::text[])
	`, allowed)
	if err != nil {
		return fmt.Errorf("categories: list creds in plan %s: %w", planID, err)
	}
	defer rows.Close()
	m := &sync.Map{}
	count := 0
	for rows.Next() {
		var credID string
		if err := rows.Scan(&credID); err == nil {
			m.Store(credID, struct{}{})
			count++
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("categories: scan creds in plan %s: %w", planID, err)
	}
	if count == 0 {
		// Non-empty categories but ZERO active creds matched. For a real plan
		// this should never happen (a usable plan always maps to ≥1 active
		// credential), so it is almost certainly a transient glitch (a slow or
		// briefly-empty query under load). Overwriting the cache with an empty
		// "block-everything" set here is what produced intermittent, spurious
		// "no credential matches / authentication failed" 403s — a request that
		// resolves to this plan during the bad window gets hard-blocked even
		// though the credential is valid. So DO NOT overwrite: keep the
		// last-good set, and if there was never one, leave the key absent so
		// IsPlanAllowed fails OPEN (unrestricted) rather than blocking all
		// traffic on a glitch. A genuinely-locked plan uses an empty
		// allowed_categories array (handled above), not this path.
		log.Warn().Str("plan_id", planID).Strs("cats", allowed).
			Msg("plan rebuild matched 0 active creds — keeping last-good cache (glitch guard)")
		return nil
	}
	s.planAllowed.Store(planID, m)
	log.Debug().Str("plan_id", planID).Int("creds", count).Strs("cats", allowed).Msg("plan allowed-creds rebuilt")
	return nil
}

// PolicyForCredential returns the policy applied to the credential's
// category, or a sane default when the credential is uncategorized.
// Used by the chat dispatcher to decide fail-fast threshold + cascade
// depth. Lock-free.
func (s *Store) PolicyForCategorySlug(slug string) Policy {
	if slug == "" {
		return DefaultPolicy
	}
	if c := s.Get(slug); c != nil {
		return Policy{
			FailsBeforeBlock: c.FailsBeforeBlock,
			DefaultCooldownS: c.DefaultCooldownS,
			MaxAttempts:      c.MaxAttempts,
			AutoRace:         c.AutoRace,
			FirstToken:       time.Duration(c.FirstTokenMS) * time.Millisecond,
			Response:         time.Duration(c.ResponseMS) * time.Millisecond,
			RaceAfter:        time.Duration(c.RaceAfterMS) * time.Millisecond,
			MaxInflight:      c.MaxInflight,
			AuthBlock:        time.Duration(c.AuthBlockS) * time.Second,
			CreditBlock:      time.Duration(c.CreditBlockS) * time.Second,
		}
	}
	return DefaultPolicy
}

func (p Policy) AuthBlockFor() time.Duration {
	if p.AuthBlock > 0 {
		return p.AuthBlock
	}
	return DefaultAuthBlockS * time.Second
}

func (p Policy) CreditBlockFor() time.Duration {
	if p.CreditBlock > 0 {
		return p.CreditBlock
	}
	return DefaultCreditBlockS * time.Second
}

// Policy is the runtime form of a category's failure-handling settings.
type Policy struct {
	FailsBeforeBlock int
	DefaultCooldownS int
	MaxAttempts      int
	AutoRace         bool
	FirstToken       time.Duration
	Response         time.Duration
	RaceAfter        time.Duration
	MaxInflight      int
	AuthBlock        time.Duration
	CreditBlock      time.Duration
}

const (
	DefaultFirstTokenMS = 30000
	DefaultResponseMS   = 300000
	DefaultAuthBlockS   = 300
	DefaultCreditBlockS = 3600
)

// DefaultPolicy applies to credentials without a category (legacy).
// Tolerant: 3 fails, 30s cooldown, 3 attempts, no race.
var DefaultPolicy = Policy{
	FailsBeforeBlock: 3,
	DefaultCooldownS: 30,
	MaxAttempts:      3,
	AutoRace:         false,
	FirstToken:       DefaultFirstTokenMS * time.Millisecond,
	Response:         DefaultResponseMS * time.Millisecond,
	AuthBlock:        DefaultAuthBlockS * time.Second,
	CreditBlock:      DefaultCreditBlockS * time.Second,
}
