package routes

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/tidert/tidert/gateway/internal/account"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/routing"
	"github.com/tidert/tidert/gateway/internal/truncation"
)

type openAIEmbeddingsRequest struct {
	Model          string          `json:"model"`
	Input          json.RawMessage `json:"input"`
	EncodingFormat *string         `json:"encoding_format,omitempty"`
	Dimensions     *int            `json:"dimensions,omitempty"`
	Models         []string        `json:"models,omitempty"`
}

type openAIEmbeddingsUsage struct {
	PromptTokens int `json:"prompt_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

type openAIEmbeddingsResponse struct {
	Object string                  `json:"object"`
	Data   []schemas.EmbeddingData `json:"data"`
	Model  string                  `json:"model"`
	Usage  openAIEmbeddingsUsage   `json:"usage"`
}

func (h *ChatHandler) Embeddings(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<20))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds maximum allowed size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "failed to read body")
		return
	}

	var req openAIEmbeddingsRequest
	if err := chatJSON.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "could not parse request: "+err.Error())
		return
	}
	req.Model = strings.TrimSpace(req.Model)
	if req.Model == "" {
		writeError(w, http.StatusBadRequest, "missing_field", "model is required")
		return
	}

	items, joinedText, err := parseEmbeddingInputItems(req.Input)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	requestedModel := req.Model
	provider, model, resolvedModel, ctxOut := h.resolveModel(r, req.Model)
	if unroutable(provider, ctxOut) {
		for _, alt := range req.Models {
			alt = strings.TrimSpace(alt)
			if alt == "" {
				continue
			}
			altProvider, altModel, altResolved, altCtx := h.resolveModel(r, alt)
			if unroutable(altProvider, altCtx) {
				continue
			}
			provider = altProvider
			model = altModel
			resolvedModel = altResolved
			ctxOut = altCtx
			req.Model = alt
			requestedModel = alt
			break
		}
	}
	if h.refuseOnLookupOutage(w, r, ctxOut, provider, req.Model, resolvedModel, func(status int, code, message string) {
		writeError(w, status, code, message)
	}) {
		return
	}
	if provider == "" {
		writeError(w, http.StatusBadRequest, "invalid_model",
			fmt.Sprintf("model %q is unknown (no DB alias, no provider prefix)", req.Model))
		return
	}
	releaseModel, admitted := h.admitModel(w, r, ctxOut, requestedModel, resolvedModel)
	if !admitted {
		return
	}
	defer releaseModel()
	if blocked, ok := ctxOut.Value(routeBlockedByPlanKey).(planBlockInfo); ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": planRestrictionError(blocked.Alias),
			"detail": map[string]any{
				"code":     "plan_restriction_no_credential",
				"category": "authorization",
				"plan_id":  blocked.PlanID,
				"provider": blocked.Provider,
				"model":    blocked.Alias,
				"message": fmt.Sprintf(
					"Your plan '%s' does not whitelist any credential category for provider '%s'.",
					blocked.PlanID, blocked.Provider,
				),
			},
		})
		return
	}
	if resolvedModel == nil && (quota.WalletHoldFrom(r.Context()) != nil || !account.IsKnown(string(provider))) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": modelNotFoundError(req.Model),
			"detail": map[string]any{
				"code":     "model_not_provided_by_tide",
				"category": "configuration",
				"provider": string(provider),
				"model":    req.Model,
				"message":  fmt.Sprintf("The model '%s' (provider: %s) is not provided by this gateway.", req.Model, string(provider)),
			},
		})
		return
	}

	if quota.WalletHoldFrom(r.Context()) != nil {
		none := 0
		if _, outcome := reserveWallet(r.Context(), resolvedModel, body, &none, 1); outcome != quota.Reserved {
			quota.WriteWalletRefusal(w, r.Context(), outcome)
			return
		}
		ctxOut = billedToTheEnd(ctxOut, false)
	}

	var params *schemas.EmbeddingParameters
	if req.EncodingFormat != nil || req.Dimensions != nil {
		params = &schemas.EmbeddingParameters{
			EncodingFormat: req.EncodingFormat,
			Dimensions:     req.Dimensions,
		}
	}

	bfReq := &schemas.BifrostEmbeddingRequest{
		Provider: provider,
		Model:    model,
		Input:    items,
		Params:   params,
	}

	bfCtx := schemas.NewBifrostContext(ctxOut, time.Now().Add(5*time.Minute))
	defer bfCtx.Cancel()
	applyOAuthHeaders(bfCtx, ctxOut)
	if needsRawResponse(string(provider)) {
		bfCtx.SetValue(schemas.BifrostContextKeyAllowPerRequestRawOverride, true)
		bfCtx.SetValue(schemas.BifrostContextKeySendBackRawResponse, true)
	}

	attr := chatAttribution(r)
	started := time.Now()
	resp, bfErr, servedBy, attempts, trail := h.dispatchEmbeddingWithFailover(r, bfCtx, bfReq, resolvedModel)
	if bfErr != nil {
		chatSentinel := &schemas.BifrostChatRequest{Provider: provider, Model: model}
		h.recordError(r, chatSentinel, started, bfErr, resolvedModel, attr)
		writeBifrostError(w, bfErr)
		return
	}
	if h.Health != nil && servedBy != "" {
		h.Health.MarkSuccess(servedBy)
	}

	promptTokens := 0
	totalTokens := 0
	usageSource := ""
	if resp != nil && resp.Usage != nil {
		promptTokens = resp.Usage.PromptTokens
		totalTokens = resp.Usage.TotalTokens
	}
	if promptTokens == 0 && joinedText != "" {
		if n, ok := truncation.ExactTokens(model, joinedText); ok {
			promptTokens = n
			usageSource = db.UsageCounted
		} else {
			promptTokens = truncation.TextTokens(model, joinedText)
			usageSource = db.UsageEstimated
		}
	}
	if totalTokens < promptTokens {
		totalTokens = promptTokens
	}

	h.recordEmbeddingUsage(r, bfReq, started, resp, resolvedModel, attr, servedBy, attempts, trail, promptTokens, usageSource)

	if resp != nil && resp.ExtraFields.Provider != "" {
		w.Header().Set("X-Runtime-Provider", string(resp.ExtraFields.Provider))
	}
	if attempts > 0 {
		w.Header().Set("X-Runtime-Attempts", fmt.Sprintf("%d", attempts))
	}

	data := []schemas.EmbeddingData{}
	if resp != nil && len(resp.Data) > 0 {
		data = make([]schemas.EmbeddingData, len(resp.Data))
		for i := range resp.Data {
			d := resp.Data[i]
			if d.Object == "" {
				d.Object = "embedding"
			}
			data[i] = d
		}
	}
	modelOut := requestedModel
	if modelOut == "" && resp != nil {
		modelOut = resp.Model
	}

	writeSonicJSON(w, http.StatusOK, &openAIEmbeddingsResponse{
		Object: "list",
		Data:   data,
		Model:  modelOut,
		Usage: openAIEmbeddingsUsage{
			PromptTokens: promptTokens,
			TotalTokens:  totalTokens,
		},
	})
}

func parseEmbeddingInputItems(raw json.RawMessage) ([]schemas.EmbeddingInputItem, string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, "", errors.New("input is required")
	}
	if trimmed[0] == '"' {
		var s string
		if err := chatJSON.Unmarshal(trimmed, &s); err != nil {
			return nil, "", fmt.Errorf("invalid input string: %w", err)
		}
		return []schemas.EmbeddingInputItem{{
			Content: schemas.EmbeddingContent{{
				Type: schemas.EmbeddingContentPartTypeText,
				Text: &s,
			}},
		}}, s, nil
	}
	if trimmed[0] == '[' {
		var strSlice []string
		if err := chatJSON.Unmarshal(trimmed, &strSlice); err == nil {
			if len(strSlice) == 0 {
				return nil, "", errors.New("input array must be non-empty")
			}
			items := make([]schemas.EmbeddingInputItem, 0, len(strSlice))
			var sb strings.Builder
			for i := range strSlice {
				s := strSlice[i]
				if i > 0 {
					sb.WriteByte('\n')
				}
				sb.WriteString(s)
				items = append(items, schemas.EmbeddingInputItem{
					Content: schemas.EmbeddingContent{{
						Type: schemas.EmbeddingContentPartTypeText,
						Text: &s,
					}},
				})
			}
			return items, sb.String(), nil
		}
		var tokSlice []int
		if err := chatJSON.Unmarshal(trimmed, &tokSlice); err == nil {
			if len(tokSlice) == 0 {
				return nil, "", errors.New("input token array must be non-empty")
			}
			return []schemas.EmbeddingInputItem{{
				Content: schemas.EmbeddingContent{{
					Type:   schemas.EmbeddingContentPartTypeText,
					Tokens: tokSlice,
				}},
			}}, "", nil
		}
		var tokBatch [][]int
		if err := chatJSON.Unmarshal(trimmed, &tokBatch); err == nil && len(tokBatch) > 0 {
			items := make([]schemas.EmbeddingInputItem, 0, len(tokBatch))
			for _, toks := range tokBatch {
				items = append(items, schemas.EmbeddingInputItem{
					Content: schemas.EmbeddingContent{{
						Type:   schemas.EmbeddingContentPartTypeText,
						Tokens: toks,
					}},
				})
			}
			return items, "", nil
		}
	}
	return nil, "", errors.New("input must be a string, array of strings, or array of token integers")
}

func (h *ChatHandler) dispatchEmbeddingWithFailover(
	r *http.Request,
	ctx *schemas.BifrostContext,
	req *schemas.BifrostEmbeddingRequest,
	resolved *models.Model,
) (*schemas.BifrostEmbeddingResponse, *schemas.BifrostError, string, int, []string) {
	base := *req
	primaryCredID := ""
	primaryCategory := ""
	if cred, ok := credentials.FromContext(ctx); ok {
		primaryCredID = cred.CredentialID
		primaryCategory = cred.Category
	}

	if h.Health != nil && primaryCredID != "" {
		h.Health.IncInflight(primaryCredID)
		defer h.Health.DecInflight(primaryCredID)
	}
	primaryStart := time.Now()
	resp, bfErr := h.Client.EmbeddingRequest(ctx, req)
	primaryElapsedMs := float64(time.Since(primaryStart).Microseconds()) / 1000.0
	if bfErr == nil {
		if h.Health != nil && primaryCredID != "" {
			h.Health.RecordLatency(primaryCredID, primaryElapsedMs)
		}
		return resp, nil, primaryCredID, 1, nil
	}

	upstreamStatus := 0
	if bfErr.StatusCode != nil {
		upstreamStatus = *bfErr.StatusCode
	}
	primaryPolicy := h.policyForCategory(primaryCategory)
	var routes []credentials.Resolved
	if h.Credentials != nil && resolved != nil {
		routes, _ = h.Credentials.ResolveAllRoutesForAlias(r.Context(), resolved.Alias)
	}
	hasFailover := len(routes) > 1
	if h.Health != nil && primaryCredID != "" {
		h.markUpstreamFailure(primaryCredID, classifyBfErr(bfErr), errMessageBfChat(bfErr), upstreamStatus, primaryPolicy, hasFailover)
	}
	if !isRetriable(bfErr) || h.Credentials == nil || resolved == nil || len(routes) <= 1 {
		return nil, bfErr, primaryCredID, 1, nil
	}
	if h.Categories != nil && h.Plans != nil {
		if uid := userIDFromCtx(r); uid != "" {
			if _, planID, perr := h.Plans.ResolveForUser(r.Context(), uid); perr == nil && planID != "" {
				routes = routing.FilterByCategory(routes, h.Categories, planID)
			}
		}
	}
	if len(routes) <= 1 {
		return nil, bfErr, primaryCredID, 1, nil
	}

	trail := []string{primaryCredID}
	attempts := 1
	maxAttempts := primaryPolicy.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 4
	}
	for _, altPtr := range routing.WalkOrder(routes, h.Health) {
		alt := *altPtr
		if alt.CredentialID == primaryCredID {
			continue
		}
		if attempts >= maxAttempts {
			break
		}
		altCtx := credentials.WithResolved(r.Context(), alt)
		altBf := schemas.NewBifrostContext(altCtx, time.Now().Add(5*time.Minute))
		applyOAuthHeaders(altBf, altCtx)
		if needsRawResponse(alt.ProviderSlug) {
			altBf.SetValue(schemas.BifrostContextKeyAllowPerRequestRawOverride, true)
			altBf.SetValue(schemas.BifrostContextKeySendBackRawResponse, true)
		}
		realModel := req.Model
		if alt.RealModelID != "" {
			realModel = alt.RealModelID
		}
		altReq := base
		altReq.Provider = schemas.ModelProvider(alt.ProviderSlug)
		altReq.Model = realModel

		var resp2 *schemas.BifrostEmbeddingResponse
		var bfErr2 *schemas.BifrostError
		altStart := time.Now()
		func() {
			if h.Health != nil {
				h.Health.IncInflight(alt.CredentialID)
				defer h.Health.DecInflight(alt.CredentialID)
			}
			resp2, bfErr2 = h.Client.EmbeddingRequest(altBf, &altReq)
		}()
		altElapsedMs := float64(time.Since(altStart).Microseconds()) / 1000.0
		altBf.Cancel()
		attempts++
		if bfErr2 == nil {
			if h.Health != nil {
				h.Health.RecordLatency(alt.CredentialID, altElapsedMs)
			}
			return resp2, nil, alt.CredentialID, attempts, trail
		}
		status2 := 0
		if bfErr2.StatusCode != nil {
			status2 = *bfErr2.StatusCode
		}
		if h.Health != nil {
			h.markUpstreamFailure(alt.CredentialID, classifyBfErr(bfErr2), errMessageBfChat(bfErr2), status2, h.policyForCategory(alt.Category), true)
		}
		trail = append(trail, alt.CredentialID)
		bfErr = bfErr2
		if !isRetriable(bfErr2) {
			break
		}
	}
	return nil, bfErr, primaryCredID, attempts, trail
}

func (h *ChatHandler) recordEmbeddingUsage(
	r *http.Request,
	req *schemas.BifrostEmbeddingRequest,
	started time.Time,
	resp *schemas.BifrostEmbeddingResponse,
	m *models.Model,
	attr chatAttr,
	_ string,
	attempts int,
	trail []string,
	promptTokens int,
	usageSource string,
) {
	if h.Recorder == nil || resp == nil {
		return
	}
	uid := userIDFromCtx(r)
	if uid == "" {
		return
	}
	servedBy := string(req.Provider)
	if resp.ExtraFields.Provider != "" {
		servedBy = string(resp.ExtraFields.Provider)
	}
	if attempts <= 0 {
		attempts = 1
	}
	ev := db.UsageEvent{
		UserID:               uid,
		Provider:             string(req.Provider),
		Model:                req.Model,
		Kind:                 "embedding",
		LatencyMS:            time.Since(started).Milliseconds(),
		LatencyNS:            time.Since(started).Nanoseconds(),
		ServedBy:             servedBy,
		Attempts:             attempts,
		FailoverTrail:        trail,
		PromptTokens:         promptTokens,
		EffectiveTokensTotal: promptTokens,
		UsageSource:          usageSource,
	}
	attachAttribution(&ev, attr)
	attachAPIKeyID(&ev, r)
	attachCost(&ev, m, reportedCost(resp.Usage, resp.ExtraFields))
	h.Recorder.Record(ev)
	h.incrementQuota(r, ev, m)
	if h.GlobalCost != nil && ev.UpstreamCostUSD > 0 {
		h.GlobalCost.Record(ev.UpstreamCostUSD)
	}
	emitChatMetrics(ev, "ok")
}
