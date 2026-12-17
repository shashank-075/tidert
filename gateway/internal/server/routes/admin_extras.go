package routes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tidert/tidert/gateway/internal/models"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/gateway/internal/routehealth"

	"github.com/google/uuid"

	"github.com/tidert/tidert/gateway/internal/background"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/safeurl"
)

func scrubSecret(text, secret string) string {
	if secret == "" || text == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "[REDACTED]")
}

// instanceID names the process answering. The live counters below live in one
// process's memory: today there is a single gateway, tomorrow there may be
// several, and each would only ever know its own share. Stamping the source now
// means a future fan-in has something to key on, instead of silently showing a
// fraction of the fleet as if it were the whole.
//
// Resolved once - a hostname lookup has no business on a request.
var instanceIDOnce = sync.OnceValue(func() string {
	if v := strings.TrimSpace(os.Getenv("TIDE_INSTANCE_ID")); v != "" {
		return v
	}
	if hn, err := os.Hostname(); err == nil && hn != "" {
		return hn
	}
	return "unknown"
})

func instanceID() string { return instanceIDOnce() }

func (h *AdminHandler) CredentialsHealth(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT id, provider_slug, label, status FROM gateway_credentials
		ORDER BY provider_slug, label
	`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()

	// The live half. These counters are already maintained on the dispatch
	// path - one atomic add per call - and were simply never read here: every
	// row went out with zeros, so the health view showed a fleet permanently
	// idle. Reading them costs a map snapshot on an admin request; nothing is
	// added to the hot path.
	live := map[string]*routehealth.Health{}
	if h.Health != nil {
		live = h.Health.All()
	}
	now := time.Now()

	out := []map[string]any{}
	for rows.Next() {
		var id uuid.UUID
		var providerSlug, label, status string
		if err := rows.Scan(&id, &providerSlug, &label, &status); err == nil {
			row := map[string]any{
				"cred_id":          id.String(),
				"label":            label,
				"provider_slug":    providerSlug,
				"status":           status,
				"inflight":         0,
				"consecutive_429s": 0,
				"is_429_blocked":   false,
				"blocked_for_s":    0.0,
				"total_dispatched": 0,
			}
			if hh := live[id.String()]; hh != nil {
				row["inflight"] = hh.Inflight
				row["consecutive_429s"] = hh.Consecutive429s
				row["is_429_blocked"] = hh.Blocked
				row["total_dispatched"] = hh.TotalDispatched
				if hh.Blocked && hh.BlockedUntil.After(now) {
					row["blocked_for_s"] = hh.BlockedUntil.Sub(now).Seconds()
				}
			}
			out = append(out, row)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count": len(out),
		"rows":  out,
		// Which process answered. These counters live in one process's memory,
		// so a second instance would report its own share and nothing else -
		// naming the source now keeps the contract honest when that day comes.
		"instance":    instanceID(),
		"observed_at": now.UTC().Format(time.RFC3339),
	})
}

func (h *AdminHandler) CredentialHealthByID(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	credID := pathParam(r, "cred_id")
	if _, err := uuid.Parse(credID); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "credential id must be UUID"))
		return
	}
	out := map[string]any{
		"cred_id":              credID,
		"inflight":             0,
		"consecutive_429s":     0,
		"consecutive_failures": 0,
		"is_429_blocked":       false,
		"is_blocked":           false,
		"blocked_for_s":        0.0,
		"block_reason":         "",
		"total_dispatched":     0,
		"last_error":           "",
		"last_success_at":      nil,
		"last_failure_at":      nil,
		"rate_limit_remaining": -1,
	}
	if h.Health != nil {
		snap := h.Health.Lookup(credID)
		if snap != nil {
			out["inflight"] = snap.Inflight
			out["consecutive_429s"] = snap.Consecutive429s
			out["consecutive_failures"] = snap.ConsecutiveFails
			out["is_429_blocked"] = snap.Blocked && snap.BlockReason == "rate_limit_429"
			out["is_blocked"] = snap.Blocked
			out["block_reason"] = snap.BlockReason
			if snap.Blocked {
				out["blocked_for_s"] = time.Until(snap.BlockedUntil).Seconds()
			}
			out["total_dispatched"] = snap.TotalDispatched
			out["last_error"] = snap.LastError
			if !snap.LastSuccessAt.IsZero() {
				out["last_success_at"] = snap.LastSuccessAt.Format(time.RFC3339)
			}
			if !snap.LastFailureAt.IsZero() {
				out["last_failure_at"] = snap.LastFailureAt.Format(time.RFC3339)
			}
			out["rate_limit_remaining"] = snap.RateLimitRemaining
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *AdminHandler) GetCredential(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	credID := pathParam(r, "cred_id")
	id, err := uuid.Parse(credID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "credential id must be UUID"))
		return
	}
	var providerSlug, label, status string
	var lastUsed *time.Time
	var createdAt time.Time
	var createdBy *string
	var livePool bool
	if err := h.DB.QueryRow(r.Context(), `
		SELECT provider_slug, label, status, last_used_at, created_at, created_by, COALESCE(live_pool, true)
		FROM gateway_credentials WHERE id=$1
	`, id).Scan(&providerSlug, &label, &status, &lastUsed, &createdAt, &createdBy, &livePool); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "credential_not_found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":            id.String(),
		"provider_slug": providerSlug,
		"label":         label,
		"status":        status,
		"last_used_at":  ptrTime(lastUsed),
		"created_at":    createdAt.Format(time.RFC3339),
		"created_by":    ptrStrOr(createdBy, ""),
		"live_pool":     livePool,
		"masked_value":  "***",
		"masked_fields": map[string]any{"value": "***"},
	})
}

func (h *AdminHandler) GetProvider(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	slug := pathParam(r, "slug")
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
	envSet := envVar != nil && *envVar != "" && os.Getenv(*envVar) != ""
	writeJSON(w, http.StatusOK, map[string]any{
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
		"configured":       credCount > 0 || envSet,
	})
}

// canonicalBaseURLsByProvider mirrors the hardcoded defaults Python uses when
// a provider row has no base_url but a known slug.
var canonicalBaseURLsByProvider = map[string]string{
	"openai":     "https://api.openai.com/v1",
	"deepseek":   "https://api.deepseek.com/v1",
	"xai":        "https://api.x.ai/v1",
	"mistral":    "https://api.mistral.ai/v1",
	"groq":       "https://api.groq.com/openai/v1",
	"perplexity": "https://api.perplexity.ai",
	// OpenAI-compatible inference providers / aggregators. Without these
	// entries the dashboard's "list upstream models" picker returns
	// no_base_url and the user can't pick a real_model_id.
	"nvidia_nim":   "https://integrate.api.nvidia.com/v1",
	"together_ai":  "https://api.together.xyz/v1",
	"fireworks_ai": "https://api.fireworks.ai/inference/v1",
	"openrouter":   "https://openrouter.ai/api/v1",
	"cerebras":     "https://api.cerebras.ai/v1",
	"cohere":       "https://api.cohere.ai/compatibility/v1",
	"hyperbolic":   "https://api.hyperbolic.xyz/v1",
	"sambanova":    "https://api.sambanova.ai/v1",
	"parasail":     "https://api.parasail.io/v1",
	"featherless":  "https://api.featherless.ai/v1",
	"huggingface":  "https://api-inference.huggingface.co/v1",
}

// canonicalGeminiBaseURL is the Google Generative Language API root for the
// gemini compat. Listed separately because it uses a different response
// shape ({"models":[{"name","displayName",...}]}) than the OpenAI-style
// {"data":[{"id",...}]} most other providers expose.
const canonicalGeminiBaseURL = "https://generativelanguage.googleapis.com"

// buildUpstreamModelsRequest builds the GET request (URL + headers) that
// probes a provider's model catalogue endpoint with a given decrypted API
// key, per its declared compat mode. Shared by ProviderUpstreamModels
// (lists the catalogue for the model-creation autocomplete) and
// TestCredential (fires the same request but only cares about the status
// code - a live yes/no on whether the upstream actually accepts this key).
// `reason` is non-empty when the compat mode can't be probed this way
// (bedrock/vertex/azure) or when required config is missing.
func buildUpstreamModelsRequest(slug, baseURL, compat, authType, apiKey string, metadata json.RawMessage) (url string, headers http.Header, isGemini bool, reason string) {
	headers = http.Header{}
	switch compat {
	case "openai", "openai_compat":
		canonical := baseURL
		if canonical == "" {
			canonical = canonicalBaseURLsByProvider[slug]
		}
		if canonical == "" {
			return "", nil, false, "no_base_url"
		}
		url = canonical + "/models"
		if apiKey != "" {
			headers.Set("Authorization", "Bearer "+apiKey)
		}
	case "gemini", "google", "google_gemini":
		canonical := baseURL
		if canonical == "" {
			canonical = canonicalGeminiBaseURL
		}
		if apiKey == "" {
			return "", nil, false, "no_api_key"
		}
		url = canonical + "/v1beta/models?key=" + apiKey
		isGemini = true
	case "anthropic":
		canonical := baseURL
		if canonical == "" {
			canonical = "https://api.anthropic.com"
		}
		url = canonical + "/v1/models"
		if authType == "claude_code" {
			if apiKey != "" {
				headers.Set("Authorization", "Bearer "+apiKey)
			}
			headers.Set("anthropic-beta", "oauth-2025-04-20,claude-code-20250219")
		} else if apiKey != "" {
			headers.Set("x-api-key", apiKey)
		}
		headers.Set("anthropic-version", "2023-06-01")
	case "bedrock":
		return "", nil, false, "bedrock_uses_sigv4"
	case "vertex_ai":
		return "", nil, false, "vertex_uses_sa_json"
	case "azure":
		return "", nil, false, "azure_per_deployment"
	default:
		return "", nil, false, "unknown_compat:" + compat
	}

	// dispatch_headers from metadata.dispatch_headers
	var meta map[string]any
	if jerr := json.Unmarshal(metadata, &meta); jerr == nil {
		if dh, ok := meta["dispatch_headers"].(map[string]any); ok {
			for k, v := range dh {
				if headers.Get(k) != "" {
					continue
				}
				if s, ok := v.(string); ok {
					headers.Set(k, s)
				} else {
					headers.Set(k, fmt.Sprintf("%v", v))
				}
			}
		}
	}

	if url == "" {
		return "", nil, false, "no_url"
	}
	return url, headers, isGemini, ""
}

// buildUpstreamProbeRequest is buildUpstreamModelsRequest without the
// Gemini-parsing flag - TestCredential only checks the HTTP status, it
// never parses the response body into a model list.
func buildUpstreamProbeRequest(slug, baseURL, compat, authType, apiKey string, metadata json.RawMessage) (url string, headers http.Header, reasonOrErr string) {
	u, h, _, reason := buildUpstreamModelsRequest(slug, baseURL, compat, authType, apiKey, metadata)
	return u, h, reason
}

func (h *AdminHandler) ProviderUpstreamModels(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	slug := pathParam(r, "slug")

	var name string
	var baseURLRaw, compatRaw, authTypeRaw *string
	var metadata json.RawMessage
	if err := h.DB.QueryRow(r.Context(), `
		SELECT name, base_url, compat, auth_type, COALESCE(metadata, '{}'::jsonb)
		FROM gateway_providers WHERE slug=$1 AND archived_at IS NULL
	`, slug).Scan(&name, &baseURLRaw, &compatRaw, &authTypeRaw, &metadata); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "provider_not_found"))
		return
	}
	baseURL := strings.TrimRight(ptrStrOr(baseURLRaw, ""), "/")
	compat := ptrStrOr(compatRaw, "")
	authType := ptrStrOr(authTypeRaw, "api_key")

	respondReason := func(reason string) {
		writeJSON(w, http.StatusOK, map[string]any{
			"provider_slug": slug,
			"count":         0,
			"rows":          []any{},
			"reason":        reason,
		})
	}

	// Find the most recent active credential for this provider.
	var credID uuid.UUID
	var encryptedValue []byte
	err := h.DB.QueryRow(r.Context(), `
		SELECT id, encrypted_value
		FROM gateway_credentials
		WHERE provider_slug=$1 AND status='active'
		ORDER BY created_at DESC
		LIMIT 1
	`, slug).Scan(&credID, &encryptedValue)
	if err != nil {
		respondReason("no_active_credential")
		return
	}

	cipherInst := h.cipherForUpstream()
	if cipherInst == nil {
		respondReason("credential_unreadable")
		return
	}
	plaintext, derr := cipherInst.Decrypt(encryptedValue)
	if derr != nil {
		respondReason("credential_unreadable")
		return
	}
	var secret map[string]string
	if jerr := json.Unmarshal([]byte(plaintext), &secret); jerr != nil {
		respondReason("credential_unreadable")
		return
	}
	apiKey := secret["api_key"]
	if apiKey == "" {
		apiKey = secret["value"]
	}
	if apiKey == "" {
		apiKey = secret["access_token"]
	}

	url, headers, isGemini, reason := buildUpstreamModelsRequest(slug, baseURL, compat, authType, apiKey, metadata)
	if reason != "" {
		respondReason(reason)
		return
	}

	if err := safeurl.ValidateEndpoint(url, false); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("blocked_endpoint", scrubSecret(err.Error(), apiKey)))
		return
	}
	req, rerr := http.NewRequestWithContext(r.Context(), http.MethodGet, url, nil)
	if rerr != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("request_build", scrubSecret(rerr.Error(), apiKey)))
		return
	}
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Set(k, v)
		}
	}

	client := safeurl.NewClient(15*time.Second, false)
	resp, herr := client.Do(req)
	if herr != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("upstream_unreachable", scrubSecret(herr.Error(), apiKey)))
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		respondReason(fmt.Sprintf("upstream_auth_failed_%d", resp.StatusCode))
		return
	}
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		preview := scrubSecret(string(bodyBytes), apiKey)
		if len(preview) > 200 {
			preview = preview[:200]
		}
		writeJSON(w, resp.StatusCode, errPayload("upstream_error", preview))
		return
	}

	var body map[string]any
	if jerr := json.Unmarshal(bodyBytes, &body); jerr != nil {
		respondReason("non_json")
		return
	}

	// Gemini ships {"models":[{"name":"models/gemini-2.0-flash","displayName":"Gemini 2.0 Flash",...}]}
	// instead of OpenAI's {"data":[{"id",...}]}. Branch the parser so the
	// rest of the pipeline (sort + writeJSON) stays shared.
	var modelRows []map[string]any
	if isGemini {
		rawModels, ok := body["models"].([]any)
		if !ok {
			respondReason("unexpected_shape")
			return
		}
		for _, entry := range rawModels {
			e, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			rawName, _ := e["name"].(string)
			if rawName == "" {
				continue
			}
			id := strings.TrimPrefix(rawName, "models/")
			display, _ := e["displayName"].(string)
			if display == "" {
				display = id
			}
			modelRows = append(modelRows, map[string]any{
				"id":           id,
				"display_name": display,
				"owned_by":     "google",
				"created":      nil,
			})
		}
		sort.SliceStable(modelRows, func(i, j int) bool {
			return modelRows[i]["id"].(string) < modelRows[j]["id"].(string)
		})
		out := modelRows
		if out == nil {
			out = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"provider_slug": slug,
			"count":         len(out),
			"rows":          out,
		})
		return
	}

	rawData, ok := body["data"].([]any)
	if !ok {
		respondReason("unexpected_shape")
		return
	}

	for _, entry := range rawData {
		e, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		idVal, _ := e["id"].(string)
		if idVal == "" {
			continue
		}
		display, _ := e["display_name"].(string)
		if display == "" {
			if nm, ok := e["name"].(string); ok && nm != "" {
				display = nm
			} else {
				display = idVal
			}
		}
		ownedBy, _ := e["owned_by"].(string)
		created := e["created"]
		if created == nil {
			created = e["created_at"]
		}
		modelRows = append(modelRows, map[string]any{
			"id":           idVal,
			"display_name": display,
			"owned_by":     ownedBy,
			"created":      created,
		})
	}
	sort.SliceStable(modelRows, func(i, j int) bool {
		return modelRows[i]["id"].(string) < modelRows[j]["id"].(string)
	})

	out := modelRows
	if out == nil {
		out = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"provider_slug": slug,
		"count":         len(out),
		"rows":          out,
	})
}

// cipherForUpstream returns the credential cipher in a method-accessible way.
// AdminHandler doesn't carry it directly, so we look it up via the writes
// handler when available; otherwise upstream-models cannot decrypt and
// returns "credential_unreadable".
func (h *AdminHandler) cipherForUpstream() *credentials.Cipher {
	if h.Cipher != nil {
		return h.Cipher
	}
	return nil
}

func (h *AdminHandler) GetModelByAlias(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	alias := pathParam(r, "alias")
	var providerSlug, realModelID string
	var inputCost, outputCost, cacheRead, cacheWrite, audioCost, tokenMult float64
	var maxContext int
	var isCustom bool
	var metadata json.RawMessage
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
		       is_custom, COALESCE(metadata, '{}'::jsonb),
		       archived_at, created_at, updated_at
		FROM gateway_models WHERE alias=$1
	`, alias).Scan(&providerSlug, &realModelID, &inputCost, &outputCost, &cacheRead, &cacheWrite, &audioCost, &tokenMult, &maxContext, &isCustom, &metadata, &archivedAt, &createdAt, &updatedAt); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "model_not_found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"alias":                          alias,
		"provider_slug":                  providerSlug,
		"real_model_id":                  realModelID,
		"cost_per_1k_input_tokens":       inputCost,
		"cost_per_1k_output_tokens":      outputCost,
		"cost_per_1k_cache_read_tokens":  cacheRead,
		"cost_per_1k_cache_write_tokens": cacheWrite,
		"cost_per_minute_audio":          audioCost,
		"token_multiplier":               tokenMult,
		"max_context_tokens":             maxContext,
		"is_custom":                      isCustom,
		"metadata":                       jsonRaw(metadata),
		"archived_at":                    ptrTime(archivedAt),
		"created_at":                     createdAt.Format(time.RFC3339),
		"updated_at":                     ptrTime(updatedAt),
	})
}

func (h *AdminHandler) GetPlan(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	planID := pathParam(r, "plan_id")
	var name string
	var description *string
	var isDefault bool
	var quotaDef json.RawMessage
	var allowedCategories []string
	var createdAt time.Time
	var updatedAt *time.Time
	if err := h.DB.QueryRow(r.Context(), `
		SELECT name, description, is_default, COALESCE(quota_def, '{}'::jsonb), allowed_categories, created_at, updated_at
		FROM gateway_plans WHERE id=$1
	`, planID).Scan(&name, &description, &isDefault, &quotaDef, &allowedCategories, &createdAt, &updatedAt); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "plan_not_found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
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

func (h *AdminWritesHandler) RotateCredential(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	credID := pathParam(r, "cred_id")
	id, err := uuid.Parse(credID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "credential id must be UUID"))
		return
	}
	var body struct {
		RawValue   *string           `json:"raw_value,omitempty"`
		SecretData map[string]string `json:"secret_data,omitempty"`
		Secret     map[string]string `json:"secret,omitempty"`
	}
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if h.Cipher == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("cipher_unavailable", "cipher not initialised"))
		return
	}
	var providerSlug string
	if err := h.DB.QueryRow(r.Context(),
		`SELECT provider_slug FROM gateway_credentials WHERE id=$1`, id,
	).Scan(&providerSlug); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "credential_not_found"))
		return
	}
	secret, errR := resolveCredentialSecret(r.Context(), h.DB, providerSlug,
		credentialWrite{RawValue: body.RawValue, SecretData: body.SecretData, Secret: body.Secret},
	)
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
	tag, err := h.DB.Exec(r.Context(), `UPDATE gateway_credentials SET encrypted_value=$1 WHERE id=$2`, encrypted, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "credential_not_found"))
		return
	}
	if h.Credentials != nil {
		// The resolved-credential cache is keyed by "alias:<alias>", never
		// by credential id - Invalidate("cred:"+id) was a no-op (deleting a
		// key that's never stored), so a rotated secret kept serving the
		// OLD key to any alias already cached (up to CredentialTTLSeconds,
		// 60s default) instead of picking up the new one immediately.
		h.Credentials.InvalidateAll()
	}
	background.Notify(r.Context(), h.DB, background.ChannelConfigCache, "credential:"+id.String())
	h.GetCredential(w, r)
}

func (h *AdminWritesHandler) PutUserOverage(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	userID := pathParam(r, "user_id")
	var body struct {
		ExtraUsageDef json.RawMessage `json:"extra_usage_def"`
		Reason        string          `json:"reason"`
	}
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if len(body.ExtraUsageDef) == 0 {
		body.ExtraUsageDef = []byte("{}")
	}
	_, err := h.DB.Exec(r.Context(), `
		UPDATE gateway_user_plans SET extra_usage_def=$1::jsonb, override_reason=$2, updated_at=NOW()
		WHERE user_id=$3
	`, string(body.ExtraUsageDef), body.Reason, userID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	h.invalidateUserQuota(userID)
	writeJSON(w, http.StatusOK, map[string]any{"user_id": userID, "updated": true})
}

// CreditUserWallet tops up (or sets) a user's USD overage wallet — cash spent
// AFTER the plan limit, drained by real request cost, persisting across cycles.
// Same write path a future self-service Stripe top-up will reuse. Clears the
// sticky block so the user is unblocked on their very next request.
func (h *AdminWritesHandler) CreditUserWallet(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	userID := pathParam(r, "user_id")
	var body struct {
		AmountUSD float64 `json:"amount_usd"`
		Mode      string  `json:"mode"` // "add" (default) | "set"
		Reason    string  `json:"reason"`
	}
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.AmountUSD < 0 {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_amount", "amount_usd must be >= 0"))
		return
	}
	var (
		balance float64
		err     error
	)
	if body.Mode == "set" {
		balance, err = h.DB.SetOverage(r.Context(), userID, body.AmountUSD)
	} else {
		balance, err = h.DB.CreditOverage(r.Context(), userID, body.AmountUSD)
	}
	if errors.Is(err, db.ErrNoDefaultPlan) {
		writeJSON(w, http.StatusConflict, errPayload("no_default_plan", "No default plan is configured, so a plan row can't be created to hold the wallet."))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if h.Engine != nil {
		h.Engine.SetOverageBalance(userID, balance) // RAM mirror, so the gate sees it now
	}
	h.invalidateUserQuota(userID) // lift the sticky block immediately
	background.Notify(r.Context(), h.DB, background.ChannelConfigCache, "wallet:"+userID)
	writeJSON(w, http.StatusOK, map[string]any{"user_id": userID, "balance_usd": balance})
}

func (h *AdminWritesHandler) DeleteUserOverage(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	userID := pathParam(r, "user_id")
	_, err := h.DB.Exec(r.Context(), `UPDATE gateway_user_plans SET extra_usage_def='{}'::jsonb, override_reason=NULL, updated_at=NOW() WHERE user_id=$1`, userID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	h.invalidateUserQuota(userID)
	writeJSON(w, http.StatusOK, map[string]any{"user_id": userID, "deleted": true})
}

func (h *AdminWritesHandler) DeleteUserPlan(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	userID := pathParam(r, "user_id")
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM gateway_user_plans WHERE user_id=$1`, userID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "user_plan_not_found"))
		return
	}
	h.invalidateUserQuota(userID)
	writeJSON(w, http.StatusOK, map[string]any{"user_id": userID, "deleted": true})
}

// invalidateUserQuota is the shared helper every quota-write handler
// calls right after a successful DB UPDATE/DELETE. It drops the
// cached plan resolution + clears the sticky block for THIS user on
// THIS instance so the change takes effect on the very next request.
// Peer instances pick it up via the cluster_sync NOTIFY a few ms later.
func (h *AdminWritesHandler) invalidateUserQuota(userID string) {
	if userID == "" {
		return
	}
	if h.Plans != nil {
		h.Plans.InvalidateUser(userID)
	}
	if h.Engine != nil {
		h.Engine.ClearBlock(userID)
	}
}

func (h *AdminHandler) GetUserPlan(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	userID := pathParam(r, "user_id")
	var planID string
	var overrideQuotaDef, extraUsage json.RawMessage
	var assignedAt time.Time
	if err := h.DB.QueryRow(r.Context(), `
		SELECT plan_id, COALESCE(override_quota_def, '{}'::jsonb), COALESCE(extra_usage_def, '{}'::jsonb), assigned_at
		FROM gateway_user_plans WHERE user_id=$1
	`, userID).Scan(&planID, &overrideQuotaDef, &extraUsage, &assignedAt); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "user_plan_not_found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":            userID,
		"plan_id":            planID,
		"override_quota_def": jsonRaw(overrideQuotaDef),
		"extra_usage_def":    jsonRaw(extraUsage),
		"assigned_at":        assignedAt.Format(time.RFC3339),
	})
}

// Mirrors the Python gateway's runtime_settings_routes._SURFACED_FLAGS.
//
// `implemented` = "the gateway-go runtime actually reads this value
// before deciding behaviour". If false, the flag is currently a
// display-only field: toggling it persists to gateway_runtime_settings
// but no code path consults the row at request time. The dashboard
// uses this flag to render a "(not wired)" badge and disable the
// toggle so operators are not surprised by silent no-ops.
//
// Wire the flag → flip implemented to true → ship. The hot path
// already has plumbing for these features (responsecache, failover,
// truncation, quota); only the live-config read is missing.
var surfacedRuntimeFlags = []map[string]any{
	{"key": models.DefaultMarkupKey, "group": "pricing", "kind": "float",
		"label": "Default margin (%)", "min": -100, "max": maxMarkupPercent,
		"description": "Added on top of the cost of every model without its own margin. Billed = cost × price multiplier × (1 + margin). Negative = a discount.",
		"implemented": true},
	{"key": "cache_enabled", "group": "cache", "kind": "bool",
		"label":       "Response cache",
		"description": "Master switch. Off = zero overhead, no Redis call.",
		"implemented": false},
	{"key": "cache_default_ttl_seconds", "group": "cache", "kind": "int",
		"label": "Cache TTL (s)", "min": 10, "max": 86400,
		"description": "How long every cached response stays fresh.",
		"implemented": false},
	{"key": "cache_lookup_timeout_ms", "group": "cache", "kind": "int",
		"label": "Lookup timeout (ms)", "min": 1, "max": 200,
		"description": "Hard cap on the cache GET. Slow Redis = silent miss.",
		"implemented": false},

	{"key": "failover_enabled", "group": "failover", "kind": "bool",
		"label":       "Cross-provider failover",
		"description": "Master switch. Off = single attempt, upstream error bubbles up.",
		"implemented": false},
	{"key": "failover_max_attempts", "group": "failover", "kind": "int",
		"label": "Max failover attempts", "min": 1, "max": 16,
		"description": "Cap on routes the dispatch loop will try per request.",
		"implemented": false},
	{"key": "failover_max_inflight_per_credential", "group": "failover", "kind": "int",
		"label": "Inflight cap per credential", "min": 0, "max": 1000,
		"description": "0 = unlimited. >0 enables load-aware spill to next route.",
		"implemented": false},
	{"key": "balance_failover_enabled", "group": "failover", "kind": "bool",
		"label":       "Balance-aware failover",
		"description": "Cascade to next route on insufficient-balance / out-of-credit errors. Requires master failover ON.",
		"implemented": false},
	{"key": "balance_failover_cooldown_seconds", "group": "failover", "kind": "int",
		"label": "Balance cooldown (s)", "min": 0, "max": 86400,
		"description": "How long an out-of-credit route stays blocked.",
		"implemented": false},

	{"key": "truncate_enabled", "group": "truncate", "kind": "bool",
		"label":       "Auto-truncation safety net",
		"description": "Master switch for Mode 1 (reject) + Mode 2 (head_drop on fallback).",
		"implemented": false},
	{"key": "truncate_default_max_output_tokens", "group": "truncate", "kind": "int",
		"label": "Default output reservation", "min": 1, "max": 131072,
		"description": "Reserved output budget when the request omits max_tokens.",
		"implemented": false},

	{"key": "quota_enabled", "group": "quota", "kind": "bool",
		"label":            "Quota enforcement",
		"description":      "Master switch. Off = no pre-call check, no post-call record.",
		"restart_required": true,
		"restart_reason":   "engine init happens at boot; toggling OFF->ON live without restart leaves the engine missing",
		"implemented":      false},
	{"key": "quota_flush_interval_seconds", "group": "quota", "kind": "int",
		"label": "Quota flush interval (s)", "min": 1, "max": 600,
		"description": "How often the in-memory counters are flushed to Postgres.",
		"implemented": false},
}

var sensitiveRuntimeFlags = []map[string]any{
	{"key": "cache_redis_url", "group": "cache",
		"label":       "Cache Redis URL",
		"description": "Distinct DB from quota_redis_url. Empty = in-process LRU."},
	{"key": "quota_redis_url", "group": "quota",
		"label":       "Quota Redis URL",
		"description": "Cross-worker quota coordination. Empty = single-process mode."},
	{"key": "database_url", "group": "core",
		"label":       "Database URL",
		"description": "Async SQLAlchemy URL. Same Postgres as tide-auth."},
	{"key": "auth_jwks_url", "group": "core",
		"label":       "Auth JWKS URL",
		"description": "Where the gateway pulls public keys for JWT verification."},
}

// Default values for surfaced flags. Gateway-go doesn't actually implement
// most of these yet (response cache + failover are not ported); we expose
// them with defaults so the dashboard can still display + edit the rows.
var runtimeFlagDefaults = map[string]any{
	models.DefaultMarkupKey:                0,
	"cache_enabled":                        false,
	"cache_default_ttl_seconds":            300,
	"cache_lookup_timeout_ms":              50,
	"failover_enabled":                     true,
	"failover_max_attempts":                3,
	"failover_max_inflight_per_credential": 0,
	"balance_failover_enabled":             true,
	"balance_failover_cooldown_seconds":    600,
	"truncate_enabled":                     true,
	"truncate_default_max_output_tokens":   4096,
	"quota_enabled":                        true,
	"quota_flush_interval_seconds":         5,
}

func safePreview(key, raw string) string {
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") {
		// scheme://host
		idx := strings.Index(raw, "://")
		scheme := raw[:idx]
		rest := raw[idx+3:]
		host := rest
		if at := strings.Index(rest, "@"); at >= 0 {
			host = rest[at+1:]
		}
		if slash := strings.Index(host, "/"); slash >= 0 {
			host = host[:slash]
		}
		if colon := strings.Index(host, ":"); colon >= 0 {
			host = host[:colon]
		}
		return scheme + "://" + host
	}
	if len(raw) <= 4 {
		return "****"
	}
	return "****" + raw[len(raw)-4:]
}

func (h *AdminHandler) RuntimeSettings(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}

	// Load DB overrides.
	overrides := map[string]any{}
	if rows, err := h.DB.Query(r.Context(),
		`SELECT key, value::text FROM gateway_runtime_settings`,
	); err == nil {
		defer rows.Close()
		for rows.Next() {
			var k, v string
			if err := rows.Scan(&k, &v); err == nil {
				var parsed any
				if jerr := json.Unmarshal([]byte(v), &parsed); jerr == nil {
					overrides[k] = parsed
				}
			}
		}
	}

	flags := make([]map[string]any, 0, len(surfacedRuntimeFlags))
	for _, spec := range surfacedRuntimeFlags {
		key := spec["key"].(string)
		value, ok := overrides[key]
		if !ok {
			value = runtimeFlagDefaults[key]
		}
		row := make(map[string]any, len(spec)+2)
		for k, v := range spec {
			row[k] = v
		}
		row["value"] = value
		row["editable"] = true
		flags = append(flags, row)
	}

	sensitiveOut := make([]map[string]any, 0, len(sensitiveRuntimeFlags))
	for _, spec := range sensitiveRuntimeFlags {
		key := spec["key"].(string)
		raw := ""
		switch key {
		case "database_url":
			raw = os.Getenv("TIDE_GATEWAY_DATABASE_URL")
		case "auth_jwks_url":
			raw = os.Getenv("TIDE_GATEWAY_AUTH_JWKS_URL")
		case "cache_redis_url":
			raw = os.Getenv("TIDE_GATEWAY_CACHE_REDIS_URL")
		case "quota_redis_url":
			raw = os.Getenv("TIDE_GATEWAY_QUOTA_REDIS_URL")
		}
		row := make(map[string]any, len(spec)+2)
		for k, v := range spec {
			row[k] = v
		}
		row["configured"] = raw != ""
		row["preview"] = safePreview(key, raw)
		sensitiveOut = append(sensitiveOut, row)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"flags":                 flags,
		"sensitive":             sensitiveOut,
		"live_override_enabled": true,
	})
}

// PutRuntimeSettings accepts two shapes:
//  1. Single update (dashboard): {"key": "<flag>", "value": <any>} returns {ok, key, value}
//  2. Bulk map (legacy/internal): {"flag_a": ..., "flag_b": ...} returns the full RuntimeSettings.
func (h *AdminWritesHandler) PutRuntimeSettings(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	var raw json.RawMessage
	if err := decodeJSON(r, &raw); err != nil {
		badJSON(w, err)
		return
	}

	var single struct {
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}
	_ = json.Unmarshal(raw, &single)
	if single.Key != "" {
		valBytes := single.Value
		if len(valBytes) == 0 {
			valBytes = []byte("null")
		}
		if msg := checkRuntimeSetting(single.Key, valBytes); msg != "" {
			writeJSON(w, http.StatusBadRequest, errPayload("invalid_setting", msg))
			return
		}
		if _, err := h.DB.Exec(r.Context(), `
			INSERT INTO gateway_runtime_settings (key, value, updated_at)
			VALUES ($1, $2::jsonb, NOW())
			ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=NOW()
		`, single.Key, string(valBytes)); err != nil {
			writeJSON(w, http.StatusInternalServerError, errPayload("db", fmt.Sprintf("key=%s: %s", single.Key, err.Error())))
			return
		}
		applyRuntimeSetting(single.Key, valBytes)
		var parsed any
		_ = json.Unmarshal(valBytes, &parsed)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"key":   single.Key,
			"value": parsed,
		})
		return
	}

	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		badJSON(w, err)
		return
	}
	if len(body) == 0 {
		writeJSON(w, http.StatusBadRequest, errPayload("empty_body", "no settings to update"))
		return
	}
	for k, v := range body {
		valBytes, _ := json.Marshal(v)
		if msg := checkRuntimeSetting(k, valBytes); msg != "" {
			writeJSON(w, http.StatusBadRequest, errPayload("invalid_setting", msg))
			return
		}
	}
	tx, err := h.DB.Begin(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer tx.Rollback(r.Context())
	for k, v := range body {
		valBytes, _ := json.Marshal(v)
		if _, err := tx.Exec(r.Context(), `
			INSERT INTO gateway_runtime_settings (key, value, updated_at)
			VALUES ($1, $2::jsonb, NOW())
			ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=NOW()
		`, k, string(valBytes)); err != nil {
			writeJSON(w, http.StatusInternalServerError, errPayload("db", fmt.Sprintf("key=%s: %s", k, err.Error())))
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	for k, v := range body {
		valBytes, _ := json.Marshal(v)
		applyRuntimeSetting(k, valBytes)
	}
	h.RuntimeSettings(w, r)
}

var _ = context.TODO
var _ = strings.TrimSpace

// checkRuntimeSetting refuses a setting the gateway could not apply.
func checkRuntimeSetting(key string, value []byte) string {
	if key != models.DefaultMarkupKey {
		return ""
	}
	v, ok := models.ParseMarkup(value)
	if !ok {
		return models.DefaultMarkupKey + " must be a number of percent"
	}
	return validateMargin("auto", &v)
}

// applyRuntimeSetting makes a saved setting take effect on this instance at
// once; the others read it on their next refresh.
func applyRuntimeSetting(key string, value []byte) {
	if key == models.DefaultMarkupKey {
		if v, ok := models.ParseMarkup(value); ok {
			models.SetDefaultMarkupPercent(v)
		}
	}
}
