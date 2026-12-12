package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"time"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/categories"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/responsecache"
	"github.com/tidert/tidert/gateway/internal/routehealth"
)

type AdminHandler struct {
	MaxDays int
	DB      *db.Pool
	Plans   *quota.Registry
	// Engine is the in-memory quota state. Admin write handlers call
	// Engine.ClearBlock(userID) immediately after a successful DB
	// write so the change takes effect on THIS instance without
	// waiting for the NOTIFY round-trip (the cluster_sync listener
	// covers peer instances; this covers the local one).
	Engine *quota.Engine
	Cipher *credentials.Cipher
	// Health is the per-credential dispatch health store. Used by
	// ListRoutes to populate is_blocked/consecutive_failures/last_error
	// from live state, and by UnblockRoute to force a credential back
	// online ahead of its cooldown.
	Health *routehealth.Store
	// Categories is the credential-category catalogue + per-plan
	// allowlist cache. ListCredentials surfaces the category column;
	// the category-admin endpoints invalidate via the store.
	Categories *categories.Store
	// ResponseCache is the per-user-per-prompt chat-completion cache.
	// Admin handlers that mutate routing/auth-relevant state (plan
	// allowed_categories, credential.category, route wiring) clear
	// this cache so already-served responses can't bypass the new
	// authorisation by re-sending the same prompt.
	ResponseCache *responsecache.Cache
}

func (h *AdminHandler) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		// No principal in context. Two paths land here:
		//   - Auth disabled (tests / local dev) — Authorization header
		//     is absent → bypass admin gate so the dashboard + scripts
		//     work without a JWT.
		//   - Auth on but caller sent no token → 401.
		if r.Header.Get("Authorization") == "" {
			return true
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": "authentication_required"})
		return false
	}
	if !p.IsAdmin() {
		writeJSON(w, http.StatusForbidden, map[string]any{"detail": "admin_role_required"})
		return false
	}
	if auth.AdminSecondFactorMissing(p, r.URL.Path) {
		writeJSON(w, http.StatusForbidden, map[string]any{"detail": "mfa_required"})
		return false
	}
	return true
}

func (h *AdminHandler) ListProviders(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	// Single LEFT JOIN + GROUP BY pulls all providers AND their active
	// credential counts in one round-trip, instead of the previous N+1
	// (1 SELECT providers + 1 COUNT(*) per provider = ~3s on remote DB).
	rows, err := h.DB.Query(r.Context(), `
		SELECT p.slug, p.name, p.base_url, p.compat, p.env_var, p.auth_type,
		       COALESCE(p.metadata, '{}'::jsonb), COALESCE(p.auth_schema, '[]'::jsonb),
		       p.archived_at, p.created_at, p.updated_at,
		       COALESCE(c.cred_count, 0)::bigint AS credential_count
		FROM gateway_providers p
		LEFT JOIN (
			SELECT provider_slug, COUNT(*) AS cred_count
			FROM gateway_credentials
			WHERE status = 'active'
			GROUP BY provider_slug
		) c ON c.provider_slug = p.slug
		WHERE p.archived_at IS NULL
		ORDER BY p.slug ASC
	`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var slug, name string
		var baseURL, compat, envVar, authType *string
		var metadata, authSchema json.RawMessage
		var archivedAt, updatedAt *time.Time
		var createdAt time.Time
		var credCount int64
		if err := rows.Scan(&slug, &name, &baseURL, &compat, &envVar, &authType,
			&metadata, &authSchema, &archivedAt, &createdAt, &updatedAt, &credCount); err != nil {
			continue
		}
		envVarSet := envVar != nil && *envVar != "" && os.Getenv(*envVar) != ""
		out = append(out, map[string]any{
			"slug":             slug,
			"name":             name,
			"base_url":         ptrStr(baseURL),
			"compat":           ptrStr(compat),
			"env_var":          ptrStr(envVar),
			"auth_type":        ptrStrOr(authType, "api_key"),
			"metadata":         jsonRaw(metadata),
			"auth_schema":      jsonRaw(authSchema),
			"archived_at":      ptrTime(archivedAt),
			"created_at":       createdAt.Format(time.RFC3339),
			"updated_at":       ptrTime(updatedAt),
			"credential_count": credCount,
			"configured":       credCount > 0 || envVarSet,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(out), "rows": out})
}

func (h *AdminHandler) countActiveCreds(ctx context.Context, providerSlug string) int64 {
	var n int64
	_ = h.DB.QueryRow(ctx, `SELECT COUNT(*) FROM gateway_credentials WHERE provider_slug=$1 AND status='active'`, providerSlug).Scan(&n)
	return n
}

func (h *AdminHandler) ListCredentials(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT id, provider_slug, label, status, last_used_at, created_at, created_by,
		       COALESCE(live_pool, true), category
		FROM gateway_credentials
		ORDER BY created_at DESC
	`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, providerSlug, label, status string
		var lastUsed *time.Time
		var createdAt time.Time
		var createdBy *string
		var livePool bool
		var category *string
		if err := rows.Scan(&id, &providerSlug, &label, &status, &lastUsed, &createdAt, &createdBy, &livePool, &category); err != nil {
			continue
		}
		out = append(out, map[string]any{
			"id":            id,
			"provider_slug": providerSlug,
			"label":         label,
			"status":        status,
			"last_used_at":  ptrTime(lastUsed),
			"created_at":    createdAt.Format(time.RFC3339),
			"created_by":    ptrStr(createdBy),
			"live_pool":     livePool,
			"category":      ptrStr(category),
			"masked_value":  "***",
			"masked_fields": map[string]any{"value": "***"},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(out), "rows": out})
}

func (h *AdminHandler) ListModels(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT alias, provider_slug, real_model_id,
		       COALESCE(cost_per_1k_input_tokens, 0)::float8,
		       COALESCE(cost_per_1k_output_tokens, 0)::float8,
		       COALESCE(cost_per_1k_cache_read_tokens, 0)::float8,
		       COALESCE(cost_per_1k_cache_write_tokens, 0)::float8,
		       COALESCE(cost_per_minute_audio, 0)::float8,
		       COALESCE(token_multiplier, 1)::float8,
		       COALESCE(max_context_tokens, 0),
		       COALESCE(max_output_tokens, 0),
		       is_custom, COALESCE(metadata, '{}'::jsonb),
		       COALESCE(kind, 'chat'),
		       COALESCE(description,''),
		       COALESCE(supports_reasoning,false),
		       COALESCE(reasoning_type,''),
		       COALESCE(reasoning_levels,'[]'::jsonb),
		       archived_at, created_at, updated_at,
		       COALESCE(pricing_source, 'auto'), markup_percent,
		       COALESCE(cost_per_web_search, 0)::float8, COALESCE(price_tiers, '[]'::jsonb), COALESCE(cost_per_image, 0)::float8
		FROM gateway_models
		-- Admin sees ALL models, including archived ones (archived_at is returned
		-- so the dashboard can badge them and offer Restore). The client-facing
		-- catalog (models/repo.go) still filters archived_at IS NULL.
		ORDER BY archived_at IS NOT NULL, alias ASC
	`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var alias, providerSlug, realModelID, kind, description, reasoningType string
		var inputCost, outputCost, cacheRead, cacheWrite, audioCost, tokenMult float64
		var maxContext, maxOutput int
		var isCustom, supportsReasoning bool
		var metadata, reasoningLevels json.RawMessage
		var archivedAt, updatedAt *time.Time
		var createdAt time.Time
		var pricingSource string
		var markup *float64
		var webSearch, perImage float64
		var tiers json.RawMessage
		if err := rows.Scan(&alias, &providerSlug, &realModelID, &inputCost, &outputCost, &cacheRead, &cacheWrite, &audioCost, &tokenMult, &maxContext, &maxOutput, &isCustom, &metadata, &kind, &description, &supportsReasoning, &reasoningType, &reasoningLevels, &archivedAt, &createdAt, &updatedAt, &pricingSource, &markup, &webSearch, &tiers, &perImage); err != nil {
			writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
			return
		}
		out = append(out, map[string]any{
			"alias":                          alias,
			"provider_slug":                  providerSlug,
			"real_model_id":                  realModelID,
			"cost_per_1k_input_tokens":       inputCost,
			"cost_per_1k_output_tokens":      outputCost,
			"cost_per_1k_cache_read_tokens":  cacheRead,
			"cost_per_1k_cache_write_tokens": cacheWrite,
			"cost_per_minute_audio":          audioCost,
			"token_multiplier":               tokenMult,
			"pricing_source":                 pricingSource,
			"markup_percent":                 markup,
			"cost_per_web_search":            webSearch,
			"cost_per_image":                 perImage,
			"price_tiers":                    jsonRaw(tiers),
			"max_context_tokens":             maxContext,
			"max_output_tokens":              maxOutput,
			"is_custom":                      isCustom,
			"metadata":                       jsonRaw(metadata),
			"kind":                           kind,
			"description":                    description,
			"supports_reasoning":             supportsReasoning,
			"reasoning_type":                 reasoningType,
			"reasoning_levels":               jsonRaw(reasoningLevels),
			"archived_at":                    ptrTime(archivedAt),
			"created_at":                     createdAt.Format(time.RFC3339),
			"updated_at":                     ptrTime(updatedAt),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(out), "rows": out})
}

func (h *AdminHandler) ListPlans(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT id, name, description, is_default,
		       COALESCE(quota_def, '{}'::jsonb),
		       allowed_categories,
		       created_at, updated_at
		FROM gateway_plans
		WHERE archived_at IS NULL
		ORDER BY created_at ASC
	`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name string
		var description *string
		var isDefault bool
		var quotaDef json.RawMessage
		var allowedCategories []string
		var createdAt time.Time
		var updatedAt *time.Time
		if err := rows.Scan(&id, &name, &description, &isDefault, &quotaDef, &allowedCategories, &createdAt, &updatedAt); err != nil {
			continue
		}
		out = append(out, map[string]any{
			"id":                 id,
			"name":               name,
			"description":        ptrStr(description),
			"is_default":         isDefault,
			"quota_def":          jsonRaw(quotaDef),
			"allowed_categories": allowedCategories,
			"created_at":         createdAt.Format(time.RFC3339),
			"updated_at":         ptrTime(updatedAt),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (h *AdminHandler) UserQuotaState(w http.ResponseWriter, r *http.Request) {
	h.UserQuotaStateV2(w, r)
}

func (h *AdminHandler) DiagSystem(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	var providerCount, modelCount, credCount, planCount, routesCount int64
	_ = h.DB.QueryRow(r.Context(), `SELECT COUNT(*) FROM gateway_providers WHERE archived_at IS NULL`).Scan(&providerCount)
	_ = h.DB.QueryRow(r.Context(), `SELECT COUNT(*) FROM gateway_models WHERE archived_at IS NULL`).Scan(&modelCount)
	_ = h.DB.QueryRow(r.Context(), `SELECT COUNT(*) FROM gateway_credentials WHERE status='active'`).Scan(&credCount)
	_ = h.DB.QueryRow(r.Context(), `SELECT COUNT(*) FROM gateway_plans WHERE archived_at IS NULL`).Scan(&planCount)
	_ = h.DB.QueryRow(r.Context(), `SELECT COUNT(*) FROM gateway_routes`).Scan(&routesCount)
	uptime := int64(time.Since(bootTime).Seconds())
	writeJSON(w, http.StatusOK, map[string]any{
		"now_utc":           time.Now().UTC().Format(time.RFC3339),
		"uptime_s":          uptime,
		"worker_pid":        processPID(),
		"rss_mb":            rssMB(),
		"cpu_percent":       cpuPercent(),
		"providers_count":   providerCount,
		"models_count":      modelCount,
		"credentials_count": credCount,
		"routes_count":      routesCount,
		"plans_count":       planCount,
	})
}

func ptrStr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func ptrStrOr(p *string, def string) string {
	if p == nil {
		return def
	}
	return *p
}

func ptrTime(p *time.Time) any {
	if p == nil {
		return nil
	}
	return p.Format(time.RFC3339)
}

type jsonRaw []byte

func (j jsonRaw) MarshalJSON() ([]byte, error) {
	if len(j) == 0 {
		return []byte("{}"), nil
	}
	return j, nil
}

var bootTime = time.Now()

// RequireAdmin answers 403 and returns false unless the caller is an
// administrator, for handlers that live outside AdminHandler.
func (h *AdminHandler) RequireAdmin(w http.ResponseWriter, r *http.Request) bool {
	return h.requireAdmin(w, r)
}
