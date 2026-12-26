package routes

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/account"
	"github.com/tidert/tidert/gateway/internal/metrics"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/responsecache"
	"github.com/tidert/tidert/gateway/internal/truncation"
)

type anthropicMessagesRequest struct {
	Model         string                 `json:"model"`
	Messages      []anthropicWireMessage `json:"messages"`
	System        json.RawMessage        `json:"system,omitempty"`
	MaxTokens     *int                   `json:"max_tokens,omitempty"`
	Temperature   *float64               `json:"temperature,omitempty"`
	TopP          *float64               `json:"top_p,omitempty"`
	TopK          *int                   `json:"top_k,omitempty"`
	StopSequences []string               `json:"stop_sequences,omitempty"`
	Stream        bool                   `json:"stream,omitempty"`
	Tools         []anthropicWireTool    `json:"tools,omitempty"`
	ToolChoice    *anthropicToolChoice   `json:"tool_choice,omitempty"`
	Thinking      map[string]any         `json:"thinking,omitempty"`
	Models        []string               `json:"models,omitempty"`
}

type anthropicWireMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type anthropicWireTool struct {
	Type         string          `json:"type,omitempty"`
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	InputSchema  map[string]any  `json:"input_schema,omitempty"`
	CacheControl json.RawMessage `json:"cache_control,omitempty"`
}

type anthropicToolChoice struct {
	Type                   string `json:"type"`
	Name                   string `json:"name,omitempty"`
	DisableParallelToolUse *bool  `json:"disable_parallel_tool_use,omitempty"`
}

type anthropicContentBlock struct {
	Type         string                `json:"type"`
	Text         string                `json:"text,omitempty"`
	Thinking     string                `json:"thinking,omitempty"`
	Signature    string                `json:"signature,omitempty"`
	ID           string                `json:"id,omitempty"`
	Name         string                `json:"name,omitempty"`
	Input        json.RawMessage       `json:"input,omitempty"`
	ToolUseID    string                `json:"tool_use_id,omitempty"`
	Content      json.RawMessage       `json:"content,omitempty"`
	IsError      bool                  `json:"is_error,omitempty"`
	Source       *anthropicMediaSource `json:"source,omitempty"`
	CacheControl json.RawMessage       `json:"cache_control,omitempty"`
}

type anthropicMediaSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

type anthropicEmptyObject struct{}

type anthropicUsageWire struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

type anthropicMessageStartPayload struct {
	ID           string                 `json:"id"`
	Type         string                 `json:"type"`
	Role         string                 `json:"role"`
	Model        string                 `json:"model"`
	Content      []anthropicEmptyObject `json:"content"`
	StopReason   *string                `json:"stop_reason"`
	StopSequence *string                `json:"stop_sequence"`
	Usage        anthropicUsageWire     `json:"usage"`
}

type anthropicMessageStartEvent struct {
	Type    string                       `json:"type"`
	Message anthropicMessageStartPayload `json:"message"`
}

type anthropicTextBlockWire struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type anthropicThinkingBlockWire struct {
	Type      string `json:"type"`
	Thinking  string `json:"thinking"`
	Signature string `json:"signature"`
}

type anthropicToolUseBlockWire struct {
	Type  string               `json:"type"`
	ID    string               `json:"id"`
	Name  string               `json:"name"`
	Input anthropicEmptyObject `json:"input"`
}

type anthropicTextBlockStartEvent struct {
	Type         string                 `json:"type"`
	Index        int                    `json:"index"`
	ContentBlock anthropicTextBlockWire `json:"content_block"`
}

type anthropicThinkingBlockStartEvent struct {
	Type         string                     `json:"type"`
	Index        int                        `json:"index"`
	ContentBlock anthropicThinkingBlockWire `json:"content_block"`
}

type anthropicToolUseBlockStartEvent struct {
	Type         string                    `json:"type"`
	Index        int                       `json:"index"`
	ContentBlock anthropicToolUseBlockWire `json:"content_block"`
}

type anthropicDeltaPayload struct {
	Type        string `json:"type"`
	Text        string `json:"text,omitempty"`
	Thinking    string `json:"thinking,omitempty"`
	PartialJSON string `json:"partial_json,omitempty"`
}

type anthropicBlockDeltaEvent struct {
	Type  string                `json:"type"`
	Index int                   `json:"index"`
	Delta anthropicDeltaPayload `json:"delta"`
}

type anthropicBlockStopEvent struct {
	Type  string `json:"type"`
	Index int    `json:"index"`
}

type anthropicMessageDeltaBody struct {
	StopReason   string  `json:"stop_reason"`
	StopSequence *string `json:"stop_sequence"`
}

type anthropicMessageDeltaEvent struct {
	Type  string                    `json:"type"`
	Delta anthropicMessageDeltaBody `json:"delta"`
	Usage anthropicUsageWire        `json:"usage"`
}

type anthropicErrorDetail struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type anthropicErrorEvent struct {
	Type  string               `json:"type"`
	Error anthropicErrorDetail `json:"error"`
}

type anthropicCountTokensResponse struct {
	InputTokens int `json:"input_tokens"`
}

var (
	anthropicPingSSE         = []byte("event: ping\ndata: {\"type\":\"ping\"}\n\n")
	anthropicMessageStopSSE  = []byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	emptyAnthropicStartSlice = make([]anthropicEmptyObject, 0)

	anthropicDeltaEventPool = sync.Pool{
		New: func() any {
			return &anthropicBlockDeltaEvent{}
		},
	}
	anthropicBlockStopPool = sync.Pool{
		New: func() any {
			return &anthropicBlockStopEvent{}
		},
	}
)

func (h *ChatHandler) Messages(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<20))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeAnthropicError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds maximum allowed size")
			return
		}
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "failed to read body")
		return
	}

	areq, chatReq, err := decodeAnthropicMessagesRequest(body, true)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}

	requestedModel := areq.Model
	if h.ResponseCache != nil && !chatReq.Stream {
		if scopedUID := h.responseCacheScope(r); scopedUID != "" {
			var bodyMap map[string]any
			if jerr := chatJSON.Unmarshal(body, &bodyMap); jerr == nil {
				bodyMap["__wire"] = "anthropic_messages"
				if key := responsecache.ComputeKey(scopedUID, bodyMap); key != "" {
					if cached, servedBy, ok := h.ResponseCache.GetWithMeta(key); ok {
						w.Header().Set("X-Runtime-Cache", "hit")
						writeSonicJSON(w, http.StatusOK, cached)
						inTok, outTok := extractAnthropicCachedTokens(cached)
						h.recordCacheHit(r, requestedModel, servedBy, inTok, outTok)
						return
					}
				}
			}
		}
	}

	provider, model, resolvedModel, ctxOut := h.resolveModel(r, chatReq.Model)
	if unroutable(provider, ctxOut) {
		for _, alt := range chatReq.Models {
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
			chatReq.Model = alt
			requestedModel = alt
			break
		}
	}
	if h.refuseOnLookupOutage(w, r, ctxOut, provider, chatReq.Model, resolvedModel, func(status int, _, message string) {
		writeAnthropicError(w, status, "api_error", message)
	}) {
		return
	}
	if provider == "" {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error",
			fmt.Sprintf("model %q is unknown", chatReq.Model))
		return
	}
	releaseModel, admitted := h.admitModel(w, r, ctxOut, requestedModel, resolvedModel)
	if !admitted {
		return
	}
	defer releaseModel()
	if blocked, ok := ctxOut.Value(routeBlockedByPlanKey).(planBlockInfo); ok {
		writeAnthropicError(w, http.StatusForbidden, "permission_error",
			fmt.Sprintf("plan '%s' does not allow access to provider '%s' for model '%s'", blocked.PlanID, blocked.Provider, blocked.Alias))
		return
	}
	if resolvedModel == nil && (quota.WalletHoldFrom(r.Context()) != nil || !account.IsKnown(string(provider))) {
		writeAnthropicError(w, http.StatusNotFound, "not_found_error",
			fmt.Sprintf("model '%s' (provider: %s) is not available on this gateway", chatReq.Model, string(provider)))
		return
	}

	if resolvedModel != nil && resolvedModel.MaxOutputTokens > 0 &&
		chatReq.MaxTokens != nil && *chatReq.MaxTokens > resolvedModel.MaxOutputTokens {
		capped := resolvedModel.MaxOutputTokens
		chatReq.MaxTokens = &capped
	}

	if quota.WalletHoldFrom(r.Context()) != nil {
		limit, outcome := reserveWallet(r.Context(), resolvedModel, body, chatReq.MaxTokens, 1)
		if outcome != quota.Reserved {
			status, kind, message := quota.WalletRefusal(r.Context(), outcome)
			if outcome == quota.WalletInUse {
				w.Header().Set("Retry-After", "1")
			}
			writeAnthropicError(w, status, kind, message)
			return
		}
		chatReq.MaxTokens = limit
		ctxOut = billedToTheEnd(ctxOut, chatReq.Stream)
	}

	applyAnthropicThinkingToChatRequest(&chatReq, areq.Thinking, provider, model)
	normalizeRequestForProvider(&chatReq, string(provider), model)

	messages := convertMessages(chatReq.Messages)
	params := buildParams(chatReq)
	if areq.TopK != nil && *areq.TopK > 0 {
		if params == nil {
			params = &schemas.ChatParameters{}
		}
		tk := *areq.TopK
		params.TopK = &tk
	}
	sanitizeParamsForModel(params, model)
	params = attachExtraParams(params, chatReq.Extra)

	cacheOff := promptCacheOff(r)
	keepMarkers := account.Default().KeepsCacheMarkers(string(provider)) && (hasWireCacheMarkers(chatReq) || (takesAnthropicMarkers(model) && !cacheOff))
	if keepMarkers && !hasWireCacheMarkers(chatReq) {
		markWireCachePrefix(&chatReq)
	}
	if keepMarkers {
		params = keepWireCacheMarkers(params, chatReq)
	}
	if !cacheOff {
		enablePromptCaching(provider, messages, params)
	}

	bfReq := &schemas.BifrostChatRequest{
		Provider: provider,
		Model:    model,
		Input:    messages,
		Params:   params,
	}

	bfCtx := schemas.NewBifrostContext(ctxOut, time.Now().Add(10*time.Minute))
	defer bfCtx.Cancel()
	applyOAuthHeaders(bfCtx, ctxOut)
	if needsRawResponse(string(provider)) {
		bfCtx.SetValue(schemas.BifrostContextKeyAllowPerRequestRawOverride, true)
		bfCtx.SetValue(schemas.BifrostContextKeySendBackRawResponse, true)
	}
	mergeNormalizationHeaders(bfCtx, chatReq.Headers)
	if len(chatReq.Extra) > 0 || keepMarkers {
		bfCtx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
	}

	attr := chatAttribution(r)
	if h.Content != nil && h.Content.ContentEnabled() {
		attr.body = body
	}

	started := time.Now()
	if chatReq.Stream {
		body = nil
		h.handleAnthropicStream(w, r, bfCtx, bfReq, started, resolvedModel, requestedModel, attr)
		return
	}
	h.handleAnthropicUnary(w, r, bfCtx, bfReq, started, resolvedModel, requestedModel, attr, body)
}

func (h *ChatHandler) CountMessageTokens(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<20))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeAnthropicError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds maximum allowed size")
			return
		}
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "failed to read body")
		return
	}

	_, chatReq, err := decodeAnthropicMessagesRequest(body, false)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}

	provider, model, _, _ := h.resolveModel(r, chatReq.Model)
	countModel := model
	if countModel == "" {
		countModel = chatReq.Model
	}
	bfReq := &schemas.BifrostChatRequest{
		Provider: provider,
		Model:    countModel,
		Input:    convertMessages(chatReq.Messages),
		Params:   buildParams(chatReq),
	}
	sent := promptText(bfReq)
	tokens, ok := truncation.ExactTokens(countModel, sent)
	if !ok {
		tokens = truncation.TextTokens(countModel, sent)
	}
	images := countPromptImages(bfReq.Input)
	tokens += images * 1000
	if tokens < 1 && (len(bfReq.Input) > 0 || (bfReq.Params != nil && len(bfReq.Params.Tools) > 0)) {
		tokens = 1
	}
	writeSonicJSON(w, http.StatusOK, &anthropicCountTokensResponse{InputTokens: tokens})
}

func countPromptImages(msgs []schemas.ChatMessage) int {
	n := 0
	for _, m := range msgs {
		if m.Content == nil {
			continue
		}
		for _, blk := range m.Content.ContentBlocks {
			if blk.Type == schemas.ChatContentBlockTypeImage {
				n++
			}
		}
	}
	return n
}

func decodeAnthropicMessagesRequest(body []byte, applyDefaultMaxTokens bool) (anthropicMessagesRequest, openAIChatRequest, error) {
	var areq anthropicMessagesRequest
	if err := chatJSON.Unmarshal(body, &areq); err != nil {
		return areq, openAIChatRequest{}, fmt.Errorf("could not parse request: %w", err)
	}
	areq.Model = strings.TrimSpace(areq.Model)
	if areq.Model == "" {
		return areq, openAIChatRequest{}, errors.New("model is required")
	}
	if len(areq.Messages) == 0 {
		return areq, openAIChatRequest{}, errors.New("messages must be non-empty")
	}
	if areq.MaxTokens != nil && *areq.MaxTokens <= 0 {
		return areq, openAIChatRequest{}, errors.New("max_tokens must be greater than 0")
	}
	if areq.MaxTokens == nil && applyDefaultMaxTokens {
		def := 4096
		areq.MaxTokens = &def
	}

	outMsgs := make([]openAIChatMessage, 0, len(areq.Messages)+1)
	if len(areq.System) > 0 && string(bytes.TrimSpace(areq.System)) != "null" {
		sysMsg, ok, err := convertAnthropicSystem(areq.System)
		if err != nil {
			return areq, openAIChatRequest{}, err
		}
		if ok {
			outMsgs = append(outMsgs, sysMsg)
		}
	}

	for _, wm := range areq.Messages {
		role := strings.TrimSpace(wm.Role)
		if role != "user" && role != "assistant" {
			return areq, openAIChatRequest{}, fmt.Errorf("unsupported message role %q", wm.Role)
		}
		converted, err := convertAnthropicWireMessage(role, wm.Content)
		if err != nil {
			return areq, openAIChatRequest{}, err
		}
		outMsgs = append(outMsgs, converted...)
	}

	tools := convertAnthropicTools(areq.Tools)
	toolChoice := convertAnthropicToolChoice(areq.ToolChoice)

	chatReq := openAIChatRequest{
		Model:       areq.Model,
		Messages:    outMsgs,
		Stream:      areq.Stream,
		MaxTokens:   areq.MaxTokens,
		Temperature: areq.Temperature,
		TopP:        areq.TopP,
		Tools:       tools,
		ToolChoice:  toolChoice,
		Stop:        areq.StopSequences,
		Models:      areq.Models,
	}
	return areq, chatReq, nil
}

func convertAnthropicSystem(raw json.RawMessage) (openAIChatMessage, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return openAIChatMessage{}, false, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := chatJSON.Unmarshal(trimmed, &s); err != nil {
			return openAIChatMessage{}, false, fmt.Errorf("invalid system string: %w", err)
		}
		if s == "" {
			return openAIChatMessage{}, false, nil
		}
		return openAIChatMessage{Role: "system", Content: s}, true, nil
	}
	var blocks []anthropicContentBlock
	if err := chatJSON.Unmarshal(trimmed, &blocks); err != nil {
		return openAIChatMessage{}, false, fmt.Errorf("invalid system blocks: %w", err)
	}
	parts := make([]any, 0, len(blocks))
	hasCacheMarker := false
	var plain strings.Builder
	for _, b := range blocks {
		if b.Type != "" && b.Type != "text" {
			continue
		}
		part := map[string]any{"type": "text", "text": b.Text}
		if cc := decodeRawMap(b.CacheControl); len(cc) > 0 {
			part["cache_control"] = cc
			hasCacheMarker = true
		}
		parts = append(parts, part)
		if plain.Len() > 0 && b.Text != "" {
			plain.WriteByte('\n')
		}
		plain.WriteString(b.Text)
	}
	if len(parts) == 0 {
		return openAIChatMessage{}, false, nil
	}
	if hasCacheMarker {
		return openAIChatMessage{Role: "system", Content: parts}, true, nil
	}
	if plain.Len() == 0 {
		return openAIChatMessage{}, false, nil
	}
	return openAIChatMessage{Role: "system", Content: plain.String()}, true, nil
}

func convertAnthropicWireMessage(role string, raw json.RawMessage) ([]openAIChatMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return []openAIChatMessage{{Role: role, Content: ""}}, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := chatJSON.Unmarshal(trimmed, &s); err != nil {
			return nil, fmt.Errorf("invalid %s content string: %w", role, err)
		}
		return []openAIChatMessage{{Role: role, Content: s}}, nil
	}
	var blocks []anthropicContentBlock
	if err := chatJSON.Unmarshal(trimmed, &blocks); err != nil {
		return nil, fmt.Errorf("invalid %s content blocks: %w", role, err)
	}
	if role == "assistant" {
		return convertAnthropicAssistantBlocks(blocks), nil
	}
	return convertAnthropicUserBlocks(blocks), nil
}

func convertAnthropicAssistantBlocks(blocks []anthropicContentBlock) []openAIChatMessage {
	var textParts []any
	var plain strings.Builder
	hasCacheMarker := false
	var toolCalls []map[string]any

	for _, b := range blocks {
		switch b.Type {
		case "text":
			part := map[string]any{"type": "text", "text": b.Text}
			if cc := decodeRawMap(b.CacheControl); len(cc) > 0 {
				part["cache_control"] = cc
				hasCacheMarker = true
			}
			textParts = append(textParts, part)
			plain.WriteString(b.Text)
		case "tool_use":
			id := b.ID
			if id == "" {
				id = "toolu_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:24]
			}
			args := "{}"
			if trimmed := bytes.TrimSpace(b.Input); len(trimmed) > 0 && string(trimmed) != "null" {
				args = string(trimmed)
			}
			toolCalls = append(toolCalls, map[string]any{
				"id":   id,
				"type": "function",
				"function": map[string]any{
					"name":      b.Name,
					"arguments": args,
				},
			})
		}
	}

	var content any
	if hasCacheMarker && len(textParts) > 0 {
		content = textParts
	} else if plain.Len() > 0 {
		content = plain.String()
	} else if len(toolCalls) == 0 {
		content = ""
	}
	return []openAIChatMessage{{
		Role:      "assistant",
		Content:   content,
		ToolCalls: toolCalls,
	}}
}

func convertAnthropicUserBlocks(blocks []anthropicContentBlock) []openAIChatMessage {
	var out []openAIChatMessage
	var userParts []any
	hasMediaOrCache := false
	var plain strings.Builder

	flushUser := func() {
		if len(userParts) == 0 {
			return
		}
		var content any
		if hasMediaOrCache {
			copied := make([]any, len(userParts))
			copy(copied, userParts)
			content = copied
		} else {
			content = plain.String()
		}
		out = append(out, openAIChatMessage{Role: "user", Content: content})
		userParts = userParts[:0]
		hasMediaOrCache = false
		plain.Reset()
	}

	var trailingImages []any
	for _, b := range blocks {
		switch b.Type {
		case "tool_result":
			flushUser()
			toolText, media := extractAnthropicToolResult(b)
			toolID := b.ToolUseID
			if toolID == "" {
				toolID = b.ID
			}
			out = append(out, openAIChatMessage{
				Role:       "tool",
				ToolCallID: toolID,
				Content:    toolText,
			})
			if len(media) > 0 {
				trailingImages = append(trailingImages, media...)
			}
		case "text":
			part := map[string]any{"type": "text", "text": b.Text}
			if cc := decodeRawMap(b.CacheControl); len(cc) > 0 {
				part["cache_control"] = cc
				hasMediaOrCache = true
			}
			userParts = append(userParts, part)
			plain.WriteString(b.Text)
		case "image":
			if img, ok := convertAnthropicImageBlock(b); ok {
				userParts = append(userParts, img)
				hasMediaOrCache = true
			}
		case "document":
			if docPart, isMedia, ok := convertAnthropicDocumentBlock(b); ok {
				userParts = append(userParts, docPart)
				if isMedia {
					hasMediaOrCache = true
				} else if m, ok2 := docPart.(map[string]any); ok2 {
					if s, ok3 := m["text"].(string); ok3 {
						plain.WriteString(s)
					}
				}
			}
		}
	}

	if len(trailingImages) > 0 {
		for _, img := range trailingImages {
			userParts = append(userParts, img)
		}
		hasMediaOrCache = true
	}
	flushUser()
	if len(out) == 0 {
		return []openAIChatMessage{{Role: "user", Content: ""}}
	}
	return out
}

func extractAnthropicToolResult(b anthropicContentBlock) (string, []any) {
	trimmed := bytes.TrimSpace(b.Content)
	var text string
	var media []any
	if len(trimmed) > 0 && string(trimmed) != "null" {
		if trimmed[0] == '"' {
			_ = chatJSON.Unmarshal(trimmed, &text)
		} else if trimmed[0] == '[' {
			var sub []anthropicContentBlock
			if chatJSON.Unmarshal(trimmed, &sub) == nil {
				var sb strings.Builder
				for _, item := range sub {
					switch item.Type {
					case "text":
						if sb.Len() > 0 && item.Text != "" {
							sb.WriteByte('\n')
						}
						sb.WriteString(item.Text)
					case "image":
						if img, ok := convertAnthropicImageBlock(item); ok {
							media = append(media, img)
						}
					}
				}
				text = sb.String()
			} else {
				text = string(trimmed)
			}
		} else {
			text = string(trimmed)
		}
	}
	if b.IsError {
		if text == "" {
			text = "Error: tool execution failed"
		} else if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(text)), "error") {
			text = "Error: " + text
		}
	}
	return text, media
}

func convertAnthropicImageBlock(b anthropicContentBlock) (map[string]any, bool) {
	if b.Source == nil {
		return nil, false
	}
	var url string
	switch b.Source.Type {
	case "base64":
		if b.Source.Data == "" {
			return nil, false
		}
		mt := b.Source.MediaType
		if mt == "" {
			mt = "image/png"
		}
		url = "data:" + mt + ";base64," + b.Source.Data
	case "url":
		url = b.Source.URL
	}
	if url == "" {
		return nil, false
	}
	out := map[string]any{
		"type":      "image_url",
		"image_url": map[string]any{"url": url},
	}
	if cc := decodeRawMap(b.CacheControl); len(cc) > 0 {
		out["cache_control"] = cc
	}
	return out, true
}

func convertAnthropicDocumentBlock(b anthropicContentBlock) (any, bool, bool) {
	if b.Source == nil {
		return nil, false, false
	}
	switch b.Source.Type {
	case "text":
		return map[string]any{"type": "text", "text": b.Source.Data}, false, true
	case "base64":
		if b.Source.Data == "" {
			return nil, false, false
		}
		mt := b.Source.MediaType
		if mt == "" {
			mt = "application/pdf"
		}
		return map[string]any{
			"type": "file",
			"file": map[string]any{
				"filename":  "document.pdf",
				"file_data": "data:" + mt + ";base64," + b.Source.Data,
			},
		}, true, true
	}
	return nil, false, false
}

func convertAnthropicTools(in []anthropicWireTool) []map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(in))
	for _, t := range in {
		if t.Name == "" {
			continue
		}
		schema := t.InputSchema
		if len(schema) == 0 {
			schema = map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			}
		}
		fn := map[string]any{
			"name":       t.Name,
			"parameters": schema,
		}
		if t.Description != "" {
			fn["description"] = t.Description
		}
		tool := map[string]any{
			"type":     "function",
			"function": fn,
		}
		if cc := decodeRawMap(t.CacheControl); len(cc) > 0 {
			tool["cache_control"] = cc
		}
		out = append(out, tool)
	}
	return out
}

func convertAnthropicToolChoice(tc *anthropicToolChoice) any {
	if tc == nil || tc.Type == "" {
		return nil
	}
	switch tc.Type {
	case "auto":
		return "auto"
	case "any":
		return "required"
	case "none":
		return "none"
	case "tool":
		if tc.Name == "" {
			return "auto"
		}
		return map[string]any{
			"type": "function",
			"function": map[string]any{
				"name": tc.Name,
			},
		}
	}
	return nil
}

func applyAnthropicThinkingToChatRequest(chatReq *openAIChatRequest, thinking map[string]any, provider schemas.ModelProvider, model string) {
	if len(thinking) == 0 {
		return
	}
	typ, _ := thinking["type"].(string)
	if cacheControlProviders[provider] {
		if chatReq.Extra == nil {
			chatReq.Extra = make(map[string]any, 1)
		}
		chatReq.Extra["thinking"] = thinking
		return
	}
	if typ != "enabled" && typ != "adaptive" {
		return
	}
	if isReasoningModel(model) {
		budget, _ := toFloat(thinking["budget_tokens"])
		effort := "medium"
		switch {
		case budget > 0 && budget <= 2048:
			effort = "low"
		case budget >= 16384:
			effort = "high"
		}
		if chatReq.Extra == nil {
			chatReq.Extra = make(map[string]any, 1)
		}
		chatReq.Extra["reasoning_effort"] = effort
	}
}

func decodeRawMap(raw json.RawMessage) map[string]any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	var m map[string]any
	if chatJSON.Unmarshal(trimmed, &m) != nil {
		return nil
	}
	return m
}

func (h *ChatHandler) handleAnthropicUnary(
	w http.ResponseWriter,
	r *http.Request,
	ctx *schemas.BifrostContext,
	req *schemas.BifrostChatRequest,
	started time.Time,
	resolved *models.Model,
	requestedModel string,
	attr chatAttr,
	rawBody []byte,
) {
	resp, bfErr, servedBy, attempts, trail := h.dispatch(r, ctx, req, resolved)
	if bfErr != nil {
		h.recordError(r, req, started, bfErr, resolved, attr)
		writeAnthropicBifrostError(w, bfErr)
		return
	}
	if h.Health != nil && servedBy != "" {
		h.Health.MarkSuccess(servedBy)
	}
	h.recordResponseWithTrail(r, req, started, resp, resolved, attr, servedBy, attempts, trail)
	emitFailoverHeaders(w, resp, attempts, trail)

	out := bifrostToAnthropicMessage(resp, requestedModel)
	if h.ResponseCache != nil && len(rawBody) > 0 {
		if scopedUID := h.responseCacheScope(r); scopedUID != "" {
			var bodyMap map[string]any
			if jerr := chatJSON.Unmarshal(rawBody, &bodyMap); jerr == nil {
				bodyMap["__wire"] = "anthropic_messages"
				if key := responsecache.ComputeKey(scopedUID, bodyMap); key != "" {
					origServedBy := ""
					if resp != nil && resp.ExtraFields.Provider != "" {
						origServedBy = string(resp.ExtraFields.Provider)
					}
					h.ResponseCache.SetWithMeta(key, out, origServedBy)
				}
			}
		}
	}
	writeSonicJSON(w, http.StatusOK, out)
}

func bifrostToAnthropicMessage(bf *schemas.BifrostChatResponse, requestedModel string) map[string]any {
	content := make([]map[string]any, 0, 4)
	finishReason := ""
	hasToolUse := false

	if bf != nil && len(bf.Choices) > 0 {
		ch := bf.Choices[0]
		if ch.FinishReason != nil {
			finishReason = *ch.FinishReason
		}
		var text string
		var reasoning string
		var nativeCalls []schemas.ChatAssistantMessageToolCall
		if ch.ChatNonStreamResponseChoice != nil && ch.ChatNonStreamResponseChoice.Message != nil {
			m := ch.ChatNonStreamResponseChoice.Message
			if m.Content != nil {
				if m.Content.ContentStr != nil {
					text = *m.Content.ContentStr
				} else {
					var sb strings.Builder
					for _, blk := range m.Content.ContentBlocks {
						if blk.Text != nil {
							sb.WriteString(*blk.Text)
						}
					}
					text = sb.String()
				}
			}
			if m.ChatAssistantMessage != nil {
				nativeCalls = m.ChatAssistantMessage.ToolCalls
				if m.ChatAssistantMessage.Reasoning != nil {
					reasoning = *m.ChatAssistantMessage.Reasoning
				}
			}
		}

		var xmlCalls []map[string]any
		if len(nativeCalls) == 0 && text != "" {
			choiceScratch := map[string]any{"finish_reason": finishReason}
			msgScratch := map[string]any{"content": text}
			if normalizeXMLToolCalls(choiceScratch, msgScratch) {
				if cleaned, ok := msgScratch["content"].(string); ok {
					text = cleaned
				} else {
					text = ""
				}
				if extracted, ok := msgScratch["tool_calls"].([]map[string]any); ok {
					xmlCalls = extracted
				}
				if fr, ok := choiceScratch["finish_reason"].(string); ok {
					finishReason = fr
				}
			}
		}

		if reasoning != "" {
			content = append(content, map[string]any{
				"type":      "thinking",
				"thinking":  reasoning,
				"signature": "",
			})
		}
		if text != "" {
			content = append(content, map[string]any{
				"type": "text",
				"text": text,
			})
		}
		for _, tc := range nativeCalls {
			id := ""
			if tc.ID != nil {
				id = *tc.ID
			}
			if id == "" {
				id = "toolu_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:24]
			}
			name := ""
			if tc.Function.Name != nil {
				name = *tc.Function.Name
			}
			content = append(content, map[string]any{
				"type":  "tool_use",
				"id":    id,
				"name":  name,
				"input": parseToolInputObject(tc.Function.Arguments),
			})
			hasToolUse = true
		}
		for _, xc := range xmlCalls {
			id, _ := xc["id"].(string)
			if id == "" {
				id = "toolu_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:24]
			}
			fn, _ := xc["function"].(map[string]any)
			name, _ := fn["name"].(string)
			args, _ := fn["arguments"].(string)
			content = append(content, map[string]any{
				"type":  "tool_use",
				"id":    id,
				"name":  name,
				"input": parseToolInputObject(args),
			})
			hasToolUse = true
		}
	}

	var promptTotal, completion, cacheRead, cacheWrite int
	id := ""
	modelOut := requestedModel
	if bf != nil {
		id = bf.ID
		if modelOut == "" {
			modelOut = bf.Model
		}
		if u := bf.Usage; u != nil {
			promptTotal = u.PromptTokens
			completion = u.CompletionTokens
			if u.PromptTokensDetails != nil {
				cacheRead = u.PromptTokensDetails.CachedReadTokens
				cacheWrite = u.PromptTokensDetails.CachedWriteTokens
			}
			if cacheRead == 0 && cacheWrite == 0 {
				if rTok, wTok, ok := fallbackCacheTokensFromRaw(string(bf.ExtraFields.Provider), bf.ExtraFields); ok {
					cacheRead, cacheWrite = rTok, wTok
				}
			}
		}
	}

	return map[string]any{
		"id":            anthropicMessageID(id),
		"type":          "message",
		"role":          "assistant",
		"model":         modelOut,
		"content":       content,
		"stop_reason":   anthropicStopReason(finishReason, hasToolUse),
		"stop_sequence": nil,
		"usage":         anthropicUsageMap(promptTotal, completion, cacheRead, cacheWrite),
	}
}

func (h *ChatHandler) handleAnthropicStream(
	w http.ResponseWriter,
	r *http.Request,
	ctx *schemas.BifrostContext,
	req *schemas.BifrostChatRequest,
	started time.Time,
	resolved *models.Model,
	requestedModel string,
	attr chatAttr,
) {
	opened, bfErr := h.openStreamWithFailover(r, ctx, req, resolved)
	if bfErr != nil {
		h.recordError(r, req, started, bfErr, resolved, attr)
		writeAnthropicBifrostError(w, bfErr)
		return
	}
	defer opened.release()
	stream, servingCredID := opened.stream, opened.credID
	src := opened.source()

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeAnthropicError(w, http.StatusInternalServerError, "api_error", "response writer does not support flush")
		return
	}

	var generated generatedText
	generated.keep = h.Content != nil && h.Content.ContentEnabled()
	acc := usageAccumulator{output: &generated}
	var xmlBuffer map[int]*strings.Builder
	finishReasonSeen := false
	lastFinishReason := ""
	sawToolUse := false

	msgID := anthropicMessageID("")
	modelOut := requestedModel
	if modelOut == "" {
		modelOut = req.Model
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Connection", "keep-alive")
	if servingCredID != "" {
		if opened.provider != "" {
			w.Header().Set("X-Runtime-Provider", opened.provider)
		}
		w.Header().Set("X-Runtime-Attempts", strconv.Itoa(opened.attempts))
	}
	w.WriteHeader(http.StatusOK)

	_ = writeNamedSSEEvent(w, "message_start", &anthropicMessageStartEvent{
		Type: "message_start",
		Message: anthropicMessageStartPayload{
			ID:      msgID,
			Type:    "message",
			Role:    "assistant",
			Model:   modelOut,
			Content: emptyAnthropicStartSlice,
			Usage:   anthropicUsageStruct(0, 0, 0, 0),
		},
	})
	_, _ = w.Write(anthropicPingSSE)
	flusher.Flush()

	nextBlockIdx := 0
	openBlockIdx := -1
	openBlockKind := ""
	var toolBlockIdx map[uint16]int
	var toolBlockID map[uint16]string
	var closedMask uint64
	var closedOverflow map[int]bool

	closeBlock := func(idx int) {
		if idx < 0 {
			return
		}
		if idx < 64 {
			bit := uint64(1) << uint(idx)
			if closedMask&bit != 0 {
				return
			}
			closedMask |= bit
		} else {
			if closedOverflow[idx] {
				return
			}
			if closedOverflow == nil {
				closedOverflow = make(map[int]bool, 4)
			}
			closedOverflow[idx] = true
		}
		_ = writeAnthropicBlockStop(w, idx)
		if openBlockIdx == idx {
			openBlockIdx = -1
			openBlockKind = ""
		}
	}

	notify := r.Context().Done()
	for {
		select {
		case <-notify:
			log.Debug().Msg("client disconnected mid-stream")
			h.recordStreamEnd(r, req, started, acc, &generated, "client_disconnect", resolved, attr, nil)
			return
		case chunk, ok := <-src:
			src = stream
			if !ok {
				if !finishReasonSeen {
					_ = writeAnthropicSSEError(w, "api_error", "upstream connection closed before completion")
					if h.Health != nil && servingCredID != "" {
						h.Health.MarkFailure(servingCredID, "stream_truncated", "stream channel closed without finish_reason", 0)
					}
					metrics.StreamTruncatedTotal.WithLabelValues(string(req.Provider), req.Model).Inc()
					flusher.Flush()
					h.recordStreamEnd(r, req, started, acc, &generated, "stream_truncated", resolved, attr, nil)
					return
				}

				for idx := 0; idx < nextBlockIdx; idx++ {
					closeBlock(idx)
				}

				if !sawToolUse && len(xmlBuffer) > 0 {
					if buf := xmlBuffer[0]; buf != nil && buf.Len() > 0 {
						choiceScratch := map[string]any{"finish_reason": lastFinishReason}
						msgScratch := map[string]any{"content": buf.String()}
						if normalizeXMLToolCalls(choiceScratch, msgScratch) {
							if extracted, ok2 := msgScratch["tool_calls"].([]map[string]any); ok2 {
								for _, xc := range extracted {
									id, _ := xc["id"].(string)
									if id == "" {
										id = "toolu_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:24]
									}
									fn, _ := xc["function"].(map[string]any)
									name, _ := fn["name"].(string)
									args, _ := fn["arguments"].(string)
									if args == "" {
										args = "{}"
									}
									idx := nextBlockIdx
									nextBlockIdx++
									_ = writeNamedSSEEvent(w, "content_block_start", &anthropicToolUseBlockStartEvent{
										Type:  "content_block_start",
										Index: idx,
										ContentBlock: anthropicToolUseBlockWire{
											Type: "tool_use",
											ID:   id,
											Name: name,
										},
									})
									_ = writeAnthropicInputJSONDelta(w, idx, args)
									closeBlock(idx)
									sawToolUse = true
								}
							}
						}
					}
				}

				if acc.prompt == 0 || (acc.completion == 0 && generated.b.Len() > 0) {
					p, c, src := countUsage(req, generated.b.String())
					if acc.prompt == 0 {
						acc.prompt, acc.source = p, src
					}
					if acc.completion == 0 && generated.b.Len() > 0 {
						acc.completion, acc.source = c, src
					}
				}
				cacheRead := max(acc.cacheRead, acc.inlineCacheRead)
				cacheWrite := max(acc.cacheWrite, acc.inlineCacheWrite)

				_ = writeNamedSSEEvent(w, "message_delta", &anthropicMessageDeltaEvent{
					Type: "message_delta",
					Delta: anthropicMessageDeltaBody{
						StopReason: anthropicStopReason(lastFinishReason, sawToolUse),
					},
					Usage: anthropicUsageStruct(acc.prompt, acc.completion, cacheRead, cacheWrite),
				})
				_, _ = w.Write(anthropicMessageStopSSE)
				flusher.Flush()
				h.recordStreamEnd(r, req, started, acc, &generated, "", resolved, attr, nil)
				return
			}

			if chunk == nil {
				continue
			}
			if chunk.BifrostError != nil {
				_ = writeAnthropicSSEError(w, anthropicErrorTypeForBifrost(chunk.BifrostError), errMessage(chunk.BifrostError))
				flusher.Flush()
				h.recordStreamEnd(r, req, started, acc, &generated, "upstream_error", resolved, attr, chunk.BifrostError)
				return
			}

			if !finishReasonSeen && hasFinishReason(chunk) {
				finishReasonSeen = true
			}
			accumulateUsage(&acc, chunk)
			noteStreamProgress(&acc, chunk)
			generated.add(chunk)

			if chunk.BifrostChatResponse == nil {
				continue
			}
			for _, ch := range chunk.BifrostChatResponse.Choices {
				if ch.FinishReason != nil && *ch.FinishReason != "" {
					lastFinishReason = *ch.FinishReason
				}
				if ch.ChatStreamResponseChoice == nil || ch.ChatStreamResponseChoice.Delta == nil {
					continue
				}
				d := ch.ChatStreamResponseChoice.Delta

				if d.Reasoning != nil && *d.Reasoning != "" {
					if openBlockKind != "thinking" {
						closeBlock(openBlockIdx)
						openBlockIdx = nextBlockIdx
						nextBlockIdx++
						openBlockKind = "thinking"
						_ = writeNamedSSEEvent(w, "content_block_start", &anthropicThinkingBlockStartEvent{
							Type:  "content_block_start",
							Index: openBlockIdx,
							ContentBlock: anthropicThinkingBlockWire{
								Type: "thinking",
							},
						})
					}
					_ = writeAnthropicThinkingDelta(w, openBlockIdx, *d.Reasoning)
				}

				if d.Content != nil && *d.Content != "" {
					captureStreamXMLCandidate(&xmlBuffer, ch.Index, *d.Content)
					if openBlockKind != "text" {
						closeBlock(openBlockIdx)
						openBlockIdx = nextBlockIdx
						nextBlockIdx++
						openBlockKind = "text"
						_ = writeNamedSSEEvent(w, "content_block_start", &anthropicTextBlockStartEvent{
							Type:  "content_block_start",
							Index: openBlockIdx,
							ContentBlock: anthropicTextBlockWire{
								Type: "text",
							},
						})
					}
					_ = writeAnthropicTextDelta(w, openBlockIdx, *d.Content)
				}

				for _, tc := range d.ToolCalls {
					sawToolUse = true
					if toolBlockIdx == nil {
						toolBlockIdx = make(map[uint16]int, len(d.ToolCalls))
						toolBlockID = make(map[uint16]string, len(d.ToolCalls))
					}
					incomingID := ""
					if tc.ID != nil {
						incomingID = *tc.ID
					}
					idx, exists := toolBlockIdx[tc.Index]
					if !exists || (incomingID != "" && toolBlockID[tc.Index] != "" && incomingID != toolBlockID[tc.Index]) {
						closeBlock(openBlockIdx)
						idx = nextBlockIdx
						nextBlockIdx++
						toolBlockIdx[tc.Index] = idx
						id := incomingID
						if id == "" {
							id = "toolu_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:24]
						}
						toolBlockID[tc.Index] = id
						name := ""
						if tc.Function.Name != nil {
							name = *tc.Function.Name
						}
						openBlockIdx = idx
						openBlockKind = "tool_use"
						_ = writeNamedSSEEvent(w, "content_block_start", &anthropicToolUseBlockStartEvent{
							Type:  "content_block_start",
							Index: idx,
							ContentBlock: anthropicToolUseBlockWire{
								Type: "tool_use",
								ID:   id,
								Name: name,
							},
						})
					}
					if tc.Function.Arguments != "" {
						_ = writeAnthropicInputJSONDelta(w, idx, tc.Function.Arguments)
					}
				}
			}
			flusher.Flush()
		}
	}
}

func writeAnthropicSSE(w io.Writer, event string, payload any) error {
	return writeNamedSSEEvent(w, event, payload)
}

func writeAnthropicTextDelta(w io.Writer, index int, text string) error {
	ev := anthropicDeltaEventPool.Get().(*anthropicBlockDeltaEvent)
	ev.Type = "content_block_delta"
	ev.Index = index
	ev.Delta = anthropicDeltaPayload{Type: "text_delta", Text: text}
	err := writeNamedSSEEvent(w, "content_block_delta", ev)
	*ev = anthropicBlockDeltaEvent{}
	anthropicDeltaEventPool.Put(ev)
	return err
}

func writeAnthropicThinkingDelta(w io.Writer, index int, thinking string) error {
	ev := anthropicDeltaEventPool.Get().(*anthropicBlockDeltaEvent)
	ev.Type = "content_block_delta"
	ev.Index = index
	ev.Delta = anthropicDeltaPayload{Type: "thinking_delta", Thinking: thinking}
	err := writeNamedSSEEvent(w, "content_block_delta", ev)
	*ev = anthropicBlockDeltaEvent{}
	anthropicDeltaEventPool.Put(ev)
	return err
}

func writeAnthropicInputJSONDelta(w io.Writer, index int, partialJSON string) error {
	ev := anthropicDeltaEventPool.Get().(*anthropicBlockDeltaEvent)
	ev.Type = "content_block_delta"
	ev.Index = index
	ev.Delta = anthropicDeltaPayload{Type: "input_json_delta", PartialJSON: partialJSON}
	err := writeNamedSSEEvent(w, "content_block_delta", ev)
	*ev = anthropicBlockDeltaEvent{}
	anthropicDeltaEventPool.Put(ev)
	return err
}

func writeAnthropicBlockStop(w io.Writer, index int) error {
	ev := anthropicBlockStopPool.Get().(*anthropicBlockStopEvent)
	ev.Type = "content_block_stop"
	ev.Index = index
	err := writeNamedSSEEvent(w, "content_block_stop", ev)
	*ev = anthropicBlockStopEvent{}
	anthropicBlockStopPool.Put(ev)
	return err
}

func writeAnthropicSSEError(w io.Writer, errType, message string) error {
	return writeNamedSSEEvent(w, "error", &anthropicErrorEvent{
		Type: "error",
		Error: anthropicErrorDetail{
			Type:    errType,
			Message: message,
		},
	})
}

func anthropicMessageID(providerID string) string {
	switch {
	case strings.HasPrefix(providerID, "msg_"):
		return providerID
	case strings.HasPrefix(providerID, "chatcmpl-"):
		return "msg_" + strings.TrimPrefix(providerID, "chatcmpl-")
	case providerID != "":
		return "msg_" + providerID
	default:
		return "msg_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:24]
	}
}

func anthropicStopReason(finishReason string, hasToolUse bool) string {
	if hasToolUse {
		return "tool_use"
	}
	switch finishReason {
	case "tool_calls", "tool_use", "function_call":
		return "tool_use"
	case "length", "max_tokens":
		return "max_tokens"
	case "stop_sequence":
		return "stop_sequence"
	case "content_filter", "refusal":
		return "refusal"
	case "pause_turn":
		return "pause_turn"
	default:
		return "end_turn"
	}
}

func anthropicUsageStruct(promptTotal, completion, cacheRead, cacheWrite int) anthropicUsageWire {
	uncached := promptTotal - cacheRead - cacheWrite
	if uncached < 0 {
		uncached = 0
	}
	return anthropicUsageWire{
		InputTokens:              uncached,
		OutputTokens:             max(completion, 0),
		CacheCreationInputTokens: max(cacheWrite, 0),
		CacheReadInputTokens:     max(cacheRead, 0),
	}
}

func anthropicUsageMap(promptTotal, completion, cacheRead, cacheWrite int) map[string]int {
	uncached := promptTotal - cacheRead - cacheWrite
	if uncached < 0 {
		uncached = 0
	}
	return map[string]int{
		"input_tokens":                uncached,
		"output_tokens":               max(completion, 0),
		"cache_creation_input_tokens": max(cacheWrite, 0),
		"cache_read_input_tokens":     max(cacheRead, 0),
	}
}

func parseToolInputObject(rawArgs string) map[string]any {
	trimmed := strings.TrimSpace(rawArgs)
	if trimmed == "" || trimmed == "null" {
		return map[string]any{}
	}
	var obj map[string]any
	if err := chatJSON.Unmarshal([]byte(trimmed), &obj); err == nil && obj != nil {
		return obj
	}
	var val any
	if err := chatJSON.Unmarshal([]byte(trimmed), &val); err == nil {
		return map[string]any{"value": val}
	}
	return map[string]any{}
}

func extractAnthropicCachedTokens(cached any) (int, int) {
	m, ok := cached.(map[string]any)
	if !ok {
		return 0, 0
	}
	u, ok := m["usage"].(map[string]int)
	if ok {
		return u["input_tokens"] + u["cache_read_input_tokens"] + u["cache_creation_input_tokens"], u["output_tokens"]
	}
	um, ok := m["usage"].(map[string]any)
	if !ok {
		return 0, 0
	}
	asInt := func(v any) int {
		switch x := v.(type) {
		case int:
			return x
		case int64:
			return int(x)
		case float64:
			return int(x)
		}
		return 0
	}
	return asInt(um["input_tokens"]) + asInt(um["cache_read_input_tokens"]) + asInt(um["cache_creation_input_tokens"]), asInt(um["output_tokens"])
}

func writeAnthropicError(w http.ResponseWriter, status int, errType, message string) {
	writeSonicJSON(w, status, &anthropicErrorEvent{
		Type: "error",
		Error: anthropicErrorDetail{
			Type:    errType,
			Message: message,
		},
	})
}

func anthropicErrorTypeForBifrost(bfErr *schemas.BifrostError) string {
	msg := errMessage(bfErr)
	if isContextLengthRefusal(bfErr, msg) {
		return "invalid_request_error"
	}
	code := http.StatusInternalServerError
	if bfErr != nil && bfErr.StatusCode != nil {
		code = *bfErr.StatusCode
	}
	switch {
	case code == http.StatusBadRequest || code == http.StatusUnprocessableEntity:
		return "invalid_request_error"
	case code == http.StatusUnauthorized:
		return "authentication_error"
	case code == http.StatusForbidden:
		return "permission_error"
	case code == http.StatusNotFound:
		return "not_found_error"
	case code == http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case code == http.StatusTooManyRequests:
		return "rate_limit_error"
	case code == 529 || code == http.StatusServiceUnavailable:
		return "overloaded_error"
	default:
		return "api_error"
	}
}

func writeAnthropicBifrostError(w http.ResponseWriter, bfErr *schemas.BifrostError) {
	msg := errMessage(bfErr)
	if isContextLengthRefusal(bfErr, msg) {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", msg)
		return
	}
	code := http.StatusInternalServerError
	if bfErr != nil && bfErr.StatusCode != nil {
		code = *bfErr.StatusCode
	}
	writeAnthropicError(w, code, anthropicErrorTypeForBifrost(bfErr), msg)
}
