package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/account"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/metrics"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/routing"
)

type openAIResponsesEnvelope struct {
	Model  string          `json:"model"`
	Input  json.RawMessage `json:"input,omitempty"`
	Stream bool            `json:"stream,omitempty"`
	Models []string        `json:"models,omitempty"`
}

func (h *ChatHandler) Responses(w http.ResponseWriter, r *http.Request) {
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

	var env openAIResponsesEnvelope
	if err := chatJSON.Unmarshal(body, &env); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "could not parse request: "+err.Error())
		return
	}
	env.Model = strings.TrimSpace(env.Model)
	if env.Model == "" {
		writeError(w, http.StatusBadRequest, "missing_field", "model is required")
		return
	}

	var params schemas.ResponsesParameters
	if err := chatJSON.Unmarshal(body, &params); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "could not parse parameters: "+err.Error())
		return
	}

	inputMsgs, err := parseResponsesInput(env.Input)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	hasInstructions := params.Instructions != nil && strings.TrimSpace(*params.Instructions) != ""
	hasPrevID := params.PreviousResponseID != nil && strings.TrimSpace(*params.PreviousResponseID) != ""
	if len(inputMsgs) == 0 && !hasInstructions && !hasPrevID {
		writeError(w, http.StatusBadRequest, "missing_field", "input or instructions is required")
		return
	}

	requestedModel := env.Model
	provider, model, resolvedModel, ctxOut := h.resolveModel(r, env.Model)
	if unroutable(provider, ctxOut) {
		for _, alt := range env.Models {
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
			env.Model = alt
			requestedModel = alt
			break
		}
	}
	if h.refuseOnLookupOutage(w, r, ctxOut, provider, env.Model, resolvedModel, func(status int, code, message string) {
		writeError(w, status, code, message)
	}) {
		return
	}
	if provider == "" {
		writeError(w, http.StatusBadRequest, "invalid_model",
			fmt.Sprintf("model %q is unknown (no DB alias, no provider prefix)", env.Model))
		return
	}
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
			"error": modelNotFoundError(env.Model),
			"detail": map[string]any{
				"code":     "model_not_provided_by_tide",
				"category": "configuration",
				"provider": string(provider),
				"model":    env.Model,
				"message":  fmt.Sprintf("The model '%s' (provider: %s) is not provided by this gateway.", env.Model, string(provider)),
			},
		})
		return
	}

	if resolvedModel != nil && resolvedModel.MaxOutputTokens > 0 &&
		params.MaxOutputTokens != nil && *params.MaxOutputTokens > resolvedModel.MaxOutputTokens {
		capped := resolvedModel.MaxOutputTokens
		params.MaxOutputTokens = &capped
	}
	if quota.WalletHoldFrom(r.Context()) != nil {
		if params.MaxOutputTokens != nil && *params.MaxOutputTokens <= 0 {
			params.MaxOutputTokens = nil
		}
		limit, outcome := reserveWallet(r.Context(), resolvedModel, body, params.MaxOutputTokens, 1)
		if outcome != quota.Reserved {
			quota.WriteWalletRefusal(w, r.Context(), outcome)
			return
		}
		params.MaxOutputTokens = limit
		params.Background = nil
		ctxOut = billedToTheEnd(ctxOut, env.Stream)
	}
	if isReasoningModel(model) {
		params.Temperature = nil
		params.TopP = nil
	}

	bfReq := &schemas.BifrostResponsesRequest{
		Provider: provider,
		Model:    model,
		Input:    inputMsgs,
		Params:   &params,
	}

	bfCtx := schemas.NewBifrostContext(ctxOut, time.Now().Add(10*time.Minute))
	defer bfCtx.Cancel()
	applyOAuthHeaders(bfCtx, ctxOut)
	applyResponsesProviderMode(bfCtx, ctxOut, provider)
	if needsRawResponse(string(provider)) {
		bfCtx.SetValue(schemas.BifrostContextKeyAllowPerRequestRawOverride, true)
		bfCtx.SetValue(schemas.BifrostContextKeySendBackRawResponse, true)
	}

	attr := chatAttribution(r)
	if h.Content != nil && h.Content.ContentEnabled() {
		attr.body = body
	}

	started := time.Now()
	if env.Stream {
		body = nil
		h.handleResponsesStream(w, r, bfCtx, bfReq, started, resolvedModel, requestedModel, attr)
		return
	}
	h.handleResponsesUnary(w, r, bfCtx, bfReq, started, resolvedModel, requestedModel, attr)
}

func parseResponsesInput(raw json.RawMessage) ([]schemas.ResponsesMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := chatJSON.Unmarshal(trimmed, &s); err != nil {
			return nil, fmt.Errorf("invalid input string: %w", err)
		}
		role := schemas.ResponsesMessageRoleType("user")
		msgType := schemas.ResponsesMessageTypeMessage
		return []schemas.ResponsesMessage{{
			Type:    &msgType,
			Role:    &role,
			Content: &schemas.ResponsesMessageContent{ContentStr: &s},
		}}, nil
	}
	if trimmed[0] == '[' {
		var msgs []schemas.ResponsesMessage
		if err := chatJSON.Unmarshal(trimmed, &msgs); err != nil {
			return nil, fmt.Errorf("invalid input items: %w", err)
		}
		return msgs, nil
	}
	if trimmed[0] == '{' {
		var msg schemas.ResponsesMessage
		if err := chatJSON.Unmarshal(trimmed, &msg); err != nil {
			return nil, fmt.Errorf("invalid input item: %w", err)
		}
		return []schemas.ResponsesMessage{msg}, nil
	}
	return nil, errors.New("input must be a string, item object, or array of items")
}

func applyResponsesProviderMode(bfCtx *schemas.BifrostContext, parent context.Context, provider schemas.ModelProvider) {
	if cred, ok := credentials.FromContext(parent); ok {
		if strings.EqualFold(cred.Compat, "openai_compat") {
			bfCtx.SetValue(schemas.BifrostContextKeyChangeRequestType, schemas.ChatCompletionRequest)
			return
		}
	}
	switch provider {
	case schemas.OpenAI, schemas.Anthropic, schemas.Gemini, schemas.Vertex, schemas.Bedrock, schemas.Azure:
		return
	default:
		bfCtx.SetValue(schemas.BifrostContextKeyChangeRequestType, schemas.ChatCompletionRequest)
	}
}

func responsesToChatForAccounting(req *schemas.BifrostResponsesRequest) *schemas.BifrostChatRequest {
	if req == nil {
		return &schemas.BifrostChatRequest{}
	}
	if cr := req.ToChatRequest(); cr != nil {
		return cr
	}
	return &schemas.BifrostChatRequest{
		Provider: req.Provider,
		Model:    req.Model,
	}
}

func (h *ChatHandler) handleResponsesUnary(
	w http.ResponseWriter,
	r *http.Request,
	ctx *schemas.BifrostContext,
	req *schemas.BifrostResponsesRequest,
	started time.Time,
	resolved *models.Model,
	requestedModel string,
	attr chatAttr,
) {
	resp, bfErr, servedBy, attempts, trail := h.dispatchResponsesWithFailover(r, ctx, req, resolved)
	chatReq := responsesToChatForAccounting(req)
	if bfErr != nil {
		h.recordError(r, chatReq, started, bfErr, resolved, attr)
		writeBifrostError(w, bfErr)
		return
	}
	if h.Health != nil && servedBy != "" {
		h.Health.MarkSuccess(servedBy)
	}
	chatResp := resp.ToBifrostChatResponse()
	h.recordResponseWithTrail(r, chatReq, started, chatResp, resolved, attr, servedBy, attempts, trail)

	if resp != nil && resp.ExtraFields.Provider != "" {
		w.Header().Set("X-Runtime-Provider", string(resp.ExtraFields.Provider))
	}
	if attempts > 0 {
		w.Header().Set("X-Runtime-Attempts", fmt.Sprintf("%d", attempts))
	}

	out := resp.WithDefaults()
	if requestedModel != "" {
		out.Model = requestedModel
	}
	writeSonicJSON(w, http.StatusOK, out)
}

func (h *ChatHandler) dispatchResponsesWithFailover(
	r *http.Request,
	ctx *schemas.BifrostContext,
	req *schemas.BifrostResponsesRequest,
	resolved *models.Model,
) (*schemas.BifrostResponsesResponse, *schemas.BifrostError, string, int, []string) {
	primaryCredID := ""
	primaryCategory := ""
	if cred, ok := credentials.FromContext(r.Context()); ok {
		primaryCredID = cred.CredentialID
		primaryCategory = cred.Category
	}

	if h.Health != nil && primaryCredID != "" {
		h.Health.IncInflight(primaryCredID)
		defer h.Health.DecInflight(primaryCredID)
	}
	primaryStart := time.Now()
	resp, bfErr := h.Client.ResponsesRequest(ctx, req)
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
		altBf := schemas.NewBifrostContext(altCtx, time.Now().Add(10*time.Minute))
		applyOAuthHeaders(altBf, altCtx)
		altProvider := schemas.ModelProvider(alt.ProviderSlug)
		applyResponsesProviderMode(altBf, altCtx, altProvider)
		if needsRawResponse(alt.ProviderSlug) {
			altBf.SetValue(schemas.BifrostContextKeyAllowPerRequestRawOverride, true)
			altBf.SetValue(schemas.BifrostContextKeySendBackRawResponse, true)
		}
		realModel := req.Model
		if alt.RealModelID != "" {
			realModel = alt.RealModelID
		}
		altReq := *req
		altReq.Provider = altProvider
		altReq.Model = realModel

		var resp2 *schemas.BifrostResponsesResponse
		var bfErr2 *schemas.BifrostError
		altStart := time.Now()
		func() {
			if h.Health != nil {
				h.Health.IncInflight(alt.CredentialID)
				defer h.Health.DecInflight(alt.CredentialID)
			}
			resp2, bfErr2 = h.Client.ResponsesRequest(altBf, &altReq)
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

func (h *ChatHandler) openResponsesStreamWithFailover(
	r *http.Request,
	ctx *schemas.BifrostContext,
	req *schemas.BifrostResponsesRequest,
	resolved *models.Model,
) (chan *schemas.BifrostStreamChunk, *schemas.BifrostError, string) {
	primaryCredID, primaryCategory := "", ""
	if cred, ok := credentials.FromContext(r.Context()); ok {
		primaryCredID, primaryCategory = cred.CredentialID, cred.Category
	}
	stream, bfErr := h.Client.ResponsesStreamRequest(ctx, req)
	if bfErr == nil || !isRetriable(bfErr) || h.Credentials == nil || resolved == nil {
		return stream, bfErr, primaryCredID
	}
	routes, _ := h.Credentials.ResolveAllRoutesForAlias(r.Context(), resolved.Alias)
	status := 0
	if bfErr.StatusCode != nil {
		status = *bfErr.StatusCode
	}
	if h.Health != nil && primaryCredID != "" {
		h.markUpstreamFailure(primaryCredID, classifyBfErr(bfErr), errMessageBfChat(bfErr), status, h.policyForCategory(primaryCategory), len(routes) > 1)
	}
	if len(routes) <= 1 {
		return stream, bfErr, primaryCredID
	}
	if h.Categories != nil && h.Plans != nil {
		if uid := userIDFromCtx(r); uid != "" {
			if _, planID, perr := h.Plans.ResolveForUser(r.Context(), uid); perr == nil && planID != "" {
				routes = routing.FilterByCategory(routes, h.Categories, planID)
			}
		}
	}
	for _, altPtr := range routing.WalkOrder(routes, h.Health) {
		alt := *altPtr
		if alt.CredentialID == primaryCredID {
			continue
		}
		altCtx := credentials.WithResolved(r.Context(), alt)
		altBf := schemas.NewBifrostContext(altCtx, time.Now().Add(10*time.Minute))
		applyOAuthHeaders(altBf, altCtx)
		altProvider := schemas.ModelProvider(alt.ProviderSlug)
		applyResponsesProviderMode(altBf, altCtx, altProvider)
		if needsRawResponse(alt.ProviderSlug) {
			altBf.SetValue(schemas.BifrostContextKeyAllowPerRequestRawOverride, true)
			altBf.SetValue(schemas.BifrostContextKeySendBackRawResponse, true)
		}
		altReq := *req
		altReq.Provider = altProvider
		if alt.RealModelID != "" {
			altReq.Model = alt.RealModelID
		}
		altStream, altErr := h.Client.ResponsesStreamRequest(altBf, &altReq)
		if altErr == nil {
			return altStream, nil, alt.CredentialID
		}
		altBf.Cancel()
		altStatus := 0
		if altErr.StatusCode != nil {
			altStatus = *altErr.StatusCode
		}
		if h.Health != nil {
			h.markUpstreamFailure(alt.CredentialID, classifyBfErr(altErr), errMessageBfChat(altErr), altStatus, h.policyForCategory(alt.Category), true)
		}
		bfErr = altErr
		if !isRetriable(altErr) {
			break
		}
	}
	return nil, bfErr, primaryCredID
}

func (h *ChatHandler) handleResponsesStream(
	w http.ResponseWriter,
	r *http.Request,
	ctx *schemas.BifrostContext,
	req *schemas.BifrostResponsesRequest,
	started time.Time,
	resolved *models.Model,
	requestedModel string,
	attr chatAttr,
) {
	chatReq := responsesToChatForAccounting(req)
	stream, bfErr, servingCredID := h.openResponsesStreamWithFailover(r, ctx, req, resolved)
	if bfErr != nil {
		h.recordError(r, chatReq, started, bfErr, resolved, attr)
		writeBifrostError(w, bfErr)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "stream_unsupported", "response writer does not support flush")
		return
	}

	var generated generatedText
	acc := usageAccumulator{output: &generated}
	var chatStreamState schemas.ChatToResponsesStreamState
	terminalSeen := false

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Connection", "keep-alive")
	if servingCredID != "" {
		if req.Provider != "" {
			w.Header().Set("X-Runtime-Provider", string(req.Provider))
		}
		w.Header().Set("X-Runtime-Attempts", "1")
	}
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	notify := r.Context().Done()
	for {
		select {
		case <-notify:
			log.Debug().Msg("client disconnected mid-stream")
			h.recordStreamEnd(r, chatReq, started, acc, &generated, "client_disconnect", resolved, attr, nil)
			return
		case chunk, ok := <-stream:
			if !ok {
				if !terminalSeen {
					_ = writeAnthropicSSEError(w, "upstream_truncated", "upstream connection closed before completion")
					if h.Health != nil && servingCredID != "" {
						h.Health.MarkFailure(servingCredID, "stream_truncated", "responses stream closed without terminal event", 0)
					}
					metrics.StreamTruncatedTotal.WithLabelValues(string(req.Provider), req.Model).Inc()
					flusher.Flush()
					h.recordStreamEnd(r, chatReq, started, acc, &generated, "stream_truncated", resolved, attr, nil)
					return
				}
				flusher.Flush()
				h.recordStreamEnd(r, chatReq, started, acc, &generated, "", resolved, attr, nil)
				return
			}
			if chunk == nil {
				continue
			}
			if chunk.BifrostError != nil {
				_ = writeAnthropicSSEError(w, "upstream_error", errMessage(chunk.BifrostError))
				flusher.Flush()
				h.recordStreamEnd(r, chatReq, started, acc, &generated, "upstream_error", resolved, attr, chunk.BifrostError)
				return
			}

			if ev := chunk.BifrostResponsesStreamResponse; ev != nil {
				evOut := ev.WithDefaults()
				if evOut.Response != nil && requestedModel != "" {
					evOut.Response.Model = requestedModel
				}
				if acc.firstAt.IsZero() && ((evOut.Delta != nil && *evOut.Delta != "") || (evOut.Arguments != nil && *evOut.Arguments != "")) {
					acc.firstAt = time.Now()
				}
				if evOut.Delta != nil {
					generated.b.WriteString(*evOut.Delta)
				}
				if evOut.Arguments != nil {
					generated.b.WriteString(*evOut.Arguments)
				}
				if evOut.Response != nil && evOut.Response.Usage != nil {
					if u := evOut.Response.Usage.ToBifrostLLMUsage(); u != nil {
						if u.PromptTokens > 0 {
							acc.prompt = u.PromptTokens
						}
						if u.CompletionTokens > 0 {
							acc.completion = u.CompletionTokens
						}
						if u.PromptTokensDetails != nil {
							acc.cacheRead = max(acc.cacheRead, u.PromptTokensDetails.CachedReadTokens)
							acc.cacheWrite = max(acc.cacheWrite, u.PromptTokensDetails.CachedWriteTokens)
						}
					}
				}
				evType := string(evOut.Type)
				if evType == "response.completed" || evType == "response.incomplete" || evType == "response.failed" {
					terminalSeen = true
					acc.finish = evType
				}
				if evType == "" {
					evType = "message"
				}
				_ = writeNamedSSEEvent(w, evType, evOut)
				flusher.Flush()
				continue
			}

			if chunk.BifrostChatResponse != nil {
				if !terminalSeen && hasFinishReason(chunk) {
					terminalSeen = true
				}
				accumulateUsage(&acc, chunk)
				noteStreamProgress(&acc, chunk)
				generated.add(chunk)
				for _, chatEv := range chunk.ToBifrostResponsesStreamResponse(&chatStreamState) {
					if chatEv == nil {
						continue
					}
					evOut := chatEv.WithDefaults()
					if evOut.Response != nil && requestedModel != "" {
						evOut.Response.Model = requestedModel
					}
					evType := string(evOut.Type)
					if evType == "response.completed" || evType == "response.incomplete" || evType == "response.failed" {
						terminalSeen = true
						acc.finish = evType
					}
					if evType == "" {
						evType = "message"
					}
					_ = writeNamedSSEEvent(w, evType, evOut)
				}
				flusher.Flush()
			}
		}
	}
}
