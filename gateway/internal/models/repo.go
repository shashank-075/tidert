package models

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/runtimesettings"
	"github.com/tidert/tidert/gateway/internal/safego"
)

type Model struct {
	Alias               string
	ProviderSlug        string
	RealModelID         string
	CostPer1KInput      float64
	CostPer1KOutput     float64
	CostPer1KCacheRead  float64
	CostPer1KCacheWrite float64
	CostPerMinuteAudio  float64
	MaxContextTokens    int
	// MaxOutputTokens is the per-request output ceiling the provider
	// enforces (e.g. Anthropic Claude = 8192 unless extended, OpenAI o1
	// = 100K). 0 means "unknown / no cap surfaced" — the chat handler
	// does not enforce this; it's purely advisory for clients.
	MaxOutputTokens int
	TokenMultiplier float64
	// PricingSource is where a call's cost comes from: "auto" (what the
	// provider reported, else the price list) or "price_list" (always the
	// developer's own prices).
	PricingSource string
	// MarkupPercent is the developer's margin on top of the cost; nil uses
	// the gateway-wide default.
	MarkupPercent *float64
	// PriceTiers are prices for a whole request whose input passes a size.
	PriceTiers []PriceTier
	// CostPerWebSearch is what one web search made during a call costs.
	CostPerWebSearch float64
	CostPerImage     float64
	Metadata         map[string]any
	// Description is a short human blurb for model pickers. Optional.
	Description string
	// SupportsReasoning / ReasoningType / ReasoningLevels describe the
	// model's reasoning contract so a client knows whether and HOW to ask
	// for reasoning. ReasoningType is one of {none, effort, budget,
	// builtin}; ReasoningLevels lists the allowed effort values when
	// ReasoningType == "effort" (empty otherwise).
	SupportsReasoning bool
	ReasoningType     string
	ReasoningLevels   []string
	// Kind is the model's modality — one of {chat, audio, image,
	// video, realtime, embedding}. Drives the type tag in the public
	// /v1/models listing and lets clients filter by surface (e.g.
	// "show me only audio models"). Defaults to "chat" on legacy rows.
	Kind string
	// Categories lists the gateway_credential_categories slugs (e.g.
	// "free", "pro", "enterprise") covered by at least one active
	// credential on this model's provider. Empty when the provider has
	// only uncategorised credentials. Populated by ListAvailable; left
	// nil by Get() since the runtime dispatcher doesn't need it.
	Categories []string
}

// Repo serves model rows from gateway_models with a fully lock-free
// per-alias cache. Concurrent Get() calls on different aliases never
// contend; concurrent Get() calls on the SAME alias only contend the
// first time (sync.Map LoadOrStore single-flight). The list cache is
// kept under its own atomic pointer for the same reason.
type Repo struct {
	pool *db.Pool

	cache              sync.Map
	listCache          atomic.Pointer[cachedList]
	listAvailableCache atomic.Pointer[cachedList]
	availableGen       atomic.Uint64
	sf                 singleflight.Group
	ttl                time.Duration
}

type cachedModel struct {
	value    Model
	expireAt time.Time
}

type cachedList struct {
	value    []Model
	expireAt time.Time
	gen      uint64
}

func NewRepo(pool *db.Pool, ttl time.Duration) *Repo {
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	return &Repo{
		pool: pool,
		ttl:  ttl,
	}
}

// InvalidateAll empties the per-alias and listing caches so the next read
// pulls fresh data from gateway_models. Called by /admin/diag/refresh-cache
// after model mutations.
func (r *Repo) InvalidateAll() {
	r.cache.Range(func(k, _ any) bool {
		r.cache.Delete(k)
		return true
	})
	r.listCache.Store(nil)
	r.listAvailableCache.Store(nil)
	r.availableGen.Add(1)
}

func (r *Repo) Get(ctx context.Context, alias string) (Model, error) {
	now := time.Now()
	if v, ok := r.cache.Load(alias); ok {
		c := v.(cachedModel)
		if now.Before(c.expireAt) {
			return c.value, nil
		}
		if now.Before(c.expireAt.Add(r.ttl)) {
			safego.Go("models.refreshAlias", func() {
				bg, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_, _, _ = r.sf.Do("get:"+alias, func() (any, error) {
					m, err := r.load(bg, alias)
					if err == nil {
						r.cache.Store(alias, cachedModel{value: m, expireAt: time.Now().Add(r.ttl)})
					} else if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
						r.cache.Delete(alias)
					}
					return m, err
				})
			})
			return c.value, nil
		}
	}
	val, err, _ := r.sf.Do("get:"+alias, func() (any, error) {
		if v, ok := r.cache.Load(alias); ok {
			c := v.(cachedModel)
			if time.Now().Before(c.expireAt) {
				return c.value, nil
			}
		}
		m, lerr := r.load(ctx, alias)
		if lerr != nil {
			if errors.Is(lerr, pgx.ErrNoRows) || errors.Is(lerr, sql.ErrNoRows) {
				r.cache.Delete(alias)
			}
			return Model{}, lerr
		}
		r.cache.Store(alias, cachedModel{value: m, expireAt: time.Now().Add(r.ttl)})
		return m, nil
	})
	if err != nil {
		return Model{}, err
	}
	return val.(Model), nil
}

func (r *Repo) load(ctx context.Context, alias string) (Model, error) {
	row := r.pool.QueryRow(ctx, `
		SELECT alias, provider_slug, real_model_id,
		       COALESCE(cost_per_1k_input_tokens, 0)::float8,
		       COALESCE(cost_per_1k_output_tokens, 0)::float8,
		       COALESCE(cost_per_1k_cache_read_tokens, 0)::float8,
		       COALESCE(cost_per_1k_cache_write_tokens, 0)::float8,
		       COALESCE(cost_per_minute_audio, 0)::float8,
		       COALESCE(max_context_tokens, 0),
		       COALESCE(max_output_tokens, 0),
		       COALESCE(token_multiplier, 1)::float8, COALESCE(pricing_source, 'auto'), markup_percent,
		       COALESCE(cost_per_web_search, 0)::float8, COALESCE(price_tiers, '[]'::jsonb), COALESCE(cost_per_image, 0)::float8,
		       COALESCE(metadata, '{}'::jsonb),
		       COALESCE(description, ''),
		       COALESCE(supports_reasoning, false),
		       COALESCE(reasoning_type, ''),
		       COALESCE(reasoning_levels, '[]'::jsonb)
		FROM gateway_models
		WHERE alias = $1 AND archived_at IS NULL
	`, alias)
	var m Model
	var metaBytes, lvlBytes, tierBytes []byte
	if err := row.Scan(
		&m.Alias, &m.ProviderSlug, &m.RealModelID,
		&m.CostPer1KInput, &m.CostPer1KOutput,
		&m.CostPer1KCacheRead, &m.CostPer1KCacheWrite,
		&m.CostPerMinuteAudio,
		&m.MaxContextTokens, &m.MaxOutputTokens, &m.TokenMultiplier, &m.PricingSource, &m.MarkupPercent,
		&m.CostPerWebSearch, &tierBytes, &m.CostPerImage,
		&metaBytes,
		&m.Description, &m.SupportsReasoning, &m.ReasoningType, &lvlBytes,
	); err != nil {
		if db.IsNoRows(err) {
			return Model{}, fmt.Errorf("models: alias %q not found: %w", alias, err)
		}
		return Model{}, fmt.Errorf("models: alias %q: %w", alias, db.LookupError(err))
	}
	if len(metaBytes) > 0 {
		_ = json.Unmarshal(metaBytes, &m.Metadata)
	}
	if len(lvlBytes) > 0 {
		_ = json.Unmarshal(lvlBytes, &m.ReasoningLevels)
	}
	if len(tierBytes) > 0 {
		_ = json.Unmarshal(tierBytes, &m.PriceTiers)
	}
	return m, nil
}

func (r *Repo) List(ctx context.Context) ([]Model, error) {
	now := time.Now()
	if c := r.listCache.Load(); c != nil && c.value != nil {
		if now.Before(c.expireAt) {
			return c.value, nil
		}
		if now.Before(c.expireAt.Add(r.ttl)) {
			safego.Go("models.refreshList", func() {
				bg, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_, _, _ = r.sf.Do("list", func() (any, error) {
					return r.queryList(bg)
				})
			})
			return c.value, nil
		}
	}
	val, err, _ := r.sf.Do("list", func() (any, error) {
		if c := r.listCache.Load(); c != nil && c.value != nil && time.Now().Before(c.expireAt) {
			return c.value, nil
		}
		return r.queryList(ctx)
	})
	if err != nil {
		return nil, err
	}
	return val.([]Model), nil
}

func (r *Repo) queryList(ctx context.Context) ([]Model, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT alias, provider_slug, real_model_id,
		       COALESCE(cost_per_1k_input_tokens, 0)::float8,
		       COALESCE(cost_per_1k_output_tokens, 0)::float8,
		       COALESCE(cost_per_1k_cache_read_tokens, 0)::float8,
		       COALESCE(cost_per_1k_cache_write_tokens, 0)::float8,
		       COALESCE(cost_per_minute_audio, 0)::float8,
		       COALESCE(max_context_tokens, 0),
		       COALESCE(max_output_tokens, 0),
		       COALESCE(token_multiplier, 1)::float8, COALESCE(pricing_source, 'auto'), markup_percent,
		       COALESCE(cost_per_web_search, 0)::float8, COALESCE(price_tiers, '[]'::jsonb), COALESCE(cost_per_image, 0)::float8,
		       COALESCE(metadata, '{}'::jsonb),
		       COALESCE(description, ''),
		       COALESCE(supports_reasoning, false),
		       COALESCE(reasoning_type, ''),
		       COALESCE(reasoning_levels, '[]'::jsonb)
		FROM gateway_models
		WHERE archived_at IS NULL
		ORDER BY alias ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("models: list: %w", err)
	}
	defer rows.Close()

	out := make([]Model, 0, 64)
	for rows.Next() {
		var m Model
		var metaBytes, lvlBytes, tierBytes []byte
		if err := rows.Scan(
			&m.Alias, &m.ProviderSlug, &m.RealModelID,
			&m.CostPer1KInput, &m.CostPer1KOutput,
			&m.CostPer1KCacheRead, &m.CostPer1KCacheWrite,
			&m.CostPerMinuteAudio,
			&m.MaxContextTokens, &m.MaxOutputTokens, &m.TokenMultiplier, &m.PricingSource, &m.MarkupPercent,
			&m.CostPerWebSearch, &tierBytes, &m.CostPerImage,
			&metaBytes,
			&m.Description, &m.SupportsReasoning, &m.ReasoningType, &lvlBytes,
		); err != nil {
			return nil, err
		}
		if len(metaBytes) > 0 {
			_ = json.Unmarshal(metaBytes, &m.Metadata)
		}
		if len(lvlBytes) > 0 {
			_ = json.Unmarshal(lvlBytes, &m.ReasoningLevels)
		}
		if len(tierBytes) > 0 {
			_ = json.Unmarshal(tierBytes, &m.PriceTiers)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	r.listCache.Store(&cachedList{value: out, expireAt: time.Now().Add(r.ttl)})

	return out, nil
}

// ListAvailable returns only models that are end-to-end usable RIGHT NOW :
// the model is not archived, its provider is not archived, AND at least one
// credential with status='active' exists for that provider. This is the
// public-facing list — what /v1/models exposes to API key holders and the
// web client — so a model with no creds wired up never appears in a SDK's
// model picker.
//
// Admin endpoints keep using List() to retain the full view (including
// archived / un-wired rows) for configuration.
//
// Same allocation pattern + 30s cache as List(); the filter adds a single
// JOIN + EXISTS subquery, both keyed on indexed columns.
func (r *Repo) ListAvailable(ctx context.Context) ([]Model, error) {
	list, _, err := r.ListAvailableWithGen(ctx)
	return list, err
}

func (r *Repo) ListAvailableWithGen(ctx context.Context) ([]Model, uint64, error) {
	now := time.Now()
	if c := r.listAvailableCache.Load(); c != nil && c.value != nil {
		if now.Before(c.expireAt) {
			return c.value, c.gen, nil
		}
		if now.Before(c.expireAt.Add(r.ttl)) {
			safego.Go("models.refreshListAvailable", func() {
				bg, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_, _, _ = r.sf.Do("list_available", func() (any, error) {
					return r.queryListAvailable(bg)
				})
			})
			return c.value, c.gen, nil
		}
	}
	val, err, _ := r.sf.Do("list_available", func() (any, error) {
		if c := r.listAvailableCache.Load(); c != nil && c.value != nil && time.Now().Before(c.expireAt) {
			return c, nil
		}
		return r.queryListAvailable(ctx)
	})
	if err != nil {
		return nil, 0, err
	}
	cl := val.(*cachedList)
	return cl.value, cl.gen, nil
}

func (r *Repo) queryListAvailable(ctx context.Context) (*cachedList, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT m.alias, m.provider_slug, m.real_model_id,
		       COALESCE(m.cost_per_1k_input_tokens, 0)::float8,
		       COALESCE(m.cost_per_1k_output_tokens, 0)::float8,
		       COALESCE(m.cost_per_1k_cache_read_tokens, 0)::float8,
		       COALESCE(m.cost_per_1k_cache_write_tokens, 0)::float8,
		       COALESCE(m.cost_per_minute_audio, 0)::float8,
		       COALESCE(m.max_context_tokens, 0),
		       COALESCE(m.max_output_tokens, 0),
		       COALESCE(m.token_multiplier, 1)::float8, COALESCE(m.pricing_source, 'auto'), m.markup_percent,
		       COALESCE(m.cost_per_web_search, 0)::float8, COALESCE(m.price_tiers, '[]'::jsonb), COALESCE(m.cost_per_image, 0)::float8,
		       COALESCE(m.metadata, '{}'::jsonb),
		       COALESCE(m.description, ''),
		       COALESCE(m.supports_reasoning, false),
		       COALESCE(m.reasoning_type, ''),
		       COALESCE(m.reasoning_levels, '[]'::jsonb),
		       COALESCE(m.kind, 'chat'),
		       COALESCE(
		         ARRAY(
		           SELECT DISTINCT c.category
		           FROM gateway_credentials c
		           WHERE c.provider_slug = m.provider_slug
		             AND c.status = 'active'
		             AND c.category IS NOT NULL
		           ORDER BY 1
		         ),
		         ARRAY[]::text[]
		       )
		FROM gateway_models m
		JOIN gateway_providers p ON p.slug = m.provider_slug
		WHERE m.archived_at IS NULL
		  AND p.archived_at IS NULL
		  AND EXISTS (
		    SELECT 1 FROM gateway_credentials c
		    WHERE c.provider_slug = m.provider_slug
		      AND c.status = 'active'
		  )
		ORDER BY m.alias ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("models: list available: %w", err)
	}
	defer rows.Close()

	out := make([]Model, 0, 64)
	for rows.Next() {
		var m Model
		var metaBytes, lvlBytes, tierBytes []byte
		if err := rows.Scan(
			&m.Alias, &m.ProviderSlug, &m.RealModelID,
			&m.CostPer1KInput, &m.CostPer1KOutput,
			&m.CostPer1KCacheRead, &m.CostPer1KCacheWrite,
			&m.CostPerMinuteAudio,
			&m.MaxContextTokens, &m.MaxOutputTokens, &m.TokenMultiplier, &m.PricingSource, &m.MarkupPercent,
			&m.CostPerWebSearch, &tierBytes, &m.CostPerImage,
			&metaBytes,
			&m.Description, &m.SupportsReasoning, &m.ReasoningType, &lvlBytes,
			&m.Kind,
			&m.Categories,
		); err != nil {
			return nil, err
		}
		if len(metaBytes) > 0 {
			_ = json.Unmarshal(metaBytes, &m.Metadata)
		}
		if len(lvlBytes) > 0 {
			_ = json.Unmarshal(lvlBytes, &m.ReasoningLevels)
		}
		if len(tierBytes) > 0 {
			_ = json.Unmarshal(tierBytes, &m.PriceTiers)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	cl := &cachedList{
		value:    out,
		expireAt: time.Now().Add(r.ttl),
		gen:      r.availableGen.Add(1),
	}
	r.listAvailableCache.Store(cl)

	return cl, nil
}

func (m Model) ComputeCost(promptTokens, completionTokens, cacheReadTokens, cacheWriteTokens int, audioSeconds float64) float64 {
	return m.ListPrice(Usage{PromptTokens: promptTokens, CompletionTokens: completionTokens, CacheReadTokens: cacheReadTokens, CacheWriteTokens: cacheWriteTokens, AudioSeconds: audioSeconds})
}

// ReloadSettings applies the settings extensions store in the database, such
// as a gateway-wide margin.
func (r *Repo) ReloadSettings(ctx context.Context) {
	if r != nil && r.pool != nil {
		runtimesettings.Load(ctx, r.pool)
	}
}
