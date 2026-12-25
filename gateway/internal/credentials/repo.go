package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/singleflight"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/safego"
)

type Resolved struct {
	CredentialID   string
	ProviderSlug   string
	Label          string
	APIKey         string
	Extras         map[string]string
	RealModelID    string
	BaseURL        string
	DispatchHeader map[string]string
	// AuthType is copied from gateway_providers.auth_type for the credential's
	// provider. Drives header injection for non-api_key dialects:
	//   - "claude_code"      → OAuth via Authorization: Bearer + claude-cli UA
	//   - "oauth2"           → Authorization: Bearer with access_token
	//   - "github_copilot"   → Copilot device-flow with exchanged session token
	// Empty / "api_key" / other = standard provider-default handling.
	AuthType string
	// Priority is the gateway_routes.priority value (0 = highest). Routes
	// with the same priority share load via the routing picker; lower
	// priorities act as failover when the whole top tier is exhausted.
	Priority int
	// Category is the credential's tier tag (e.g. "free", "pro",
	// "enterprise"). Drives plan-based gating (categories.Store.IsPlanAllowed)
	// + per-tier failure policy (fails_before_block, default_cooldown_s,
	// max_attempts, auto_race). Empty = uncategorized (legacy).
	Category string
	// Compat is gateway_providers.compat for the credential's provider —
	// the wire dialect ("openai", "anthropic", "openai_compat", …). The
	// modal registry resolves provider implementations by this dialect so
	// operators can wire ANY OpenAI-compatible upstream (Speaches, vLLM,
	// Azure Realtime…) from the dashboard without a rebuild. Empty =
	// pre-compat provider row; callers fall back to slug matching.
	Compat string
}

// Repo serves credentials + routes from the encrypted vault. Both caches
// are sync.Map so concurrent Resolve calls on DIFFERENT aliases never
// contend on a mutex. On a warm gateway every chat completion hits one
// of these two caches; an RWMutex here was the dominant cross-model
// throughput choke point under heavy load.
type credentialStore interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type Repo struct {
	pool   *db.Pool
	store  credentialStore
	cipher *Cipher

	cache         sync.Map
	routesCache   sync.Map
	providerCache sync.Map
	sf            singleflight.Group
	refreshWG     sync.WaitGroup
	ttl           time.Duration
	now           func() time.Time
}

type cacheState uint8

const (
	cacheMiss cacheState = iota
	cacheFresh
	cacheStale
)

type cachedCred struct {
	value    Resolved
	expireAt time.Time
}

type cachedRoutes struct {
	value    []Resolved
	expireAt time.Time
}

func NewRepo(pool *db.Pool, cipher *Cipher, ttl time.Duration) *Repo {
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	var st credentialStore
	if pool != nil {
		st = pool
	}
	return &Repo{
		pool:   pool,
		store:  st,
		cipher: cipher,
		ttl:    ttl,
	}
}

func (r *Repo) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *Repo) db() credentialStore {
	if r.store != nil {
		return r.store
	}
	return r.pool
}

func (r *Repo) entryState(expireAt time.Time) cacheState {
	now := r.clock()
	if now.Before(expireAt) {
		return cacheFresh
	}
	if now.Before(expireAt.Add(r.ttl)) {
		return cacheStale
	}
	return cacheMiss
}

func isNoRows(err error) bool {
	return db.IsNoRows(err)
}

func (r *Repo) routesCacheGet(alias string) ([]Resolved, cacheState) {
	if v, ok := r.routesCache.Load(alias); ok {
		c := v.(cachedRoutes)
		st := r.entryState(c.expireAt)
		if st != cacheMiss {
			return c.value, st
		}
	}
	return nil, cacheMiss
}

func (r *Repo) routesCachePut(alias string, v []Resolved) {
	r.routesCache.Store(alias, cachedRoutes{value: v, expireAt: r.clock().Add(r.ttl)})
}

func (r *Repo) providerCacheGet(providerSlug string) ([]Resolved, cacheState) {
	if v, ok := r.providerCache.Load(providerSlug); ok {
		c := v.(cachedRoutes)
		st := r.entryState(c.expireAt)
		if st != cacheMiss {
			return c.value, st
		}
	}
	return nil, cacheMiss
}

func (r *Repo) providerCachePut(providerSlug string, v []Resolved) {
	r.providerCache.Store(providerSlug, cachedRoutes{value: v, expireAt: r.clock().Add(r.ttl)})
}

func (r *Repo) clearProviderCache() {
	r.providerCache.Range(func(k, _ any) bool {
		r.providerCache.Delete(k)
		return true
	})
}

func (r *Repo) InvalidateRoutes(alias string) {
	r.clearProviderCache()
	if alias == "" {
		r.routesCache.Range(func(k, _ any) bool {
			r.routesCache.Delete(k)
			return true
		})
		return
	}
	r.routesCache.Delete(alias)
	r.cache.Delete("alias:" + alias)
}

func (r *Repo) cacheGet(key string) (Resolved, cacheState) {
	if v, ok := r.cache.Load(key); ok {
		c := v.(cachedCred)
		st := r.entryState(c.expireAt)
		if st != cacheMiss {
			return c.value, st
		}
	}
	return Resolved{}, cacheMiss
}

func (r *Repo) cachePut(key string, v Resolved) {
	r.cache.Store(key, cachedCred{value: v, expireAt: r.clock().Add(r.ttl)})
}

func (r *Repo) Invalidate(key string) {
	r.cache.Delete(key)
	if !strings.HasPrefix(key, "alias:") && !strings.HasPrefix(key, "cred:") {
		r.cache.Delete("alias:" + key)
	}
	if credID, ok := strings.CutPrefix(key, "cred:"); ok && credID != "" {
		r.cache.Range(func(k, v any) bool {
			if c, ok := v.(cachedCred); ok && c.value.CredentialID == credID {
				r.cache.Delete(k)
			}
			return true
		})
		r.routesCache.Range(func(k, v any) bool {
			if c, ok := v.(cachedRoutes); ok {
				for _, item := range c.value {
					if item.CredentialID == credID {
						r.routesCache.Delete(k)
						break
					}
				}
			}
			return true
		})
	}
	r.clearProviderCache()
}

func (r *Repo) InvalidateAll() {
	r.cache.Range(func(k, _ any) bool {
		r.cache.Delete(k)
		return true
	})
	r.InvalidateRoutes("")
}

func (r *Repo) loadByID(ctx context.Context, credID uuid.UUID) (providerSlug, label string, encrypted []byte, err error) {
	row := r.db().QueryRow(ctx, `
		SELECT provider_slug, label, encrypted_value
		FROM gateway_credentials
		WHERE id = $1 AND status = 'active'
	`, credID)
	err = row.Scan(&providerSlug, &label, &encrypted)
	if err != nil {
		return "", "", nil, fmt.Errorf("credentials: load %s: %w", credID, err)
	}
	return providerSlug, label, encrypted, nil
}

func (r *Repo) Resolve(ctx context.Context, alias string) (Resolved, error) {
	return r.ResolveForProvider(ctx, alias, "")
}

// ResolveForProvider returns the decrypted credential for `alias`, falling
// back to the provider's default credential when no route exists.
//
// Hot-path optimisation: the route + credential + provider are pulled in a
// SINGLE round-trip via JOIN, instead of the previous 4 sequential queries
// (route → credential → provider auth_type → UPDATE last_used_at). The
// last_used_at touch is now fire-and-forget in a goroutine so the caller
// returns as soon as the row is decrypted.
func (r *Repo) ResolveForProvider(ctx context.Context, alias, providerSlugFallback string) (Resolved, error) {
	cacheKey := "alias:" + alias
	switch v, st := r.cacheGet(cacheKey); st {
	case cacheFresh:
		return v, nil
	case cacheStale:
		r.refreshWG.Add(1)
		safego.Go("credentials.refreshAlias", func() {
			defer r.refreshWG.Done()
			bg, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _, _ = r.sf.Do("cred:"+cacheKey+":"+providerSlugFallback, func() (any, error) {
				return r.loadAndCacheForProvider(bg, cacheKey, alias, providerSlugFallback)
			})
		})
		return v, nil
	}

	val, err, _ := r.sf.Do("cred:"+cacheKey+":"+providerSlugFallback, func() (any, error) {
		if v, st := r.cacheGet(cacheKey); st == cacheFresh {
			return v, nil
		}
		return r.loadAndCacheForProvider(ctx, cacheKey, alias, providerSlugFallback)
	})
	if err != nil {
		return Resolved{}, err
	}
	return val.(Resolved), nil
}

func (r *Repo) loadAndCacheForProvider(ctx context.Context, cacheKey, alias, providerSlugFallback string) (Resolved, error) {
	resolved, err := r.resolveOneShot(ctx, alias)
	if err == nil {
		r.cachePut(cacheKey, resolved)
		r.touchLastUsedAsync(resolved.CredentialID)
		return resolved, nil
	}
	if !isNoRows(err) {
		return Resolved{}, err
	}
	if providerSlugFallback == "" {
		r.cache.Delete(cacheKey)
		return Resolved{}, err
	}

	credID, derr := r.loadDefaultCredentialForProvider(ctx, providerSlugFallback)
	if derr != nil {
		if isNoRows(derr) {
			r.cache.Delete(cacheKey)
		}
		return Resolved{}, fmt.Errorf("credentials: no route for alias %q AND no default credential for provider %q: route=%w default=%w",
			alias, providerSlugFallback, err, derr)
	}
	resolved, err = r.resolveByCredentialID(ctx, credID, providerSlugFallback)
	if err != nil {
		if isNoRows(err) {
			r.cache.Delete(cacheKey)
		}
		return Resolved{}, err
	}
	r.cachePut(cacheKey, resolved)
	r.touchLastUsedAsync(resolved.CredentialID)
	return resolved, nil
}

// resolveOneShot pulls route + credential + provider rows in a single SQL
// round-trip and decrypts the secret payload.
func (r *Repo) resolveOneShot(ctx context.Context, alias string) (Resolved, error) {
	var (
		credID       uuid.UUID
		routeProv    *string
		realModelID  *string
		baseURL      *string
		dispatchRaw  []byte
		credProvider string
		label        string
		encrypted    []byte
		authType     *string
		compat       *string
		providerMeta []byte
		category     *string
	)
	err := r.db().QueryRow(ctx, `
		SELECT
		  r.credential_id, r.provider_slug, r.real_model_id,
		  r.base_url, r.dispatch_headers,
		  c.provider_slug, c.label, c.encrypted_value, c.category,
		  p.auth_type, p.compat, COALESCE(p.metadata, '{}'::jsonb)
		FROM gateway_routes r
		JOIN gateway_credentials c ON c.id = r.credential_id AND c.status = 'active'
		JOIN gateway_providers   p ON p.slug = c.provider_slug
		WHERE r.model_alias = $1
		ORDER BY r.priority ASC, r.updated_at DESC
		LIMIT 1
	`, alias).Scan(
		&credID, &routeProv, &realModelID, &baseURL, &dispatchRaw,
		&credProvider, &label, &encrypted, &category,
		&authType, &compat, &providerMeta,
	)
	if err != nil {
		return Resolved{}, fmt.Errorf("credentials: no active route for alias %q: %w", alias, db.LookupError(err))
	}
	resolved, aerr := r.assembleResolved(credID, routeProv, realModelID, baseURL, dispatchRaw,
		credProvider, label, encrypted, authType, compat, providerMeta)
	if aerr != nil {
		return resolved, aerr
	}
	if category != nil {
		resolved.Category = *category
	}
	return resolved, nil
}

// ResolveAllRoutesForAlias returns every priority-0+ route mapped to the
// given alias, decrypted and ready to dispatch. Drives cross-route
// failover: the chat handler walks the list in order, skipping any route
// whose credential is currently blocked in the routehealth store.
//
// One DB round-trip; cheap even with many routes per alias because the
// payloads are small (encrypted_value plus metadata).
func (r *Repo) ResolveAllRoutesForAlias(ctx context.Context, alias string) ([]Resolved, error) {
	switch cached, st := r.routesCacheGet(alias); st {
	case cacheFresh:
		return cached, nil
	case cacheStale:
		r.refreshWG.Add(1)
		safego.Go("credentials.refreshRoutes", func() {
			defer r.refreshWG.Done()
			bg, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _, _ = r.sf.Do("routes:"+alias, func() (any, error) {
				return r.queryRoutesForAlias(bg, alias)
			})
		})
		return cached, nil
	}
	val, err, _ := r.sf.Do("routes:"+alias, func() (any, error) {
		if cached, st := r.routesCacheGet(alias); st == cacheFresh {
			return cached, nil
		}
		return r.queryRoutesForAlias(ctx, alias)
	})
	if err != nil {
		return nil, err
	}
	return val.([]Resolved), nil
}

func (r *Repo) queryRoutesForAlias(ctx context.Context, alias string) ([]Resolved, error) {
	rows, err := r.db().Query(ctx, `
		SELECT
		  r.credential_id, r.provider_slug, r.real_model_id,
		  r.base_url, r.dispatch_headers, r.priority,
		  c.provider_slug, c.label, c.encrypted_value, c.category,
		  p.auth_type, p.compat, COALESCE(p.metadata, '{}'::jsonb)
		FROM gateway_routes r
		JOIN gateway_credentials c ON c.id = r.credential_id AND c.status = 'active'
		JOIN gateway_providers   p ON p.slug = c.provider_slug
		WHERE r.model_alias = $1
		ORDER BY r.priority ASC, r.updated_at DESC
	`, alias)
	if err != nil {
		return nil, fmt.Errorf("credentials: list routes %q: %w", alias, db.LookupError(err))
	}
	defer rows.Close()
	var out []Resolved
	for rows.Next() {
		var (
			credID       uuid.UUID
			routeProv    *string
			realModelID  *string
			baseURL      *string
			dispatchRaw  []byte
			priority     int
			credProvider string
			label        string
			encrypted    []byte
			category     *string
			authType     *string
			compat       *string
			providerMeta []byte
		)
		if err := rows.Scan(&credID, &routeProv, &realModelID, &baseURL, &dispatchRaw, &priority,
			&credProvider, &label, &encrypted, &category, &authType, &compat, &providerMeta); err != nil {
			continue
		}
		resolved, aerr := r.assembleResolved(credID, routeProv, realModelID, baseURL, dispatchRaw,
			credProvider, label, encrypted, authType, compat, providerMeta)
		if aerr != nil {
			continue
		}
		resolved.Priority = priority
		if category != nil {
			resolved.Category = *category
		}
		out = append(out, resolved)
	}
	if rerr := rows.Err(); rerr != nil {
		return nil, db.LookupError(rerr)
	}
	if len(out) == 0 {
		r.routesCache.Delete(alias)
		return nil, nil
	}
	r.routesCachePut(alias, out)
	return out, nil
}

// ListActiveForProvider returns every active credential for the given
// provider, decrypted and ready to dispatch. Used by the chat handler's
// fallback path: when no explicit route is wired for the requested
// alias, the handler still wants to consider ALL the user's keys on
// that provider (not just the most recent one picked by
// loadDefaultCredentialForProvider) so it can apply the same per-plan
// category filter the route-based path uses. Without this, a plan with
// allowed_categories=["boris"] would route through the only credential
// the default lookup picks even when a boris-tagged sibling exists.
//
// One DB round-trip. Sorted by created_at DESC (newest first) so
// PickBestRoute's tie-break favours the freshly-rotated key when health
// scores are equal.
func (r *Repo) ListActiveForProvider(ctx context.Context, providerSlug string) ([]Resolved, error) {
	switch cached, st := r.providerCacheGet(providerSlug); st {
	case cacheFresh:
		return cached, nil
	case cacheStale:
		r.refreshWG.Add(1)
		safego.Go("credentials.refreshProvider", func() {
			defer r.refreshWG.Done()
			bg, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _, _ = r.sf.Do("provider:"+providerSlug, func() (any, error) {
				return r.queryActiveForProvider(bg, providerSlug)
			})
		})
		return cached, nil
	}
	val, err, _ := r.sf.Do("provider:"+providerSlug, func() (any, error) {
		if cached, st := r.providerCacheGet(providerSlug); st == cacheFresh {
			return cached, nil
		}
		return r.queryActiveForProvider(ctx, providerSlug)
	})
	if err != nil {
		return nil, err
	}
	return val.([]Resolved), nil
}

func (r *Repo) queryActiveForProvider(ctx context.Context, providerSlug string) ([]Resolved, error) {
	rows, err := r.db().Query(ctx, `
		SELECT c.id, c.provider_slug, c.label, c.encrypted_value, c.category,
		       p.auth_type, p.compat, COALESCE(p.metadata, '{}'::jsonb)
		FROM gateway_credentials c
		JOIN gateway_providers   p ON p.slug = c.provider_slug
		WHERE c.provider_slug = $1 AND c.status = 'active'
		ORDER BY c.created_at DESC
	`, providerSlug)
	if err != nil {
		return nil, fmt.Errorf("credentials: list active for provider %q: %w", providerSlug, db.LookupError(err))
	}
	defer rows.Close()
	var out []Resolved
	for rows.Next() {
		var (
			credID       uuid.UUID
			credProvider string
			label        string
			encrypted    []byte
			category     *string
			authType     *string
			compat       *string
			providerMeta []byte
		)
		if err := rows.Scan(&credID, &credProvider, &label, &encrypted, &category, &authType, &compat, &providerMeta); err != nil {
			continue
		}
		resolved, aerr := r.assembleResolved(credID, nil, nil, nil, nil,
			credProvider, label, encrypted, authType, compat, providerMeta)
		if aerr != nil {
			continue
		}
		if category != nil {
			resolved.Category = *category
		}
		out = append(out, resolved)
	}
	if rerr := rows.Err(); rerr != nil {
		return nil, db.LookupError(rerr)
	}
	if len(out) == 0 {
		r.providerCache.Delete(providerSlug)
		return nil, nil
	}
	r.providerCachePut(providerSlug, out)
	return out, nil
}

// resolveByCredentialID is the fallback path when no route exists: pull
// credential + provider for the explicit credential_id in one query.
func (r *Repo) resolveByCredentialID(ctx context.Context, credID uuid.UUID, providerSlugFallback string) (Resolved, error) {
	var (
		credProvider string
		label        string
		encrypted    []byte
		category     *string
		authType     *string
		compat       *string
		providerMeta []byte
	)
	err := r.db().QueryRow(ctx, `
		SELECT c.provider_slug, c.label, c.encrypted_value, c.category,
		       p.auth_type, p.compat, COALESCE(p.metadata, '{}'::jsonb)
		FROM gateway_credentials c
		JOIN gateway_providers   p ON p.slug = c.provider_slug
		WHERE c.id = $1 AND c.status = 'active'
	`, credID).Scan(&credProvider, &label, &encrypted, &category, &authType, &compat, &providerMeta)
	if err != nil {
		return Resolved{}, fmt.Errorf("credentials: load %s: %w", credID, db.LookupError(err))
	}
	routeProv := providerSlugFallback
	resolved, aerr := r.assembleResolved(credID, &routeProv, nil, nil, nil,
		credProvider, label, encrypted, authType, compat, providerMeta)
	if aerr != nil {
		return resolved, aerr
	}
	if category != nil {
		resolved.Category = *category
	}
	return resolved, nil
}

func (r *Repo) assembleResolved(
	credID uuid.UUID,
	routeProv, realModelID, baseURL *string,
	dispatchRaw []byte,
	credProvider, label string,
	encrypted []byte,
	authType *string,
	compat *string,
	providerMeta []byte,
) (Resolved, error) {
	plaintext, err := r.cipher.Decrypt(encrypted)
	if err != nil {
		return Resolved{}, fmt.Errorf("credentials: decrypt %s: %w", credID, err)
	}
	apiKey, extras := parseCredentialPayload(plaintext)
	resolved := Resolved{
		CredentialID: credID.String(),
		ProviderSlug: credProvider,
		Label:        label,
		APIKey:       apiKey,
		Extras:       extras,
	}
	if routeProv != nil && *routeProv != "" {
		resolved.ProviderSlug = *routeProv
	}
	if realModelID != nil {
		resolved.RealModelID = *realModelID
	}
	if baseURL != nil {
		resolved.BaseURL = *baseURL
	}
	if len(dispatchRaw) > 0 {
		var dh map[string]string
		if jerr := json.Unmarshal(dispatchRaw, &dh); jerr == nil {
			resolved.DispatchHeader = dh
		}
	}
	if authType != nil {
		resolved.AuthType = *authType
	}
	if compat != nil {
		resolved.Compat = *compat
	}
	if len(providerMeta) > 0 {
		var meta map[string]any
		if jerr := json.Unmarshal(providerMeta, &meta); jerr == nil {
			if dh, ok := meta["dispatch_headers"].(map[string]any); ok {
				if resolved.DispatchHeader == nil {
					resolved.DispatchHeader = make(map[string]string, len(dh))
				}
				for k, v := range dh {
					if _, already := resolved.DispatchHeader[k]; already {
						continue
					}
					if s, ok := v.(string); ok && s != "" {
						resolved.DispatchHeader[k] = s
					}
				}
			}
		}
	}
	return resolved, nil
}

// touchLastUsedAsync updates gateway_credentials.last_used_at in a goroutine
// so it stays off the request hot path.
func (r *Repo) touchLastUsedAsync(credIDStr string) {
	id, err := uuid.Parse(credIDStr)
	if err != nil {
		return
	}
	r.refreshWG.Add(1)
	safego.Go("credentials.touchLastUsedAsync", func() {
		defer r.refreshWG.Done()
		bg, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := r.db().Exec(bg,
			`UPDATE gateway_credentials SET last_used_at = NOW() WHERE id = $1`, id); err != nil {
			log.Warn().Err(err).Str("cred_id", credIDStr).Msg("touch last_used_at failed")
		}
	})
}

type routeRow struct {
	credentialID    uuid.UUID
	providerSlug    string
	realModelID     string
	baseURL         string
	dispatchHeaders map[string]string
}

func (r *Repo) loadDefaultCredentialForProvider(ctx context.Context, providerSlug string) (uuid.UUID, error) {
	var id uuid.UUID
	row := r.db().QueryRow(ctx, `
		SELECT id FROM gateway_credentials
		WHERE provider_slug = $1 AND status = 'active'
		ORDER BY created_at ASC
		LIMIT 1
	`, providerSlug)
	if err := row.Scan(&id); err != nil {
		return uuid.Nil, fmt.Errorf("no active credential for provider %s: %w", providerSlug, db.LookupError(err))
	}
	return id, nil
}

func (r *Repo) loadActiveRoute(ctx context.Context, alias string) (routeRow, error) {
	var (
		credID        uuid.UUID
		provider      *string
		realModel     *string
		baseURL       *string
		dispatchBytes []byte
	)
	row := r.db().QueryRow(ctx, `
		SELECT credential_id, provider_slug, real_model_id, base_url, dispatch_headers
		FROM gateway_routes
		WHERE model_alias = $1
		ORDER BY priority ASC, updated_at DESC
		LIMIT 1
	`, alias)
	if err := row.Scan(&credID, &provider, &realModel, &baseURL, &dispatchBytes); err != nil {
		return routeRow{}, fmt.Errorf("credentials: no active route for alias %q: %w", alias, err)
	}
	rr := routeRow{credentialID: credID}
	if provider != nil {
		rr.providerSlug = *provider
	}
	if realModel != nil {
		rr.realModelID = *realModel
	}
	if baseURL != nil {
		rr.baseURL = *baseURL
	}
	if len(dispatchBytes) > 0 {
		var dh map[string]string
		if err := json.Unmarshal(dispatchBytes, &dh); err == nil {
			rr.dispatchHeaders = dh
		}
	}
	return rr, nil
}

func parseCredentialPayload(plaintext string) (apiKey string, extras map[string]string) {
	plaintext = strings.TrimSpace(plaintext)
	if plaintext == "" {
		return "", nil
	}
	if strings.HasPrefix(plaintext, "{") {
		var asMap map[string]any
		if err := json.Unmarshal([]byte(plaintext), &asMap); err == nil {
			extras = make(map[string]string, len(asMap))
			for k, v := range asMap {
				if s, ok := v.(string); ok {
					extras[k] = s
				}
			}
			for _, candidate := range []string{"api_key", "apiKey", "key", "value", "access_token", "token"} {
				if v, ok := extras[candidate]; ok && v != "" {
					return v, extras
				}
			}
			for _, v := range extras {
				if v != "" {
					return v, extras
				}
			}
		}
	}
	return plaintext, nil
}

var ErrCredentialNotFound = errors.New("credentials: credential not found")
