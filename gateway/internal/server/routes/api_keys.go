package routes

import (
	"encoding/json"
	"errors"
	"github.com/rs/zerolog/log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/background"
	"github.com/tidert/tidert/gateway/internal/db"
)

// APIKeysHandler exposes the CRUD endpoints for personal API keys.
// Mounted under /v1/api-keys/* by server.go ONLY when the feature flag
// TIDE_GATEWAY_API_KEYS_ENABLED is on. If disabled, the routes
// are never registered → clients get 404, never 500.
//
// All endpoints require a valid Authorization Bearer (JWT or another
// API key). The principal is resolved from r.Context (set by the auth
// middleware before this handler runs).
type APIKeysHandler struct {
	DB *db.Pool

	// APIKeyVerifier is the same verifier wired into the auth middleware.
	// The Revoke handler calls Invalidate(keyID) on it the instant the
	// row is soft-deleted, so the LRU cache's 60-second TTL doesn't
	// strand a token that the user just revoked. nil → no invalidation
	// (DB delete only; cached token stays valid up to 60s).
	APIKeyVerifier *auth.APIKeyVerifier
}

// Limits applied at create time. Kept generous — the rate limiter
// + per-user constraints handle abuse separately.
const (
	maxKeysPerUser       = 50
	maxKeyNameLen        = 100
	defaultKeyExpiryDays = 365
	maxKeyExpiryDays     = 365 * 5
)

// validScopes is the closed set of scopes a user can attach to a key.
// Anything else is rejected at create. Keep in sync with downstream
// scope-enforcing handlers when new scopes are added.
//
// "keys:read" / "keys:manage" are listed here so the dashboard CAN grant
// them if explicitly requested, but they should be rare on API keys:
// key lifecycle (create / list / revoke) is meant to flow through the
// JWT session by design — a programmatic key minting other programmatic
// keys is a surface most prod systems forbid.
var validScopes = map[string]bool{
	"chat:write":         true,
	"chat:read":          true,
	"count_tokens:write": true,
	"embeddings:write":   true,
	"models:read":        true,
	"usage:read":         true,
	"audio:write":        true,
	"images:write":       true,
	"videos:write":       true,
	"realtime:write":     true,
	"decisions:write":    true,
	"evals:run":          true,
	"keys:read":          true,
	"keys:manage":        true,
}

type createKeyRequest struct {
	Name        string   `json:"name,omitempty"`
	Scopes      []string `json:"scopes,omitempty"`
	ExpiresDays *int     `json:"expires_days,omitempty"` // omit/null → default 365; explicit 0 → never expire
}

type createKeyResponse struct {
	// `token` is the FULL secret. Returned exactly ONCE on create.
	// Never recoverable from the server again.
	Token     string     `json:"token"`
	ID        string     `json:"id"`
	Prefix    string     `json:"prefix"`
	Name      string     `json:"name,omitempty"`
	Scopes    []string   `json:"scopes"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

type listedKey struct {
	ID         string     `json:"id"`
	Prefix     string     `json:"prefix"`
	Name       string     `json:"name,omitempty"`
	Scopes     []string   `json:"scopes"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// Create issues a brand-new API key for the authenticated user.
// Response carries the full secret EXACTLY ONCE; subsequent GET only
// surfaces the prefix.
func (h *APIKeysHandler) Create(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}

	var req createKeyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, errors.New("EOF")) {
		// Body is optional — name + scopes default if missing — so we
		// ignore EOF and surface only real parse errors.
		if err.Error() != "EOF" {
			writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "invalid json body: "+err.Error()))
			return
		}
	}

	if len(req.Name) > maxKeyNameLen {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "name too long"))
		return
	}

	scopes := req.Scopes
	if len(scopes) == 0 {
		scopes = []string{"chat:write", "models:read"}
	}
	for _, s := range scopes {
		if !validScopes[s] {
			writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "unknown scope: "+s))
			return
		}
	}
	if !callerHoldsScopes(p, scopes) {
		writeJSON(w, http.StatusForbidden, errPayload("forbidden_scope", "caller is not permitted to grant one or more requested scopes"))
		return
	}

	// Quota check: prevent unbounded key spam per user.
	var activeCount int
	err := h.DB.QueryRow(r.Context(),
		`SELECT count(*) FROM gateway_api_keys WHERE user_id = $1 AND revoked_at IS NULL`,
		p.UserID,
	).Scan(&activeCount)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("internal_error")
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "quota check failed"))
		return
	}
	if activeCount >= maxKeysPerUser {
		writeJSON(w, http.StatusTooManyRequests, errPayload("too_many_keys",
			"max active API keys reached; revoke an existing one first"))
		return
	}

	// Expiry handling. Nil → default 365d. 0 → never expires.
	var expiresAt *time.Time
	if req.ExpiresDays == nil {
		t := time.Now().AddDate(0, 0, defaultKeyExpiryDays)
		expiresAt = &t
	} else if *req.ExpiresDays > 0 {
		if *req.ExpiresDays > maxKeyExpiryDays {
			writeJSON(w, http.StatusBadRequest, errPayload("bad_request",
				"expires_days too large; max is 5 years"))
			return
		}
		t := time.Now().AddDate(0, 0, *req.ExpiresDays)
		expiresAt = &t
	}
	// else: req.ExpiresDays == 0 → expiresAt stays nil → never expires.

	token, prefix, hash, err := auth.GenerateAPIKey()
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("internal_error")
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "rng failed"))
		return
	}

	var id string
	var createdAt time.Time
	err = h.DB.QueryRow(r.Context(), `
		INSERT INTO gateway_api_keys (user_id, prefix, hash, name, scopes, expires_at)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5::text[], $6)
		RETURNING id::text, created_at
	`, p.UserID, prefix, hash, req.Name, scopes, expiresAt).Scan(&id, &createdAt)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("internal_error")
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "insert failed: "+err.Error()))
		return
	}

	writeJSON(w, http.StatusCreated, createKeyResponse{
		Token:     token,
		ID:        id,
		Prefix:    prefix,
		Name:      req.Name,
		Scopes:    scopes,
		CreatedAt: createdAt,
		ExpiresAt: expiresAt,
	})
}

// List returns the active API keys for the current user. Secrets are
// NEVER returned — only the prefix + metadata.
func (h *APIKeysHandler) List(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}

	rows, err := h.DB.Query(r.Context(), `
		SELECT id::text, prefix, name, scopes, last_used_at, expires_at, created_at
		FROM gateway_api_keys
		WHERE user_id = $1 AND revoked_at IS NULL
		ORDER BY created_at DESC
	`, p.UserID)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("internal_error")
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "query failed"))
		return
	}
	defer rows.Close()

	out := make([]listedKey, 0, 8)
	for rows.Next() {
		var k listedKey
		var name *string
		if err := rows.Scan(&k.ID, &k.Prefix, &name, &k.Scopes, &k.LastUsedAt, &k.ExpiresAt, &k.CreatedAt); err != nil {
			log.Error().Err(err).Str("path", r.URL.Path).Msg("internal_error")
			writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "scan failed"))
			return
		}
		if name != nil {
			k.Name = *name
		}
		out = append(out, k)
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": out})
}

// Revoke soft-deletes a key. The caller must own the key (anti-cross-
// user-revocation). After revoke, the key is rejected at the next
// cache miss + DB lookup; cache hits keep working up to 60s — that's
// acceptable for a personal-key revoke flow.
func (h *APIKeysHandler) Revoke(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}

	id := strings.TrimSpace(pathParam(r, "id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "missing id"))
		return
	}

	tag, err := h.DB.Exec(r.Context(), `
		UPDATE gateway_api_keys
		SET revoked_at = NOW()
		WHERE id::text = $1
		  AND user_id = $2
		  AND revoked_at IS NULL
	`, id, p.UserID)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("internal_error")
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "update failed"))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found",
			"api key not found, not owned by you, or already revoked"))
		return
	}

	// Cache invalidation: without this, the LRU cache (60s TTL) would
	// keep serving the now-revoked principal for up to a minute,
	// leaving a stolen token alive for the same window. With it,
	// the next call hits the DB → sees revoked_at IS NOT NULL → 401.
	if h.APIKeyVerifier != nil {
		h.APIKeyVerifier.Invalidate(id)
	}
	if h.DB != nil {
		background.Notify(r.Context(), h.DB, background.ChannelConfigCache, "api_key:"+id)
	}

	writeJSON(w, http.StatusOK, map[string]any{"object": "api_key.revoked", "id": id})
}

// Rotate atomically revokes the existing key and creates a new one
// with the same name, scopes, and expiry. Useful when:
//   - You suspect a key may have leaked but don't want downtime: rotate
//     → distribute the new token → old keeps working for ~60s grace
//     window → revoke trigger.
//   - You want to extend a key's lifetime: rotate creates a fresh key
//     with the same expires_days offset.
//
// Returns the SAME shape as Create — including the full secret exactly
// ONCE. The old key is soft-deleted in the same transaction.
func (h *APIKeysHandler) Rotate(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}

	oldID := strings.TrimSpace(pathParam(r, "id"))
	if oldID == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "missing id"))
		return
	}

	// Pull the old key's metadata under FOR UPDATE so a concurrent
	// Revoke can't race us into a partial state.
	tx, err := h.DB.Begin(r.Context())
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("internal_error")
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "tx begin failed"))
		return
	}
	defer func() { _ = tx.Rollback(r.Context()) }() // no-op after commit

	var (
		name      *string
		scopes    []string
		expiresAt *time.Time
	)
	err = tx.QueryRow(r.Context(), `
		SELECT name, scopes, expires_at
		FROM gateway_api_keys
		WHERE id::text = $1
		  AND user_id = $2
		  AND revoked_at IS NULL
		FOR UPDATE
	`, oldID, p.UserID).Scan(&name, &scopes, &expiresAt)
	if err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found",
			"api key not found, not owned by you, or already revoked"))
		return
	}
	if !callerHoldsScopes(p, scopes) {
		writeJSON(w, http.StatusForbidden, errPayload("forbidden_scope", "an API key can only rotate a key whose scopes it holds"))
		return
	}

	// Generate the new key.
	token, prefix, hash, err := auth.GenerateAPIKey()
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("internal_error")
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "rng failed"))
		return
	}

	// Revoke the old + insert the new in the same transaction so a
	// crash mid-rotate never leaves the user keyless.
	if _, err := tx.Exec(r.Context(),
		`UPDATE gateway_api_keys SET revoked_at = NOW() WHERE id::text = $1`,
		oldID,
	); err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("internal_error")
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "revoke failed: "+err.Error()))
		return
	}

	var (
		newID     string
		createdAt time.Time
	)
	nameVal := ""
	if name != nil {
		nameVal = *name
	}
	err = tx.QueryRow(r.Context(), `
		INSERT INTO gateway_api_keys (user_id, prefix, hash, name, scopes, expires_at)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5::text[], $6)
		RETURNING id::text, created_at
	`, p.UserID, prefix, hash, nameVal, scopes, expiresAt).Scan(&newID, &createdAt)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("internal_error")
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "insert failed: "+err.Error()))
		return
	}

	if err := tx.Commit(r.Context()); err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("internal_error")
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "commit failed"))
		return
	}

	// Invalidate the cache for the old key — the new token works
	// immediately, the old is rejected at next cache miss (≤60s grace).
	if h.APIKeyVerifier != nil {
		h.APIKeyVerifier.Invalidate(oldID)
	}
	if h.DB != nil {
		background.Notify(r.Context(), h.DB, background.ChannelConfigCache, "api_key:"+oldID)
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"object":          "api_key.rotated",
		"token":           token,
		"id":              newID,
		"prefix":          prefix,
		"name":            nameVal,
		"scopes":          scopes,
		"created_at":      createdAt,
		"expires_at":      expiresAt,
		"replaces_key_id": oldID,
	})
}

// Stats returns observability data for ONE key — last_used_at, total
// calls in the period, breakdown by provider / model. Enables "this
// key hasn't been used in 30d, safe to revoke" reasoning + the user's
// own audit / cost-attribution dashboards.
func (h *APIKeysHandler) Stats(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}

	keyID := strings.TrimSpace(pathParam(r, "id"))
	if keyID == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "missing id"))
		return
	}

	// Ownership check + pull metadata in one go.
	var (
		name       *string
		prefix     string
		scopes     []string
		lastUsedAt *time.Time
		createdAt  time.Time
		expiresAt  *time.Time
		revokedAt  *time.Time
	)
	err := h.DB.QueryRow(r.Context(), `
		SELECT name, prefix, scopes, last_used_at, created_at, expires_at, revoked_at
		FROM gateway_api_keys
		WHERE id::text = $1 AND user_id = $2
	`, keyID, p.UserID).Scan(&name, &prefix, &scopes, &lastUsedAt, &createdAt, &expiresAt, &revokedAt)
	if err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found",
			"api key not found or not owned by you"))
		return
	}

	// Aggregate usage from gateway_usage_events. We rely on
	// auth_method='api_key' AND api_key_id=X (added by the daemon's
	// downstream usage recorder). Falls back to 0 if those columns
	// haven't been wired yet on every code path — better partial
	// truth than 500ing.
	type providerRow struct {
		Provider     string  `json:"provider"`
		Calls        int64   `json:"calls"`
		PromptTokens int64   `json:"prompt_tokens"`
		TotalTokens  int64   `json:"total_tokens"`
		TotalCostUSD float64 `json:"total_cost_usd"`
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT provider,
		       COUNT(*)::bigint,
		       COALESCE(SUM(prompt_tokens), 0)::bigint,
		       COALESCE(SUM(prompt_tokens + completion_tokens), 0)::bigint,
		       COALESCE(SUM(total_cost_usd), 0)::float8
		FROM gateway_usage_events
		WHERE user_id = $1
		  AND api_key_id::text = $2
		  AND created_at >= NOW() - INTERVAL '30 days'
		GROUP BY provider
		ORDER BY COUNT(*) DESC
	`, p.UserID, keyID)
	byProvider := []providerRow{}
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var pr providerRow
			if err := rows.Scan(&pr.Provider, &pr.Calls, &pr.PromptTokens, &pr.TotalTokens, &pr.TotalCostUSD); err == nil {
				byProvider = append(byProvider, pr)
			}
		}
	}
	// Totals row, indexed.
	var totalCalls int64
	var totalTokens int64
	var totalCost float64
	_ = h.DB.QueryRow(r.Context(), `
		SELECT COUNT(*)::bigint,
		       COALESCE(SUM(prompt_tokens + completion_tokens), 0)::bigint,
		       COALESCE(SUM(total_cost_usd), 0)::float8
		FROM gateway_usage_events
		WHERE user_id = $1
		  AND api_key_id::text = $2
		  AND created_at >= NOW() - INTERVAL '30 days'
	`, p.UserID, keyID).Scan(&totalCalls, &totalTokens, &totalCost)

	resp := map[string]any{
		"object":         "api_key.stats",
		"id":             keyID,
		"prefix":         prefix,
		"scopes":         scopes,
		"created_at":     createdAt,
		"expires_at":     expiresAt,
		"revoked_at":     revokedAt,
		"last_used_at":   lastUsedAt,
		"period":         "30d",
		"total_calls":    totalCalls,
		"total_tokens":   totalTokens,
		"total_cost_usd": totalCost,
		"by_provider":    byProvider,
	}
	if name != nil {
		resp["name"] = *name
	}
	writeJSON(w, http.StatusOK, resp)
}

// avoid unused import errors when pgx isn't directly referenced
var _ = pgx.ErrNoRows

// adminListedKey is the row shape returned by AdminList. It adds the
// user_id, revoked_at and 30-day usage aggregates the personal List
// endpoint omits.
type adminListedKey struct {
	ID           string     `json:"id"`
	UserID       string     `json:"user_id"`
	Prefix       string     `json:"prefix"`
	Name         string     `json:"name,omitempty"`
	Scopes       []string   `json:"scopes"`
	LastUsedAt   *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	RevokedAt    *time.Time `json:"revoked_at,omitempty"`
	TotalCalls   int64      `json:"total_calls"`
	TotalTokens  int64      `json:"total_tokens"`
	TotalCostUSD float64    `json:"total_cost_usd"`
}

// AdminList returns every API key on the platform with 30-day usage
// aggregates joined in. Used by the /admin/api-keys dashboard surface
// where an operator wants to see who owns what, who's burning the most
// tokens, and which keys are dormant and safe to revoke.
//
// Query params:
//   - include_revoked=true  -> also surface revoked rows (default: hide)
//   - user_id=<uuid>        -> filter to a single user
//
// Secrets are NEVER returned. Prefix only.
func (h *APIKeysHandler) AdminList(w http.ResponseWriter, r *http.Request) {
	if !(&AdminHandler{}).requireAdmin(w, r) {
		return
	}
	includeRevoked := r.URL.Query().Get("include_revoked") == "true"
	userFilter := strings.TrimSpace(r.URL.Query().Get("user_id"))

	args := []any{}
	where := []string{}
	if !includeRevoked {
		where = append(where, "k.revoked_at IS NULL")
	}
	if userFilter != "" {
		args = append(args, userFilter)
		where = append(where, "k.user_id = $1")
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = "WHERE " + strings.Join(where, " AND ")
	}

	// Pass 1: metadata only. Always works, never touches usage_events.
	q := `
		SELECT
			k.id::text,
			k.user_id,
			k.prefix,
			k.name,
			k.scopes,
			k.last_used_at,
			k.expires_at,
			k.created_at,
			k.revoked_at
		FROM gateway_api_keys k
		` + whereSQL + `
		ORDER BY k.created_at DESC
	`
	rows, err := h.DB.Query(r.Context(), q, args...)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("internal_error")
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "could not list the keys"))
		return
	}
	defer rows.Close()

	out := make([]adminListedKey, 0, 32)
	for rows.Next() {
		var k adminListedKey
		var name *string
		if err := rows.Scan(
			&k.ID, &k.UserID, &k.Prefix, &name, &k.Scopes,
			&k.LastUsedAt, &k.ExpiresAt, &k.CreatedAt, &k.RevokedAt,
		); err != nil {
			log.Error().Err(err).Str("path", r.URL.Path).Msg("internal_error")
			writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "scan failed: "+err.Error()))
			return
		}
		if name != nil {
			k.Name = *name
		}
		out = append(out, k)
	}

	// Pass 2: 30-day usage aggregates per key. Best-effort - some
	// deployments haven't run the daemon migration that adds
	// `api_key_id` to gateway_usage_events yet. If the column is
	// missing we just leave the counts at 0 and surface metadata only.
	usageRows, uErr := h.DB.Query(r.Context(), `
		SELECT
			api_key_id::text,
			COUNT(*)::bigint,
			COALESCE(SUM(prompt_tokens + completion_tokens), 0)::bigint,
			COALESCE(SUM(total_cost_usd), 0)::float8
		FROM gateway_usage_events
		WHERE created_at >= NOW() - INTERVAL '30 days'
		  AND api_key_id IS NOT NULL
		GROUP BY api_key_id
	`)
	if uErr == nil {
		defer usageRows.Close()
		usage := map[string]struct {
			Calls  int64
			Tokens int64
			Cost   float64
		}{}
		for usageRows.Next() {
			var keyID string
			var calls, tokens int64
			var cost float64
			if err := usageRows.Scan(&keyID, &calls, &tokens, &cost); err == nil {
				usage[keyID] = struct {
					Calls  int64
					Tokens int64
					Cost   float64
				}{calls, tokens, cost}
			}
		}
		for i := range out {
			if u, ok := usage[out[i].ID]; ok {
				out[i].TotalCalls = u.Calls
				out[i].TotalTokens = u.Tokens
				out[i].TotalCostUSD = u.Cost
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": out})
}

// AdminRevoke soft-deletes ANY API key on the platform (no ownership
// check). Intended for operator use when a user-owned key needs
// immediate retirement (compromised, departed user, abuse).
//
// The verifier cache is invalidated the same way as the user-facing
// Revoke so the change takes effect within milliseconds.
func (h *APIKeysHandler) AdminRevoke(w http.ResponseWriter, r *http.Request) {
	if !(&AdminHandler{}).requireAdmin(w, r) {
		return
	}
	id := strings.TrimSpace(pathParam(r, "id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "missing id"))
		return
	}

	tag, err := h.DB.Exec(r.Context(), `
		UPDATE gateway_api_keys
		SET revoked_at = NOW()
		WHERE id::text = $1
		  AND revoked_at IS NULL
	`, id)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("internal_error")
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", "update failed"))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found",
			"api key not found or already revoked"))
		return
	}

	if h.APIKeyVerifier != nil {
		h.APIKeyVerifier.Invalidate(id)
	}
	if h.DB != nil {
		background.Notify(r.Context(), h.DB, background.ChannelConfigCache, "api_key:"+id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "api_key", "id": id, "deleted": true})
}

// EvalRunScope lets an API key run evaluations: claim runs, read their cases
// and report results. It reaches nothing else of the admin API.
const EvalRunScope = "evals:run"

// callerHoldsScopes reports whether the caller may hand out these scopes:
// a signed-in user may, an API key only the scopes it holds itself.
func callerHoldsScopes(p *auth.Principal, scopes []string) bool {
	if p == nil {
		return false
	}
	if p.TokenType != "api_key" {
		for _, s := range scopes {
			if s == EvalRunScope && !p.IsAdmin() {
				return false
			}
		}
		return true
	}
	held := make(map[string]bool, len(p.Roles))
	for _, s := range p.Roles {
		held[s] = true
	}
	for _, s := range scopes {
		if !held[s] {
			return false
		}
	}
	return true
}
