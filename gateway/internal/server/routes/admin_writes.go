package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tidert/tidert/gateway/internal/account"
	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/background"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/safeurl"
)

var providerEnvVarRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)

var forbiddenProviderEnvVars = map[string]bool{
	"DATABASE_URL":                   true,
	"MASTER_KEY":                     true,
	"REDIS_URL":                      true,
	"PGPASSWORD":                     true,
	"POSTGRES_PASSWORD":              true,
	"STRIPE_SECRET_KEY":              true,
	"STRIPE_WEBHOOK_SECRET":          true,
	"AWS_SECRET_ACCESS_KEY":          true,
	"AWS_SESSION_TOKEN":              true,
	"GOOGLE_APPLICATION_CREDENTIALS": true,
	"GITHUB_TOKEN":                   true,
	"GH_TOKEN":                       true,
}

func validateProviderEndpointAndEnv(baseURL, envVar string) error {
	if b := strings.TrimSpace(baseURL); b != "" {
		if err := safeurl.ValidateEndpoint(b, false); err != nil {
			return err
		}
	}
	if e := strings.TrimSpace(envVar); e != "" {
		upper := strings.ToUpper(e)
		if !providerEnvVarRe.MatchString(upper) {
			return errors.New("env_var must be an uppercase environment variable identifier")
		}
		if forbiddenProviderEnvVars[upper] ||
			strings.HasPrefix(upper, "TIDE_") ||
			strings.HasPrefix(upper, "GATEWAY_") ||
			strings.HasPrefix(upper, "STRIPE_") ||
			strings.HasPrefix(upper, "POSTGRES_") ||
			strings.HasPrefix(upper, "REDIS_") ||
			strings.HasPrefix(upper, "LD_") ||
			strings.HasPrefix(upper, "SSH_") {
			return errors.New("env_var references a protected server environment variable")
		}
	}
	return nil
}

func canonicalProviderBase(slug, compat string) string {
	if u, ok := canonicalBaseURLsByProvider[slug]; ok && u != "" {
		return u
	}
	switch compat {
	case "anthropic":
		return "https://api.anthropic.com"
	case "gemini", "google", "google_gemini":
		return canonicalGeminiBaseURL
	}
	return ""
}

// slugIDRe is the canonical shape for IDs that travel as DB primary
// keys + URL path segments: lowercase alphanumeric plus dash and
// underscore, 1-64 chars. Used to reject SQL-injection-style noise
// payloads at the door instead of letting them land as garbage rows.
var slugIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// hasNullByte returns true if s contains a NULL byte. Postgres
// outright rejects NULL bytes in text columns (SQLSTATE 22021), so
// we must filter them at the handler layer or we surface a confusing
// 500 instead of a clean 400.
func hasNullByte(s string) bool {
	return strings.IndexByte(s, 0) >= 0
}

// validateTextFields rejects NULL bytes in every supplied string. Use
// for non-identifier fields (name, description, label) where any
// printable utf-8 is acceptable but NULL bytes are not.
func validateTextFields(fields map[string]string) (string, bool) {
	for name, val := range fields {
		if hasNullByte(val) {
			return name + " contains NULL byte", false
		}
	}
	return "", true
}

type AdminWritesHandler struct {
	*AdminHandler
	Credentials *credentials.Repo
	Cipher      *credentials.Cipher
}

type providerWrite struct {
	Slug       string          `json:"slug"`
	Name       string          `json:"name"`
	BaseURL    string          `json:"base_url"`
	Compat     string          `json:"compat"`
	EnvVar     string          `json:"env_var"`
	AuthType   string          `json:"auth_type"`
	AuthSchema json.RawMessage `json:"auth_schema,omitempty"`
	Metadata   json.RawMessage `json:"metadata,omitempty"`
}

func (h *AdminWritesHandler) CreateProvider(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	var body providerWrite
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.Slug == "" || body.Name == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "slug + name required"))
		return
	}
	if err := validateProviderEndpointAndEnv(body.BaseURL, body.EnvVar); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_endpoint", err.Error()))
		return
	}
	var existingBase, existingCompat *string
	if err := h.DB.QueryRow(r.Context(), `SELECT base_url, compat FROM gateway_providers WHERE slug=$1`, body.Slug).Scan(&existingBase, &existingCompat); err == nil {
		var activeCreds int64
		_ = h.DB.QueryRow(r.Context(), `SELECT COUNT(*) FROM gateway_credentials WHERE provider_slug=$1 AND status='active'`, body.Slug).Scan(&activeCreds)
		if activeCreds > 0 {
			prevOrigin := ptrStrOr(existingBase, "")
			if prevOrigin == "" {
				prevOrigin = canonicalProviderBase(body.Slug, ptrStrOr(existingCompat, ""))
			}
			nextOrigin := strings.TrimSpace(body.BaseURL)
			if nextOrigin == "" {
				nextOrigin = canonicalProviderBase(body.Slug, body.Compat)
			}
			if !safeurl.SameEndpointOrigin(prevOrigin, nextOrigin) {
				writeJSON(w, http.StatusConflict, errPayload("credential_host_mismatch", "revoke or rotate active credentials before changing provider base_url origin"))
				return
			}
		}
	}
	authSchema := []byte("[]")
	if len(body.AuthSchema) > 0 {
		authSchema = body.AuthSchema
	}
	metadata := []byte("{}")
	if len(body.Metadata) > 0 {
		metadata = body.Metadata
	}
	_, err := h.DB.Exec(r.Context(), `
		INSERT INTO gateway_providers (slug, name, base_url, compat, env_var, auth_type, metadata, created_at, updated_at, auth_schema)
		VALUES ($1, $2, NULLIF($3,''), NULLIF($4,''), NULLIF($5,''), COALESCE(NULLIF($6,''), 'api_key'), $7::jsonb, NOW(), NOW(), $8::jsonb)
		ON CONFLICT (slug) DO UPDATE SET
		    name=EXCLUDED.name, base_url=EXCLUDED.base_url, compat=EXCLUDED.compat,
		    env_var=EXCLUDED.env_var, auth_type=EXCLUDED.auth_type,
		    metadata=EXCLUDED.metadata, auth_schema=EXCLUDED.auth_schema,
		    archived_at=NULL, updated_at=NOW()
	`, body.Slug, body.Name, body.BaseURL, body.Compat, body.EnvVar, body.AuthType, string(metadata), string(authSchema))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	_ = account.Reload(r.Context())
	background.Notify(r.Context(), h.DB, background.ChannelConfigCache, "provider")
	writeProviderBySlug(w, r, h.AdminHandler, body.Slug, http.StatusCreated)
}

func writeProviderBySlug(w http.ResponseWriter, r *http.Request, h *AdminHandler, slug string, status int) {
	var name string
	var baseURL, compat, envVar, authType *string
	var metadata, authSchema json.RawMessage
	var archivedAt, updatedAt *time.Time
	var createdAt time.Time
	if err := h.DB.QueryRow(r.Context(), `
		SELECT name, base_url, compat, env_var, auth_type,
		       COALESCE(metadata, '{}'::jsonb), COALESCE(auth_schema, '[]'::jsonb),
		       archived_at, created_at, updated_at
		FROM gateway_providers WHERE slug=$1
	`, slug).Scan(&name, &baseURL, &compat, &envVar, &authType, &metadata, &authSchema, &archivedAt, &createdAt, &updatedAt); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "provider_not_found"))
		return
	}
	var credCount int64
	_ = h.DB.QueryRow(r.Context(), `SELECT COUNT(*) FROM gateway_credentials WHERE provider_slug=$1 AND status='active'`, slug).Scan(&credCount)
	writeJSON(w, status, map[string]any{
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
		"configured":       credCount > 0,
	})
}

func (h *AdminWritesHandler) PatchProvider(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	slug := pathParam(r, "slug")
	var body map[string]any
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if len(body) == 0 {
		writeJSON(w, http.StatusBadRequest, errPayload("empty_body", "no fields to update"))
		return
	}
	newBase, hasBase := "", false
	if rawBase, ok := body["base_url"]; ok {
		hasBase = true
		if rawBase != nil {
			s, ok := rawBase.(string)
			if !ok {
				writeJSON(w, http.StatusBadRequest, errPayload("invalid_field", "base_url must be a string"))
				return
			}
			newBase = s
		}
	}
	newEnv := ""
	if rawEnv, ok := body["env_var"]; ok && rawEnv != nil {
		s, ok := rawEnv.(string)
		if !ok {
			writeJSON(w, http.StatusBadRequest, errPayload("invalid_field", "env_var must be a string"))
			return
		}
		newEnv = s
	}
	if err := validateProviderEndpointAndEnv(newBase, newEnv); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_endpoint", err.Error()))
		return
	}
	if hasBase {
		var existingBase, existingCompat *string
		if err := h.DB.QueryRow(r.Context(), `SELECT base_url, compat FROM gateway_providers WHERE slug=$1`, slug).Scan(&existingBase, &existingCompat); err == nil {
			var activeCreds int64
			_ = h.DB.QueryRow(r.Context(), `SELECT COUNT(*) FROM gateway_credentials WHERE provider_slug=$1 AND status='active'`, slug).Scan(&activeCreds)
			if activeCreds > 0 {
				prevOrigin := ptrStrOr(existingBase, "")
				if prevOrigin == "" {
					prevOrigin = canonicalProviderBase(slug, ptrStrOr(existingCompat, ""))
				}
				nextOrigin := strings.TrimSpace(newBase)
				if nextOrigin == "" {
					nextOrigin = canonicalProviderBase(slug, ptrStrOr(existingCompat, ""))
				}
				if !safeurl.SameEndpointOrigin(prevOrigin, nextOrigin) {
					writeJSON(w, http.StatusConflict, errPayload("credential_host_mismatch", "revoke or rotate active credentials before changing provider base_url origin"))
					return
				}
			}
		}
	}
	setSQL, args, err := buildUpdateSet(body, []string{"name", "base_url", "compat", "env_var", "auth_type", "auth_schema", "metadata"})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_field", err.Error()))
		return
	}
	args = append(args, slug)
	sql := fmt.Sprintf("UPDATE gateway_providers SET %s, updated_at=NOW() WHERE slug=$%d", setSQL, len(args))
	tag, err := h.DB.Exec(r.Context(), sql, args...)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "provider_not_found"))
		return
	}
	_ = account.Reload(r.Context())
	background.Notify(r.Context(), h.DB, background.ChannelConfigCache, "provider")
	writeProviderBySlug(w, r, h.AdminHandler, slug, http.StatusOK)
}

func (h *AdminWritesHandler) ArchiveProvider(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	slug := pathParam(r, "slug")
	var inUse int64
	_ = h.DB.QueryRow(r.Context(), `SELECT COUNT(*) FROM gateway_models WHERE provider_slug=$1 AND archived_at IS NULL`, slug).Scan(&inUse)
	if inUse > 0 {
		writeJSON(w, http.StatusConflict, errPayload("provider_in_use", fmt.Sprintf("%d model(s) still reference '%s'", inUse, slug)))
		return
	}
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM gateway_providers WHERE slug=$1`, slug)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "provider_not_found"))
		return
	}
	_ = account.Reload(r.Context())
	background.Notify(r.Context(), h.DB, background.ChannelConfigCache, "provider")
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "slug": slug})
}

type modelWrite struct {
	Alias                     string          `json:"alias"`
	ProviderSlug              string          `json:"provider_slug"`
	RealModelID               string          `json:"real_model_id"`
	CostPer1KInput            float64         `json:"cost_per_1k_input_tokens"`
	CostPer1KOutput           float64         `json:"cost_per_1k_output_tokens"`
	CostPer1KCacheReadTokens  float64         `json:"cost_per_1k_cache_read_tokens"`
	CostPer1KCacheWriteTokens float64         `json:"cost_per_1k_cache_write_tokens"`
	CostPerMinuteAudio        float64         `json:"cost_per_minute_audio"`
	TokenMultiplier           *float64        `json:"token_multiplier,omitempty"`
	PricingSource             string          `json:"pricing_source,omitempty"`
	MarkupPercent             *float64        `json:"markup_percent,omitempty"`
	PriceTiers                any             `json:"price_tiers,omitempty"`
	CostPerWebSearch          float64         `json:"cost_per_web_search"`
	CostPerImage              float64         `json:"cost_per_image"`
	MaxContextTokens          int             `json:"max_context_tokens"`
	MaxOutputTokens           int             `json:"max_output_tokens"`
	IsCustom                  bool            `json:"is_custom"`
	Metadata                  json.RawMessage `json:"metadata,omitempty"`
	// Modality tag — one of {chat, audio, image, video, realtime,
	// embedding}. Defaults to "chat" when omitted so legacy admin
	// clients keep working without code changes.
	Kind string `json:"kind,omitempty"`
	// Description + reasoning contract (see migration 010). ReasoningType
	// is one of {none, effort, budget, builtin}; ReasoningLevels lists the
	// allowed effort values when ReasoningType == "effort".
	Description       string   `json:"description,omitempty"`
	SupportsReasoning bool     `json:"supports_reasoning"`
	ReasoningType     string   `json:"reasoning_type,omitempty"`
	ReasoningLevels   []string `json:"reasoning_levels,omitempty"`
}

func (h *AdminWritesHandler) CreateModel(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	var body modelWrite
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.Alias == "" || body.ProviderSlug == "" || body.RealModelID == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "alias + provider_slug + real_model_id required"))
		return
	}
	multiplier := 1.0
	if body.TokenMultiplier != nil {
		multiplier = *body.TokenMultiplier
	}
	if msg := validateModelPricing(map[string]float64{
		"cost_per_1k_input_tokens":       body.CostPer1KInput,
		"cost_per_1k_output_tokens":      body.CostPer1KOutput,
		"cost_per_1k_cache_read_tokens":  body.CostPer1KCacheReadTokens,
		"cost_per_1k_cache_write_tokens": body.CostPer1KCacheWriteTokens,
		"cost_per_minute_audio":          body.CostPerMinuteAudio,
		"token_multiplier":               multiplier,
	}); msg != "" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_pricing", msg))
		return
	}
	pricingSource := body.PricingSource
	if pricingSource == "" {
		pricingSource = "auto"
	}
	if msg := validateMargin(pricingSource, body.MarkupPercent); msg != "" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_pricing", msg))
		return
	}
	tiers := []models.PriceTier{}
	if body.PriceTiers != nil {
		t, msg := parsePriceTiers(body.PriceTiers)
		if msg != "" {
			writeJSON(w, http.StatusBadRequest, errPayload("invalid_pricing", msg))
			return
		}
		tiers = t
	}
	if msg := validateUnitPrices(map[string]float64{"cost_per_image": body.CostPerImage}); msg != "" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_pricing", msg))
		return
	}
	if msg := validateWebSearchPrice(body.CostPerWebSearch); msg != "" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_pricing", msg))
		return
	}
	tiersJSON, _ := json.Marshal(tiers)
	metadata := []byte("{}")
	if len(body.Metadata) > 0 {
		metadata = body.Metadata
	}
	kind := body.Kind
	if kind == "" {
		kind = "chat" // sensible default — overwhelming majority of aliases are LLMs
	}
	levels := []byte("[]")
	if len(body.ReasoningLevels) > 0 {
		if b, jerr := json.Marshal(body.ReasoningLevels); jerr == nil {
			levels = b
		}
	}
	_, err := h.DB.Exec(r.Context(), `
		INSERT INTO gateway_models (alias, provider_slug, real_model_id,
		    cost_per_1k_input_tokens, cost_per_1k_output_tokens,
		    cost_per_1k_cache_read_tokens, cost_per_1k_cache_write_tokens,
		    cost_per_minute_audio, max_context_tokens, max_output_tokens,
		    is_custom, metadata, created_at, updated_at, token_multiplier, kind,
		    description, supports_reasoning, reasoning_type, reasoning_levels,
		    pricing_source, markup_percent, price_tiers, cost_per_web_search, cost_per_image)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9,0), NULLIF($10,0), $11, $12::jsonb, NOW(), NOW(), $13, $14,
		    NULLIF($15,''), $16, NULLIF($17,''), $18::jsonb, $19, $20, $21::jsonb, $22, $23)
		ON CONFLICT (alias) DO UPDATE SET
		    provider_slug=EXCLUDED.provider_slug, real_model_id=EXCLUDED.real_model_id,
		    cost_per_1k_input_tokens=EXCLUDED.cost_per_1k_input_tokens,
		    cost_per_1k_output_tokens=EXCLUDED.cost_per_1k_output_tokens,
		    cost_per_1k_cache_read_tokens=EXCLUDED.cost_per_1k_cache_read_tokens,
		    cost_per_1k_cache_write_tokens=EXCLUDED.cost_per_1k_cache_write_tokens,
		    cost_per_minute_audio=EXCLUDED.cost_per_minute_audio,
		    max_context_tokens=EXCLUDED.max_context_tokens,
		    max_output_tokens=EXCLUDED.max_output_tokens,
		    token_multiplier=EXCLUDED.token_multiplier,
		    metadata=EXCLUDED.metadata,
		    kind=EXCLUDED.kind,
		    description=EXCLUDED.description,
		    supports_reasoning=EXCLUDED.supports_reasoning,
		    reasoning_type=EXCLUDED.reasoning_type,
		    reasoning_levels=EXCLUDED.reasoning_levels,
		    pricing_source=EXCLUDED.pricing_source,
		    markup_percent=EXCLUDED.markup_percent,
		    price_tiers=EXCLUDED.price_tiers,
		    cost_per_web_search=EXCLUDED.cost_per_web_search,
		    cost_per_image=EXCLUDED.cost_per_image,
		    is_custom=EXCLUDED.is_custom, archived_at=NULL, updated_at=NOW()
	`,
		body.Alias, body.ProviderSlug, body.RealModelID,
		body.CostPer1KInput, body.CostPer1KOutput,
		body.CostPer1KCacheReadTokens, body.CostPer1KCacheWriteTokens,
		body.CostPerMinuteAudio, body.MaxContextTokens, body.MaxOutputTokens,
		body.IsCustom, string(metadata), multiplier, kind,
		body.Description, body.SupportsReasoning, body.ReasoningType, string(levels),
		pricingSource, body.MarkupPercent, string(tiersJSON), body.CostPerWebSearch, body.CostPerImage,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	writeModelByAlias(w, r, h.AdminHandler, body.Alias, http.StatusCreated)
}

func writeModelByAlias(w http.ResponseWriter, r *http.Request, h *AdminHandler, alias string, status int) {
	var providerSlug, realModelID, kind, description, reasoningType string
	var inputCost, outputCost, cacheRead, cacheWrite, audioCost, tokenMult float64
	var maxContext, maxOutput int
	var isCustom, supportsReasoning bool
	var metadata, reasoningLevels json.RawMessage
	var pricingSource string
	var markup *float64
	var webSearch, perImage float64
	var tiers json.RawMessage
	var archivedAt, updatedAt *time.Time
	var createdAt time.Time
	if err := h.DB.QueryRow(r.Context(), `
		SELECT provider_slug, real_model_id,
		       COALESCE(cost_per_1k_input_tokens,0)::float8,
		       COALESCE(cost_per_1k_output_tokens,0)::float8,
		       COALESCE(cost_per_1k_cache_read_tokens,0)::float8,
		       COALESCE(cost_per_1k_cache_write_tokens,0)::float8,
		       COALESCE(cost_per_minute_audio,0)::float8,
		       COALESCE(token_multiplier,1)::float8,
		       COALESCE(max_context_tokens,0),
		       COALESCE(max_output_tokens,0),
		       is_custom, COALESCE(metadata, '{}'::jsonb),
		       COALESCE(kind, 'chat'),
		       COALESCE(description,''),
		       COALESCE(supports_reasoning,false),
		       COALESCE(reasoning_type,''),
		       COALESCE(reasoning_levels,'[]'::jsonb),
		       archived_at, created_at, updated_at,
		       COALESCE(pricing_source, 'auto'), markup_percent,
		       COALESCE(cost_per_web_search, 0)::float8, COALESCE(price_tiers, '[]'::jsonb), COALESCE(cost_per_image, 0)::float8
		FROM gateway_models WHERE alias=$1
	`, alias).Scan(&providerSlug, &realModelID, &inputCost, &outputCost, &cacheRead, &cacheWrite, &audioCost, &tokenMult, &maxContext, &maxOutput, &isCustom, &metadata, &kind, &description, &supportsReasoning, &reasoningType, &reasoningLevels, &archivedAt, &createdAt, &updatedAt, &pricingSource, &markup, &webSearch, &tiers, &perImage); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "model_not_found"))
		return
	}
	writeJSON(w, status, map[string]any{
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

func (h *AdminWritesHandler) PatchModel(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	alias := pathParam(r, "alias")
	var body map[string]any
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	// Guard the pricing fields BEFORE building the update — a per-1M
	// value fat-fingered into a per-1k field (the ×1000 incident) or a
	// negative price would silently corrupt cost tracking + quota.
	priceCheck := map[string]float64{}
	for _, k := range []string{
		"cost_per_1k_input_tokens", "cost_per_1k_output_tokens",
		"cost_per_1k_cache_read_tokens", "cost_per_1k_cache_write_tokens",
		"cost_per_minute_audio", "token_multiplier",
	} {
		if v, ok := body[k]; ok {
			if f, ok := toFloat(v); ok {
				priceCheck[k] = f
			}
		}
	}
	if msg := validateModelPricing(priceCheck); msg != "" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_pricing", msg))
		return
	}
	if v, ok := body["pricing_source"]; ok {
		src, _ := v.(string)
		if msg := validateMargin(src, nil); msg != "" {
			writeJSON(w, http.StatusBadRequest, errPayload("invalid_pricing", msg))
			return
		}
	}
	if v, ok := body["price_tiers"]; ok {
		if v == nil {
			v = []any{}
		}
		t, msg := parsePriceTiers(v)
		if msg != "" {
			writeJSON(w, http.StatusBadRequest, errPayload("invalid_pricing", msg))
			return
		}
		body["price_tiers"] = t
	}
	if v, ok := body["cost_per_image"]; ok {
		f, ok := toFloat(v)
		if !ok {
			writeJSON(w, http.StatusBadRequest, errPayload("invalid_pricing", "cost_per_image must be a number"))
			return
		}
		if msg := validateUnitPrices(map[string]float64{"cost_per_image": f}); msg != "" {
			writeJSON(w, http.StatusBadRequest, errPayload("invalid_pricing", msg))
			return
		}
	}
	if v, ok := body["cost_per_web_search"]; ok {
		f, ok := toFloat(v)
		if !ok {
			writeJSON(w, http.StatusBadRequest, errPayload("invalid_pricing", "cost_per_web_search must be a number"))
			return
		}
		if msg := validateWebSearchPrice(f); msg != "" {
			writeJSON(w, http.StatusBadRequest, errPayload("invalid_pricing", msg))
			return
		}
	}
	if v, ok := body["markup_percent"]; ok && v != nil {
		m, ok := toFloat(v)
		if !ok {
			writeJSON(w, http.StatusBadRequest, errPayload("invalid_pricing", "markup_percent must be a number or null"))
			return
		}
		if msg := validateMargin("auto", &m); msg != "" {
			writeJSON(w, http.StatusBadRequest, errPayload("invalid_pricing", msg))
			return
		}
	}
	setSQL, args, err := buildUpdateSet(body, []string{
		"provider_slug", "real_model_id",
		"cost_per_1k_input_tokens", "cost_per_1k_output_tokens",
		"cost_per_1k_cache_read_tokens", "cost_per_1k_cache_write_tokens",
		"cost_per_minute_audio", "max_context_tokens", "max_output_tokens",
		"token_multiplier", "is_custom", "metadata", "kind",
		"description", "supports_reasoning", "reasoning_type", "reasoning_levels",
		"pricing_source", "markup_percent", "price_tiers", "cost_per_web_search", "cost_per_image",
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_field", err.Error()))
		return
	}
	args = append(args, alias)
	sql := fmt.Sprintf("UPDATE gateway_models SET %s, updated_at=NOW() WHERE alias=$%d", setSQL, len(args))
	tag, err := h.DB.Exec(r.Context(), sql, args...)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "model_not_found"))
		return
	}
	writeModelByAlias(w, r, h.AdminHandler, alias, http.StatusOK)
}

// ArchiveModel soft-archives a model: it sets archived_at so the model vanishes
// from the client-facing catalog while the row (and every usage_event that
// references it) is preserved. NEVER a hard delete — models are tied to billing
// history. Idempotent: re-archiving keeps the original timestamp.
func (h *AdminWritesHandler) ArchiveModel(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	alias := pathParam(r, "alias")
	tag, err := h.DB.Exec(r.Context(),
		`UPDATE gateway_models SET archived_at = COALESCE(archived_at, now()), updated_at = now() WHERE alias=$1`,
		alias)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "model_not_found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"archived": true, "alias": alias})
}

// UnarchiveModel restores an archived model (clears archived_at) so it appears
// again in the client-facing catalog.
func (h *AdminWritesHandler) UnarchiveModel(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	alias := pathParam(r, "alias")
	tag, err := h.DB.Exec(r.Context(),
		`UPDATE gateway_models SET archived_at = NULL, updated_at = now() WHERE alias=$1`,
		alias)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "model_not_found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"unarchived": true, "alias": alias})
}

// DeleteModel HARD-deletes a model, but ONLY when it has no consumption history:
// a model referenced by any usage event must never be deleted (it would orphan
// billing rows and break cost reports). Consumed models can only be archived.
func (h *AdminWritesHandler) DeleteModel(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	alias := pathParam(r, "alias")

	var used bool
	if err := h.DB.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM gateway_usage_events WHERE model = $1)`, alias,
	).Scan(&used); err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if used {
		writeJSON(w, http.StatusConflict, errPayload("model_in_use",
			"this model has consumption history and cannot be deleted — archive it instead"))
		return
	}

	tag, err := h.DB.Exec(r.Context(), `DELETE FROM gateway_models WHERE alias=$1`, alias)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "model_not_found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "alias": alias})
}

type credentialWrite struct {
	ProviderSlug string            `json:"provider_slug"`
	Label        string            `json:"label"`
	RawValue     *string           `json:"raw_value,omitempty"`
	SecretData   map[string]string `json:"secret_data,omitempty"`
	// Legacy / internal-only alias, kept for back-compat with older callers.
	Secret map[string]string `json:"secret,omitempty"`
	// Category is the tier tag (free, pro, enterprise, ...). Optional;
	// nil pointer = leave unchanged on PATCH, empty string on CREATE
	// means uncategorized.
	Category *string `json:"category,omitempty"`
}

// resolveCredentialSecret expands the {raw_value | secret_data | secret} input
// into the canonical secret_data map. Mirrors tide_gateway.admin_writable_routes._resolve_secret_data.
func resolveCredentialSecret(ctx context.Context, pool *db.Pool, providerSlug string, b credentialWrite) (map[string]string, *errResp) {
	if len(b.SecretData) > 0 {
		return b.SecretData, nil
	}
	if len(b.Secret) > 0 {
		return b.Secret, nil
	}
	if b.RawValue == nil || *b.RawValue == "" {
		return nil, &errResp{Status: http.StatusBadRequest,
			Detail: "credential_payload_empty: provide raw_value or secret_data"}
	}
	var authType string
	_ = pool.QueryRow(ctx,
		`SELECT COALESCE(auth_type, 'api_key') FROM gateway_providers WHERE slug=$1`,
		providerSlug,
	).Scan(&authType)
	if authType == "" {
		authType = "api_key"
	}
	primary := "value"
	if authType == "oauth2" || authType == "claude_code" {
		primary = "access_token"
	}
	return map[string]string{primary: *b.RawValue}, nil
}

type errResp struct {
	Status int
	Detail string
}

func (h *AdminWritesHandler) CreateCredential(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if h.Cipher == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("cipher_unavailable", "credential cipher not initialised"))
		return
	}
	var body credentialWrite
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.ProviderSlug == "" || body.Label == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "provider_slug + label required"))
		return
	}
	secret, errR := resolveCredentialSecret(r.Context(), h.DB, body.ProviderSlug, body)
	if errR != nil {
		writeJSON(w, errR.Status, map[string]any{"detail": errR.Detail})
		return
	}
	plaintext, _ := json.Marshal(secret)
	encrypted, err := h.Cipher.Encrypt(string(plaintext))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("encrypt", err.Error()))
		return
	}
	p, _ := auth.FromContext(r.Context())
	createdBy := ""
	if p != nil {
		createdBy = p.UserID
	}
	id := uuid.New()
	var category *string
	if body.Category != nil && *body.Category != "" {
		category = body.Category
	}
	_, err = h.DB.Exec(r.Context(), `
		INSERT INTO gateway_credentials (id, provider_slug, label, encrypted_value, cipher_version, status, created_at, created_by, live_pool, category)
		VALUES ($1, $2, $3, $4, 1, 'active', NOW(), $5, true, $6)
	`, id, body.ProviderSlug, body.Label, encrypted, createdBy, category)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	// Rebuild plan caches so the new credential is immediately visible
	// to any plan whose allowed_categories includes its tier.
	if h.Categories != nil {
		_ = h.Categories.RebuildAllPlanAllowed(r.Context())
	}
	writeCredentialByID(w, r, h.AdminHandler, id.String(), http.StatusCreated)
}

func writeCredentialByID(w http.ResponseWriter, r *http.Request, h *AdminHandler, credID string, status int) {
	id, err := uuid.Parse(credID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "credential id must be UUID"))
		return
	}
	var providerSlug, label, statusStr string
	var lastUsed *time.Time
	var createdAt time.Time
	var createdBy *string
	var livePool bool
	var category *string
	if err := h.DB.QueryRow(r.Context(), `
		SELECT provider_slug, label, status, last_used_at, created_at, created_by,
		       COALESCE(live_pool, true), category
		FROM gateway_credentials WHERE id=$1
	`, id).Scan(&providerSlug, &label, &statusStr, &lastUsed, &createdAt, &createdBy, &livePool, &category); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "credential_not_found"))
		return
	}
	writeJSON(w, status, map[string]any{
		"id":            id.String(),
		"provider_slug": providerSlug,
		"label":         label,
		"status":        statusStr,
		"last_used_at":  ptrTime(lastUsed),
		"created_at":    createdAt.Format(time.RFC3339),
		"created_by":    ptrStrOr(createdBy, ""),
		"live_pool":     livePool,
		"category":      ptrStr(category),
		"masked_value":  "***",
		"masked_fields": map[string]any{"value": "***"},
	})
}

func (h *AdminWritesHandler) PatchCredential(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	id := pathParam(r, "cred_id")
	credID, err := uuid.Parse(id)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "credential id must be UUID"))
		return
	}
	var body struct {
		Label    *string            `json:"label"`
		Status   *string            `json:"status"`
		LivePool *bool              `json:"live_pool"`
		Secret   *map[string]string `json:"secret"`
		// Category accepts both the empty string (=> set to NULL,
		// "uncategorized") and a slug (=> set to that slug). nil
		// pointer = field absent from payload, leave as-is.
		Category *string `json:"category"`
	}
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	sets := []string{}
	args := []any{}
	idx := 1
	if body.Label != nil {
		sets = append(sets, fmt.Sprintf("label=$%d", idx))
		args = append(args, *body.Label)
		idx++
	}
	if body.Status != nil {
		sets = append(sets, fmt.Sprintf("status=$%d", idx))
		args = append(args, *body.Status)
		idx++
	}
	if body.LivePool != nil {
		sets = append(sets, fmt.Sprintf("live_pool=$%d", idx))
		args = append(args, *body.LivePool)
		idx++
	}
	if body.Category != nil {
		sets = append(sets, fmt.Sprintf("category=$%d", idx))
		if *body.Category == "" {
			args = append(args, nil)
		} else {
			args = append(args, *body.Category)
		}
		idx++
	}
	if body.Secret != nil {
		if h.Cipher == nil {
			writeJSON(w, http.StatusServiceUnavailable, errPayload("cipher_unavailable", "credential cipher not initialised"))
			return
		}
		plaintext, _ := json.Marshal(*body.Secret)
		encrypted, encErr := h.Cipher.Encrypt(string(plaintext))
		if encErr != nil {
			writeJSON(w, http.StatusInternalServerError, errPayload("encrypt", encErr.Error()))
			return
		}
		sets = append(sets, fmt.Sprintf("encrypted_value=$%d", idx))
		args = append(args, encrypted)
		idx++
	}
	if len(sets) == 0 {
		writeJSON(w, http.StatusBadRequest, errPayload("empty_body", "no fields to update"))
		return
	}
	args = append(args, credID)
	sql := fmt.Sprintf("UPDATE gateway_credentials SET %s WHERE id=$%d", strings.Join(sets, ", "), idx)
	tag, err := h.DB.Exec(r.Context(), sql, args...)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "credential not found"))
		return
	}
	if h.Credentials != nil {
		// Same no-op-key bug as RotateCredential: the cache is keyed by
		// "alias:<alias>", never "cred:<id>". Without this, disabling a
		// credential (status: "disabled") or patching its secret kept it
		// dispatchable from cache for up to CredentialTTLSeconds after the
		// write - a real gap for "revoke this leaked key now".
		h.Credentials.InvalidateAll()
	}
	// Tell every other gateway instance in the cluster to drop this
	// credential from its own cache too - without this, only the instance
	// that served the PATCH updates immediately; the rest keep the stale
	// key for up to CredentialTTLSeconds.
	background.Notify(r.Context(), h.DB, background.ChannelConfigCache, "credential:"+credID.String())
	// Category change affects plan→cred allowlist; rebuild.
	if body.Category != nil && h.Categories != nil {
		_ = h.Categories.RebuildAllPlanAllowed(r.Context())
	}
	writeCredentialByID(w, r, h.AdminHandler, credID.String(), http.StatusOK)
}

func (h *AdminWritesHandler) DeleteCredential(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	id := pathParam(r, "cred_id")
	credID, err := uuid.Parse(id)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "credential id must be UUID"))
		return
	}
	var inUse int64
	_ = h.DB.QueryRow(r.Context(), `SELECT COUNT(*) FROM gateway_routes WHERE credential_id=$1`, credID).Scan(&inUse)
	if inUse > 0 {
		writeJSON(w, http.StatusConflict, errPayload("credential_in_use", fmt.Sprintf("%d route(s) point at it", inUse)))
		return
	}
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM gateway_credentials WHERE id = $1`, credID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "credential_not_found"))
		return
	}
	if h.Credentials != nil {
		// Deletion had NO cache invalidation at all - a deleted credential
		// stayed usable from cache for up to CredentialTTLSeconds after
		// the row was gone from the DB.
		h.Credentials.InvalidateAll()
	}
	background.Notify(r.Context(), h.DB, background.ChannelConfigCache, "credential:"+credID.String())
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": credID.String()})
}

type planWrite struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	IsDefault   bool            `json:"is_default"`
	QuotaDef    json.RawMessage `json:"quota_def"`
	// AllowedCategories is the tier whitelist. nil = legacy (every
	// credential reachable). Empty slice = no credentials reachable
	// (locked plan, test only). [] = restrictive.
	AllowedCategories []string `json:"allowed_categories"`
}

func normalizeQuotaDef(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return []byte("{}")
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return raw
	}
	windowResets := map[string]string{
		"per_minute": "fixed",
		"per_hour":   "fixed",
		"per_day":    "fixed_daily",
		"per_week":   "fixed_weekly",
		"per_month":  "fixed_monthly",
	}
	for _, metric := range []string{"requests", "tokens_total", "tokens_input", "tokens_output", "cost_usd", "messages", "audio_seconds", "transcriptions"} {
		mv, ok := m[metric].(map[string]any)
		if !ok {
			continue
		}
		for win, def := range windowResets {
			v, ok := mv[win]
			if !ok {
				continue
			}
			switch n := v.(type) {
			case float64:
				mv[win] = map[string]any{"limit": n, "reset": def}
			case int:
				mv[win] = map[string]any{"limit": n, "reset": def}
			case map[string]any:
				if _, hasReset := n["reset"]; !hasReset {
					n["reset"] = def
				}
				mv[win] = n
			}
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

func (h *AdminWritesHandler) CreatePlan(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	var body planWrite
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.ID == "" || body.Name == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "id + name required"))
		return
	}
	if !slugIDRe.MatchString(body.ID) {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id",
			"plan id must be 1-64 chars of [a-z0-9_-] and start with [a-z0-9]"))
		return
	}
	if msg, ok := validateTextFields(map[string]string{
		"name":        body.Name,
		"description": body.Description,
	}); !ok {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_field", msg))
		return
	}
	quotaJSON := normalizeQuotaDef(body.QuotaDef)
	_, err := h.DB.Exec(r.Context(), `
		INSERT INTO gateway_plans (id, name, description, is_default, quota_def, allowed_categories, created_at, updated_at)
		VALUES ($1, $2, NULLIF($3, ''), $4, $5::jsonb, $6, NOW(), NOW())
	`, body.ID, body.Name, body.Description, body.IsDefault, string(quotaJSON), body.AllowedCategories)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if h.Plans != nil {
		_ = h.Plans.ReloadPlans(r.Context())
	}
	if h.Categories != nil {
		_ = h.Categories.RebuildPlanAllowed(r.Context(), body.ID)
	}
	writePlan(w, r, h.AdminHandler, body.ID, http.StatusOK)
}

func writePlan(w http.ResponseWriter, r *http.Request, h *AdminHandler, planID string, status int) {
	var name string
	var description *string
	var isDefault bool
	var quotaDef []byte
	var createdAt time.Time
	var updatedAt *time.Time
	var allowedCategories []string
	if err := h.DB.QueryRow(r.Context(), `
		SELECT name, description, is_default, COALESCE(quota_def, '{}'::jsonb), allowed_categories, created_at, updated_at
		FROM gateway_plans WHERE id=$1
	`, planID).Scan(&name, &description, &isDefault, &quotaDef, &allowedCategories, &createdAt, &updatedAt); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "plan_not_found: "+planID))
		return
	}
	writeJSON(w, status, map[string]any{
		"id":                 planID,
		"name":               name,
		"description":        ptrStr(description),
		"is_default":         isDefault,
		"quota_def":          jsonRaw(quotaDef),
		"allowed_categories": allowedCategories,
		"created_at":         createdAt.Format(time.RFC3339),
		"updated_at":         ptrTime(updatedAt),
	})
}

func (h *AdminWritesHandler) PutPlan(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	id := pathParam(r, "plan_id")
	var body struct {
		Name        *string         `json:"name"`
		Description *string         `json:"description"`
		IsDefault   *bool           `json:"is_default"`
		QuotaDef    json.RawMessage `json:"quota_def"`
		// AllowedCategories uses RawMessage to distinguish three states
		// json.Marshal cannot encode in a *[]string field:
		//   len(raw)==0       -> field absent from payload, don't touch
		//   string(raw)=="null" -> explicit null, CLEAR the allowlist
		//   "[]" or "[a,b]"   -> set to that slice value
		AllowedCategories json.RawMessage `json:"allowed_categories"`
	}
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	check := map[string]string{}
	if body.Name != nil {
		check["name"] = *body.Name
	}
	if body.Description != nil {
		check["description"] = *body.Description
	}
	if msg, ok := validateTextFields(check); !ok {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_field", msg))
		return
	}
	sets := []string{}
	args := []any{}
	idx := 1
	if body.Name != nil {
		sets = append(sets, fmt.Sprintf("name=$%d", idx))
		args = append(args, *body.Name)
		idx++
	}
	if body.Description != nil {
		sets = append(sets, fmt.Sprintf("description=$%d", idx))
		args = append(args, *body.Description)
		idx++
	}
	if body.IsDefault != nil {
		sets = append(sets, fmt.Sprintf("is_default=$%d", idx))
		args = append(args, *body.IsDefault)
		idx++
	}
	if len(body.QuotaDef) > 0 {
		sets = append(sets, fmt.Sprintf("quota_def=$%d::jsonb", idx))
		args = append(args, string(normalizeQuotaDef(body.QuotaDef)))
		idx++
	}
	if len(body.AllowedCategories) > 0 {
		trimmed := strings.TrimSpace(string(body.AllowedCategories))
		if trimmed == "null" {
			// Explicit null -> clear the allowlist column (back to legacy
			// unrestricted catch-all).
			sets = append(sets, fmt.Sprintf("allowed_categories=$%d::text[]", idx))
			args = append(args, nil)
			idx++
		} else {
			var arr []string
			if err := json.Unmarshal(body.AllowedCategories, &arr); err != nil {
				writeJSON(w, http.StatusBadRequest, errPayload("invalid_allowed_categories", "must be null or array of strings"))
				return
			}
			sets = append(sets, fmt.Sprintf("allowed_categories=$%d", idx))
			args = append(args, arr)
			idx++
		}
	}
	if len(sets) == 0 {
		writeJSON(w, http.StatusBadRequest, errPayload("empty_body", "no fields to update"))
		return
	}
	args = append(args, id)
	sql := fmt.Sprintf("UPDATE gateway_plans SET %s, updated_at=NOW() WHERE id=$%d", strings.Join(sets, ", "), idx)
	tag, err := h.DB.Exec(r.Context(), sql, args...)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "plan not found"))
		return
	}
	if h.Plans != nil {
		_ = h.Plans.ReloadPlans(r.Context())
	}
	// Plan DEFINITION changed → every user assigned to it may now
	// fit (looser limits) or no longer fit (tighter). Clear ALL
	// sticky blocks so the supervisor re-evaluates everyone on the
	// next tick.
	if h.Engine != nil {
		h.Engine.ClearAllBlocks()
	}
	if len(body.AllowedCategories) > 0 && h.Categories != nil {
		_ = h.Categories.RebuildPlanAllowed(r.Context(), id)
		// Bust the response cache: cached chat completions tagged with
		// this plan_id may have been served under the OLD allowed_
		// categories, and the cache key cannot encode the array
		// contents. Without this, a user whose plan just got locked
		// can keep accessing forbidden models by re-sending an
		// identical prompt (cache hit short-circuits resolveModel +
		// FilterByCategory). Clearing is safe: warm entries rebuild
		// in seconds at production traffic.
		if h.ResponseCache != nil {
			h.ResponseCache.Clear()
		}
	}
	writePlan(w, r, h.AdminHandler, id, http.StatusOK)
}

func (h *AdminWritesHandler) DeletePlan(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	id := pathParam(r, "plan_id")
	tag, err := h.DB.Exec(r.Context(), `UPDATE gateway_plans SET archived_at = NOW() WHERE id = $1 AND archived_at IS NULL`, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "plan not found or already archived"))
		return
	}
	if h.Plans != nil {
		_ = h.Plans.ReloadPlans(r.Context())
	}
	if h.Engine != nil {
		h.Engine.ClearAllBlocks()
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "plan_id": id})
}

type userPlanAssign struct {
	PlanID           string          `json:"plan_id"`
	OverrideQuotaDef json.RawMessage `json:"override_quota_def"`
}

type userPlanAssignReq struct {
	PlanID           string          `json:"plan_id"`
	OverrideQuotaDef json.RawMessage `json:"override_quota_def"`
	Reason           string          `json:"reason"`
}

func (h *AdminWritesHandler) AssignUserPlan(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	userID := pathParam(r, "user_id")
	var body userPlanAssignReq
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.PlanID == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "plan_id required"))
		return
	}

	var planExists bool
	_ = h.DB.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM gateway_plans WHERE id=$1)`, body.PlanID).Scan(&planExists)
	if !planExists {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "plan_not_found: "+body.PlanID))
		return
	}

	overrideJSON := body.OverrideQuotaDef
	if len(overrideJSON) == 0 {
		overrideJSON = []byte("{}")
	}
	p, _ := auth.FromContext(r.Context())
	assignedBy := ""
	if p != nil {
		assignedBy = p.UserID
	}
	// Shared write path (upsert + history + local cache invalidation) —
	// kind "" lets the helper auto-derive initial/manual/update. The
	// Stripe webhook calls the same helper with kind="stripe".
	if err := quota.AssignUserPlan(r.Context(), h.DB, h.Plans, h.Engine, userID, body.PlanID, overrideJSON, assignedBy, "", body.Reason); err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":            userID,
		"plan_id":            body.PlanID,
		"override_quota_def": jsonRaw(overrideJSON),
	})
}

func decodeJSON(r *http.Request, dest any) error {
	if r.Body == nil {
		return errors.New("empty body")
	}
	return json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(dest)
}

func badJSON(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusBadRequest, errPayload("invalid_json", err.Error()))
}

// errPayload builds the gateway's dual-format error body:
//
//	{"error": {"message","type","code"},  ← OpenAI wire shape: what SDKs,
//	 "detail": "type: msg"}                 Bifrost and LiteLLM clients parse
//
// The "error" block is the contract of an OpenAI-compatible surface —
// without it every standard client collapses our structured errors into
// a generic "provider API error (status N)". "detail" is the legacy
// shape the dashboard/audit tooling already reads; keep both.
// maxCostPer1KUSD is the hard upper bound on any per-1k token price.
// $1 per 1k tokens == $1000 per 1M tokens — no real model comes close
// (the priciest today, o1-pro output, is ~$0.60/1k). A value above this
// is certainly a per-1M rate fat-fingered into a per-1k field. NOTE: it
// does NOT catch the subtle case of a cheap model's per-1M value landing
// in a plausible per-1k range (e.g. 0.14) — that needs an explicit
// operator confirmation, tracked as a dashboard-side follow-up.
const maxCostPer1KUSD = 1.0

// maxTokenMultiplier bounds the accounting multiplier: a value of 0 makes
// a model's usage free (never counts against token/cost quota), negative
// is nonsensical, and an absurd high value would over-bill.
const maxTokenMultiplier = 1000.0

// validateModelPricing rejects prices that would silently corrupt cost
// tracking and cost-based quota. Returns "" when every provided field is
// sane, else a human-readable reason. Only the keys present in `fields`
// are checked, so it serves both the full CreateModel struct and the
// partial PatchModel map.
func validateModelPricing(fields map[string]float64) string {
	for _, k := range []string{
		"cost_per_1k_input_tokens", "cost_per_1k_output_tokens",
		"cost_per_1k_cache_read_tokens", "cost_per_1k_cache_write_tokens",
		"cost_per_minute_audio",
	} {
		v, ok := fields[k]
		if !ok {
			continue
		}
		if v < 0 {
			return fmt.Sprintf("%s must be >= 0 (got %g)", k, v)
		}
		// cost_per_minute_audio is a different unit; only bound the token
		// prices against the per-1k ceiling.
		if k != "cost_per_minute_audio" && v > maxCostPer1KUSD {
			return fmt.Sprintf("%s=%g exceeds %g/1k ($%.0f/1M) — this is almost certainly a per-1M price entered into a per-1k field",
				k, v, maxCostPer1KUSD, maxCostPer1KUSD*1000)
		}
	}
	if m, ok := fields["token_multiplier"]; ok {
		if m <= 0 || m > maxTokenMultiplier {
			return fmt.Sprintf("token_multiplier must be in (0, %g] (got %g)", maxTokenMultiplier, m)
		}
	}
	return ""
}

// toFloat coerces a JSON-decoded value (float64 for numbers, but strings
// slip in from some clients) to a float. Returns ok=false for anything
// non-numeric.
func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func errPayload(t, msg string) map[string]any {
	var detail string
	if msg == "" {
		detail = t
	} else if t == "" {
		detail = msg
	} else {
		detail = t + ": " + msg
	}
	if msg == "" {
		msg = detail
	}
	return map[string]any{
		"error":  map[string]any{"message": msg, "type": t, "code": t},
		"detail": detail,
	}
}

// jsonbFields lists columns that must be stored as jsonb. Values for these
// fields are JSON-encoded before being bound to the pg query.
var jsonbFields = map[string]bool{
	"metadata":         true,
	"auth_schema":      true,
	"quota_def":        true,
	"reasoning_levels": true,
	"price_tiers":      true,
}

func buildUpdateSet(body map[string]any, allowed []string) (string, []any, error) {
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, a := range allowed {
		allowedSet[a] = struct{}{}
	}
	parts := []string{}
	args := []any{}
	idx := 1
	for k, v := range body {
		if _, ok := allowedSet[k]; !ok {
			// Silent skip rather than 400: matches Pydantic exclude_unset semantics
			// and tolerates dashboards that send extra read-only fields by mistake.
			continue
		}
		if jsonbFields[k] {
			raw, jerr := json.Marshal(v)
			if jerr != nil {
				return "", nil, fmt.Errorf("encode %s: %w", k, jerr)
			}
			parts = append(parts, fmt.Sprintf("%s=$%d::jsonb", k, idx))
			args = append(args, string(raw))
		} else {
			parts = append(parts, fmt.Sprintf("%s=$%d", k, idx))
			args = append(args, v)
		}
		idx++
	}
	if len(parts) == 0 {
		return "", nil, errors.New("no updatable fields")
	}
	return strings.Join(parts, ", "), args, nil
}

var _ = pgx.ErrNoRows
var _ = time.Now

// maxMarkupPercent bounds the margin: ten times the cost at most.
const maxMarkupPercent = 1000

// validateMargin checks where a model's cost comes from and its margin. A
// negative margin is a discount, down to -100% (free).
func validateMargin(pricingSource string, markup *float64) string {
	if pricingSource != "auto" && pricingSource != "price_list" {
		return fmt.Sprintf("pricing_source must be auto or price_list (got %q)", pricingSource)
	}
	if markup != nil && (*markup < -100 || *markup > maxMarkupPercent) {
		return fmt.Sprintf("markup_percent must be between -100 and %d (got %g)", maxMarkupPercent, *markup)
	}
	return ""
}

// maxWebSearchUSD bounds the price of one web search; providers charge
// around a cent.
const maxWebSearchUSD = 1.0

func validateWebSearchPrice(v float64) string {
	if v < 0 || v > maxWebSearchUSD {
		return fmt.Sprintf("cost_per_web_search must be between 0 and %g USD per search (got %g)", maxWebSearchUSD, v)
	}
	return ""
}

// parsePriceTiers reads and checks a model's price tiers: each applies above
// a distinct input size, with per-1k prices bounded like the model's own.
func parsePriceTiers(v any) ([]models.PriceTier, string) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, "price_tiers must be a list"
	}
	var tiers []models.PriceTier
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&tiers); err != nil {
		return nil, "price_tiers must be a list of {above_input_tokens, cost_per_1k_input_tokens, cost_per_1k_output_tokens, cost_per_1k_cache_read_tokens, cost_per_1k_cache_write_tokens}: " + err.Error()
	}
	if len(tiers) > 8 {
		return nil, "price_tiers holds at most 8 tiers"
	}
	seen := map[int]bool{}
	for _, t := range tiers {
		if t.AboveInputTokens <= 0 {
			return nil, "each price tier needs above_input_tokens > 0"
		}
		if seen[t.AboveInputTokens] {
			return nil, fmt.Sprintf("two price tiers start above %d input tokens", t.AboveInputTokens)
		}
		seen[t.AboveInputTokens] = true
		if msg := validateModelPricing(map[string]float64{
			"cost_per_1k_input_tokens": t.CostPer1KInput, "cost_per_1k_output_tokens": t.CostPer1KOutput,
			"cost_per_1k_cache_read_tokens": t.CostPer1KCacheRead, "cost_per_1k_cache_write_tokens": t.CostPer1KCacheWrite,
		}); msg != "" {
			return nil, fmt.Sprintf("price tier above %d: %s", t.AboveInputTokens, msg)
		}
	}
	if tiers == nil {
		tiers = []models.PriceTier{}
	}
	return tiers, ""
}

const maxUnitPriceUSD = 100.0

func validateUnitPrices(prices map[string]float64) string {
	for k, v := range prices {
		if v < 0 || v > maxUnitPriceUSD {
			return fmt.Sprintf("%s must be between 0 and %g USD (got %g)", k, maxUnitPriceUSD, v)
		}
	}
	return ""
}
