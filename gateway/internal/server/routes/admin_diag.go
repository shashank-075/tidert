package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"

	"github.com/tidert/tidert/gateway/internal/account"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/safeurl"
)

type DiagHandler struct {
	*AdminHandler
	Credentials *credentials.Repo
	Models      *models.Repo
	Client      *bifrost.Bifrost
	HTTPClient  *http.Client
}

// TestCredential does a real live probe of ONE specific credential - a
// GET /models (or provider-equivalent) call using its own decrypted
// secret, not just "does a key string exist locally". A previous version
// only checked resolved.APIKey != "" and always answered ok:true for any
// credential with a non-empty key, regardless of whether the upstream
// provider actually accepted it - the dashboard's "Test connection"
// button could never surface an invalid/revoked/wrong-plan key.
func (h *DiagHandler) TestCredential(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	credID := pathParam(r, "cred_id")
	id, err := uuid.Parse(credID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "credential id must be UUID"))
		return
	}
	var providerSlug string
	var encryptedValue []byte
	if err := h.DB.QueryRow(r.Context(),
		`SELECT provider_slug, encrypted_value FROM gateway_credentials WHERE id=$1 AND status='active'`, id,
	).Scan(&providerSlug, &encryptedValue); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "credential not found"))
		return
	}
	var baseURLRaw, compatRaw, authTypeRaw *string
	var metadata json.RawMessage
	if err := h.DB.QueryRow(r.Context(),
		`SELECT base_url, compat, auth_type, COALESCE(metadata, '{}'::jsonb) FROM gateway_providers WHERE slug=$1 AND archived_at IS NULL`,
		providerSlug,
	).Scan(&baseURLRaw, &compatRaw, &authTypeRaw, &metadata); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "credential_id": id.String(), "provider": providerSlug,
			"latency_ms": 0, "error": "provider_not_found: " + providerSlug,
		})
		return
	}

	cipherInst := h.cipherForUpstream()
	if cipherInst == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "credential_id": id.String(), "provider": providerSlug,
			"latency_ms": 0, "error": "credential cipher not initialised",
		})
		return
	}
	plaintext, derr := cipherInst.Decrypt(encryptedValue)
	if derr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "credential_id": id.String(), "provider": providerSlug,
			"latency_ms": 0, "error": "credential could not be decrypted",
		})
		return
	}
	var secret map[string]string
	_ = json.Unmarshal([]byte(plaintext), &secret)
	apiKey := secret["api_key"]
	if apiKey == "" {
		apiKey = secret["value"]
	}
	if apiKey == "" {
		apiKey = secret["access_token"]
	}
	if apiKey == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "credential_id": id.String(), "provider": providerSlug,
			"latency_ms": 0, "error": "credential has no api_key/value/access_token field",
		})
		return
	}

	url, headers, buildErr := buildUpstreamProbeRequest(
		providerSlug, ptrStrOr(baseURLRaw, ""), ptrStrOr(compatRaw, ""), ptrStrOr(authTypeRaw, "api_key"), apiKey, metadata,
	)
	if buildErr != "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "credential_id": id.String(), "provider": providerSlug,
			"latency_ms": 0, "error": buildErr,
		})
		return
	}

	if err := safeurl.ValidateEndpoint(url, false); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "credential_id": id.String(), "provider": providerSlug,
			"latency_ms": 0, "error": "blocked_endpoint: " + scrubSecret(err.Error(), apiKey),
		})
		return
	}
	req, rerr := http.NewRequestWithContext(r.Context(), http.MethodGet, url, nil)
	if rerr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "credential_id": id.String(), "provider": providerSlug,
			"latency_ms": 0, "error": "request_build: " + scrubSecret(rerr.Error(), apiKey),
		})
		return
	}
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Set(k, v)
		}
	}
	client := h.HTTPClient
	if client == nil {
		client = safeurl.NewClient(15*time.Second, false)
	}
	started := time.Now()
	resp, herr := client.Do(req)
	latency := time.Since(started).Milliseconds()
	if herr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "credential_id": id.String(), "provider": providerSlug,
			"latency_ms": latency, "error": "upstream_unreachable: " + scrubSecret(herr.Error(), apiKey),
		})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "credential_id": id.String(), "provider": providerSlug,
			"latency_ms": latency, "error": fmt.Sprintf("upstream rejected the credential (HTTP %d)", resp.StatusCode),
		})
		return
	}
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		preview := scrubSecret(string(bodyBytes), apiKey)
		if len(preview) > 200 {
			preview = preview[:200]
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": false, "credential_id": id.String(), "provider": providerSlug,
			"latency_ms": latency, "error": fmt.Sprintf("upstream HTTP %d: %s", resp.StatusCode, preview),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "credential_id": id.String(), "provider": providerSlug,
		"latency_ms": latency,
	})
}

func (h *DiagHandler) TestRoute(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	rid := pathParam(r, "route_id")
	id, err := uuid.Parse(rid)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "route_id must be UUID"))
		return
	}
	var alias string
	var credID uuid.UUID
	if err := h.DB.QueryRow(r.Context(), `SELECT model_alias, credential_id FROM gateway_routes WHERE id=$1`, id).Scan(&alias, &credID); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "route not found"))
		return
	}
	verdict := h.quickProbeAlias(r.Context(), alias)
	verdict["route_id"] = id.String()
	verdict["credential_id"] = credID.String()
	writeJSON(w, http.StatusOK, verdict)
}

func (h *DiagHandler) ProbeRoute(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	rid := pathParam(r, "route_id")
	id, err := uuid.Parse(rid)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_id", "route_id must be UUID"))
		return
	}
	var alias string
	if err := h.DB.QueryRow(r.Context(), `SELECT model_alias FROM gateway_routes WHERE id=$1`, id).Scan(&alias); err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "route not found"))
		return
	}
	verdict := h.quickProbeAlias(r.Context(), alias)
	verdict["route_id"] = id.String()
	writeJSON(w, http.StatusOK, verdict)
}

func (h *DiagHandler) quickProbeAlias(ctx context.Context, alias string) map[string]any {
	started := time.Now()
	if h.Models == nil || h.Credentials == nil || h.Client == nil {
		return map[string]any{"ok": false, "error": "dependencies not configured"}
	}
	m, err := h.Models.Get(ctx, alias)
	if err != nil {
		return map[string]any{"ok": false, "error": "model not configured: " + err.Error()}
	}
	resolved, err := h.Credentials.ResolveForProvider(ctx, alias, m.ProviderSlug)
	if err != nil {
		return map[string]any{"ok": false, "error": "credential not resolved: " + err.Error()}
	}
	credCtx := credentials.WithResolved(ctx, resolved)
	bfCtx := schemas.NewBifrostContext(credCtx, time.Now().Add(30*time.Second))
	defer bfCtx.Cancel()
	applyOAuthHeaders(bfCtx, credCtx)
	hello := "ping"
	maxTok := 5
	resp, bfErr := h.Client.ChatCompletionRequest(bfCtx, &schemas.BifrostChatRequest{
		Provider: schemas.ModelProvider(m.ProviderSlug),
		Model:    m.RealModelID,
		Input: []schemas.ChatMessage{{
			Role:    "user",
			Content: &schemas.ChatMessageContent{ContentStr: &hello},
		}},
		Params: &schemas.ChatParameters{MaxCompletionTokens: &maxTok},
	})
	latency := time.Since(started).Milliseconds()
	if bfErr != nil {
		return map[string]any{
			"ok": false, "alias": alias, "provider_slug": m.ProviderSlug,
			"real_model_id": m.RealModelID, "latency_ms": latency,
			"error": errMessage(bfErr),
		}
	}
	out := map[string]any{
		"ok": true, "alias": alias, "provider_slug": m.ProviderSlug,
		"real_model_id": m.RealModelID, "latency_ms": latency,
	}
	if resp != nil && resp.Usage != nil {
		out["prompt_tokens"] = resp.Usage.PromptTokens
		out["completion_tokens"] = resp.Usage.CompletionTokens
	}
	return out
}

type quickChatRequest struct {
	Model       string           `json:"model"`
	Message     string           `json:"message"`
	Messages    []map[string]any `json:"messages"`
	MaxTokens   int              `json:"max_tokens"`
	Temperature *float64         `json:"temperature"`
	Tools       []map[string]any `json:"tools"`
	RouteID     string           `json:"route_id"`
}

func (h *DiagHandler) QuickChat(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	var body quickChatRequest
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.Model == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "model"))
		return
	}
	if body.MaxTokens <= 0 || body.MaxTokens > 4000 {
		body.MaxTokens = 64
	}
	started := time.Now()
	if h.Client == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("not_configured", "client unavailable"))
		return
	}

	providerSlug := ""
	realModelID := body.Model
	var modelAlias string = body.Model
	if h.Models != nil {
		if m, err := h.Models.Get(r.Context(), body.Model); err == nil {
			providerSlug = m.ProviderSlug
			realModelID = m.RealModelID
		}
	}
	if providerSlug == "" {
		if idx := indexOf(body.Model, "/"); idx > 0 {
			providerSlug = body.Model[:idx]
			realModelID = body.Model[idx+1:]
		}
	}
	if providerSlug == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"detail": map[string]any{
				"code":     "model_not_provided_by_tide",
				"category": "configuration",
				"provider": "unknown",
				"model":    body.Model,
			},
		})
		return
	}

	ctx := r.Context()
	if h.Credentials != nil {
		if cred, err := h.Credentials.ResolveForProvider(r.Context(), body.Model, providerSlug); err == nil {
			ctx = credentials.WithResolved(ctx, cred)
		}
	}
	bfCtx := schemas.NewBifrostContext(ctx, time.Now().Add(30*time.Second))
	defer bfCtx.Cancel()
	applyOAuthHeaders(bfCtx, ctx)

	prompt := body.Message
	if prompt == "" && len(body.Messages) > 0 {
		if s, ok := body.Messages[len(body.Messages)-1]["content"].(string); ok {
			prompt = s
		}
	}
	if prompt == "" {
		prompt = "ping"
	}
	maxTok := body.MaxTokens
	resp, bfErr := h.Client.ChatCompletionRequest(bfCtx, &schemas.BifrostChatRequest{
		Provider: schemas.ModelProvider(providerSlug),
		Model:    realModelID,
		Input: []schemas.ChatMessage{{
			Role:    "user",
			Content: &schemas.ChatMessageContent{ContentStr: &prompt},
		}},
		Params: &schemas.ChatParameters{MaxCompletionTokens: &maxTok, Temperature: body.Temperature},
	})
	latency := time.Since(started).Milliseconds()
	if bfErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":              false,
			"model_alias":     modelAlias,
			"error":           errMessageBf(bfErr),
			"error_class":     "upstream_error",
			"error_hint":      errMessageBf(bfErr),
			"upstream_status": 0,
			"latency_ms":      latency,
		})
		return
	}
	text := ""
	if resp != nil && len(resp.Choices) > 0 && resp.Choices[0].Message != nil && resp.Choices[0].Message.Content != nil {
		if resp.Choices[0].Message.Content.ContentStr != nil {
			text = *resp.Choices[0].Message.Content.ContentStr
		}
	}
	var inTok, outTok, totalTok int
	if resp != nil && resp.Usage != nil {
		inTok = resp.Usage.PromptTokens
		outTok = resp.Usage.CompletionTokens
		totalTok = inTok + outTok
	}
	_ = totalTok
	cost := 0.0
	if h.Models != nil {
		if m, err := h.Models.Get(r.Context(), modelAlias); err == nil {
			cost = m.ComputeCost(inTok, outTok, 0, 0, 0)
		}
	}
	raw := map[string]any{}
	if resp != nil {
		raw = bifrostToLiteLLM(resp)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"model_alias":      modelAlias,
		"provider":         providerSlug,
		"real_model":       realModelID,
		"input_tokens":     inTok,
		"output_tokens":    outTok,
		"cost_usd":         round6(cost),
		"latency_ms":       latency,
		"response_preview": text,
		"served_by":        providerSlug,
		"attempts":         1,
		"route_id":         nullableStr(body.RouteID),
		"failover_trail":   []string{},
		"raw_response":     raw,
	})
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func errMessageBf(bfErr *schemas.BifrostError) string {
	if bfErr == nil {
		return "unknown error"
	}
	if bfErr.Error != nil && bfErr.Error.Message != "" {
		return bfErr.Error.Message
	}
	return "upstream call failed"
}

func (h *DiagHandler) RefreshCache(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	t0 := time.Now()

	// Reload Bifrost provider catalogue (custom providers registered via DB).
	_ = account.Reload(r.Context())

	// Invalidate per-credential decrypted cache so the next dispatch reads
	// the latest DB state (label / status / live_pool / secret).
	if h.Credentials != nil {
		h.Credentials.InvalidateAll()
	}
	if h.Models != nil {
		h.Models.InvalidateAll()
	}

	plansReloaded := 0
	if h.Plans != nil {
		_ = h.Plans.ReloadPlans(r.Context())
	}
	if h.DB != nil {
		_ = h.DB.QueryRow(r.Context(), `SELECT COUNT(*) FROM gateway_plans`).Scan(&plansReloaded)
	}

	cache := map[string]int{
		"providers":   0,
		"credentials": 0,
		"models":      0,
		"routes":      0,
	}
	if h.DB != nil {
		countQueries := []struct {
			key string
			sql string
		}{
			{"providers", `SELECT COUNT(*) FROM gateway_providers WHERE archived_at IS NULL`},
			{"credentials", `SELECT COUNT(*) FROM gateway_credentials`},
			{"models", `SELECT COUNT(*) FROM gateway_models WHERE archived_at IS NULL`},
			{"routes", `SELECT COUNT(*) FROM gateway_routes`},
		}
		for _, q := range countQueries {
			var n int
			if err := h.DB.QueryRow(r.Context(), q.sql).Scan(&n); err == nil {
				cache[q.key] = n
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"latency_ms":     time.Since(t0).Milliseconds(),
		"plans_reloaded": plansReloaded,
		"cache":          cache,
	})
}

func (h *DiagHandler) QuickTranscribe(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"note":   "POST /v1/audio/transcriptions multipart instead",
		"models": "use /admin/models filter by kind=audio",
	})
}

func (h *DiagHandler) PreviewProviderModel(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	slug := pathParam(r, "slug")
	var body struct {
		RealModelID string `json:"real_model_id"`
		IsCustom    bool   `json:"is_custom"`
		Message     string `json:"message"`
	}
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	body.RealModelID = strings.TrimSpace(body.RealModelID)
	if body.RealModelID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "missing_field: real_model_id"})
		return
	}
	if body.Message == "" {
		body.Message = "Reply exactly OK"
	}

	// Provider lookup
	var providerCompat string
	var baseURLRaw *string
	if err := h.DB.QueryRow(r.Context(),
		`SELECT compat, base_url FROM gateway_providers WHERE slug=$1 AND archived_at IS NULL`, slug,
	).Scan(&providerCompat, &baseURLRaw); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "provider_not_found: " + slug})
		return
	}

	respondErr := func(class, msg string) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            false,
			"error_class":   class,
			"error":         msg,
			"latency_ms":    0,
			"real_model_id": body.RealModelID,
		})
	}

	if body.IsCustom {
		respondErr("preview_not_supported_for_custom",
			"is_custom models route via CustomRouter which has its own registry. Preview is only supported for standard dispatch.")
		return
	}

	// Resolve default credential for the provider
	ctx := r.Context()
	var credLabel string
	if h.Credentials != nil {
		// Build a synthetic alias to satisfy ResolveForProvider's expectation.
		probe := slug + "/" + body.RealModelID
		cred, err := h.Credentials.ResolveForProvider(ctx, probe, slug)
		if err != nil {
			respondErr("no_active_credential",
				fmt.Sprintf("No active credential for provider '%s'. Add one in Credentials first.", slug))
			return
		}
		credLabel = cred.Label
		ctx = credentials.WithResolved(ctx, cred)
	}

	if h.Client == nil {
		respondErr("not_configured", "bifrost client unavailable")
		return
	}

	started := time.Now()
	bfCtx := schemas.NewBifrostContext(ctx, time.Now().Add(30*time.Second))
	defer bfCtx.Cancel()
	applyOAuthHeaders(bfCtx, ctx)
	// Ask Bifrost to hand back the exact bytes it sent/received so a failed
	// preview can show what actually happened upstream, not just a
	// classified/paraphrased message - this is what a poorly-behaved
	// provider's error text (e.g. a wrong status/message pairing) needs to
	// be diagnosable without SSH-ing into the box to add temporary logging.
	bfCtx.SetValue(schemas.BifrostContextKeyAllowPerRequestRawOverride, true)
	bfCtx.SetValue(schemas.BifrostContextKeySendBackRawResponse, true)

	maxTok := 30
	temp := float64(0)
	resp, bfErr := h.Client.ChatCompletionRequest(bfCtx, &schemas.BifrostChatRequest{
		Provider: schemas.ModelProvider(slug),
		Model:    body.RealModelID,
		Input: []schemas.ChatMessage{{
			Role:    "user",
			Content: &schemas.ChatMessageContent{ContentStr: &body.Message},
		}},
		Params: &schemas.ChatParameters{MaxCompletionTokens: &maxTok, Temperature: &temp},
	})
	latency := time.Since(started).Milliseconds()

	if bfErr != nil {
		upstreamStatus := 0
		if bfErr.StatusCode != nil {
			upstreamStatus = *bfErr.StatusCode
		}
		errClass := "upstream_error"
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":               false,
			"provider":         slug,
			"real_model_id":    body.RealModelID,
			"credential_label": credLabel,
			"latency_ms":       latency,
			"error":            errMessageBf(bfErr),
			"error_class":      errClass,
			"error_hint":       errMessageBf(bfErr),
			"upstream_status":  upstreamStatus,
			"raw_response":     bfErr.ExtraFields.RawResponse,
		})
		return
	}

	preview := ""
	if resp != nil && len(resp.Choices) > 0 && resp.Choices[0].Message != nil &&
		resp.Choices[0].Message.Content != nil &&
		resp.Choices[0].Message.Content.ContentStr != nil {
		preview = *resp.Choices[0].Message.Content.ContentStr
	}

	// compat is unused for now in the success branch but kept for future error
	// classification based on dialect.
	_ = providerCompat
	_ = baseURLRaw

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"provider":         slug,
		"real_model_id":    body.RealModelID,
		"credential_label": credLabel,
		"latency_ms":       latency,
		"response_preview": preview,
	})
}

func (h *DiagHandler) System(w http.ResponseWriter, r *http.Request) {
	h.DiagSystem(w, r)
}

var _ = bytes.NewBuffer
var _ = json.Marshal
var _ = fmt.Sprintf
