package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/wire"

	"github.com/bytedance/sonic"
	"github.com/google/uuid"
	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/account"
	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/categories"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/globalcost"
	"github.com/tidert/tidert/gateway/internal/messagenorm"
	"github.com/tidert/tidert/gateway/internal/metrics"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/products"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/responsecache"
	"github.com/tidert/tidert/gateway/internal/routehealth"
	"github.com/tidert/tidert/gateway/internal/routing"
	"github.com/tidert/tidert/gateway/internal/traces"
	"github.com/tidert/tidert/gateway/internal/truncation"
	"github.com/tidert/tidert/gateway/internal/usage"
)

type openAIChatRequest struct {
	Model       string              `json:"model"`
	Messages    []openAIChatMessage `json:"messages"`
	Stream      bool                `json:"stream,omitempty"`
	MaxTokens   *int                `json:"max_tokens,omitempty"`
	Temperature *float64            `json:"temperature,omitempty"`
	TopP        *float64            `json:"top_p,omitempty"`
	Tools       []map[string]any    `json:"tools,omitempty"`
	ToolChoice  any                 `json:"tool_choice,omitempty"`
	Stop        []string            `json:"stop,omitempty"`
	// Models is the OpenRouter-compatible client-supplied fallback list.
	// On retriable failures the dispatcher walks this slice in order
	// (after exhausting the primary's gateway_routes) and retries each
	// alternative as a fresh resolve/dispatch. The list is admin-policy
	// filtered just like the primary: a model the user's plan can't
	// reach is skipped, not 403'd. Pass as `"models": [...]` at the
	// request top level.
	Models []string `json:"models,omitempty"`
	// Extra holds every top-level field that is NOT one of the typed
	// knobs above (reasoning_effort, thinking, reasoning, top_k,
	// frequency_penalty, ...). Captured by captureExtraParams from the
	// raw body, fed through the normaliser, then forwarded verbatim to
	// the upstream via Bifrost ExtraParams passthrough. This is what
	// makes the gateway behave like a real provider instead of a fixed
	// whitelist that silently drops unknown params.
	Extra map[string]any `json:"-"`
	// Headers carries HTTP-level normalisation output (e.g. the
	// anthropic-beta extended-thinking header) from the rule chain back
	// to the dispatcher, which merges it into the outgoing request.
	Headers map[string]string `json:"-"`
}

// emptyString backs the defence-in-depth "ensure content" branch
// inside convertMessages. Sharing one string across all requests is
// safe because Bifrost / providers never mutate the value, only
// serialise it. Saves one allocation per request that hits this
// branch (rare; normalisation upstream already handles 99.9% of
// cases).
var emptyString = ""

type openAIChatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
	Name    string `json:"name,omitempty"`
	// Tool-use plumbing. WITHOUT these the gateway silently strips
	// `tool_calls` from the assistant turn and `tool_call_id` from the
	// tool-result turn — the LLM sees no history of the previous call
	// and re-emits the same tool call indefinitely.
	ToolCalls  []map[string]any `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
}

// planBlockInfo carries the why-was-this-blocked details from resolveModel
// out to the request handler so we can surface a precise 403 to the client
// instead of letting Bifrost choke with "no keys found for provider X".
type planBlockInfo struct {
	PlanID   string
	Provider string
	Alias    string
}

type ctxKey int

const routeBlockedByPlanKey ctxKey = 1

type ChatHandler struct {
	Content       ContentSink
	Client        *bifrost.Bifrost
	Recorder      *usage.Recorder
	Credentials   *credentials.Repo
	Models        *models.Repo
	Quota         *quota.Engine
	Plans         *quota.Registry
	Categories    *categories.Store
	ResponseCache *responsecache.Cache
	Health        *routehealth.Store
	GlobalCost    *globalcost.Tracker
	Products      *products.Store
}

type usageAccumulator struct {
	firstAt    time.Time
	finish     string
	output     *generatedText
	prompt     int
	completion int
	cacheRead  int
	cacheWrite int
	servedBy   string
	// reported is the cost the provider reported for the call, 0 when none.
	reported float64
	// inlineCache* are cache counters found in the provider's raw metadata,
	// used when the OpenAI-shaped usage leaves them out.
	inlineCacheRead, inlineCacheWrite int
	// webSearches counts the web searches the provider billed.
	webSearches int
	// estimated is true when the provider reported no usage and the gateway estimated the tokens.
	estimated bool
}

// Completions is the legacy OpenAI text-only completions endpoint. The
// request body has `prompt` instead of `messages`; the response has
// `text` instead of `message.content`. We convert in-place and route
// through ChatCompletions so the full pipeline (plan gate, failover,
// streaming, cost recording) applies unchanged.
//
// Keeps clients built against the 2023-era OpenAI SDK (cURL examples,
// Hugging Face TGI hubs, some langchain.legacy paths) working without
// asking them to migrate to chat/completions.
func (h *ChatHandler) Completions(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "failed to read body: "+err.Error())
		return
	}
	// Decode just enough to map prompt -> messages. Unknown fields fall
	// through to the chat decoder via the rewritten body.
	var legacy struct {
		Model  string          `json:"model"`
		Prompt json.RawMessage `json:"prompt"`
		Suffix string          `json:"suffix,omitempty"`
		Stream bool            `json:"stream,omitempty"`
	}
	if err := json.Unmarshal(body, &legacy); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "decode legacy completions: "+err.Error())
		return
	}
	if legacy.Model == "" {
		writeError(w, http.StatusBadRequest, "missing_field", "model required")
		return
	}
	prompt := ""
	if len(legacy.Prompt) > 0 {
		// Both forms are valid per the OpenAI 2023 spec: a single
		// string or an array of strings. Concatenate the array with
		// newlines so we preserve order without inventing turns.
		var s string
		if err := json.Unmarshal(legacy.Prompt, &s); err == nil {
			prompt = s
		} else {
			var arr []string
			if err := json.Unmarshal(legacy.Prompt, &arr); err == nil {
				prompt = strings.Join(arr, "\n")
			}
		}
	}
	if prompt == "" {
		writeError(w, http.StatusBadRequest, "missing_field", "prompt required (string or [string])")
		return
	}
	// Build a chat-shaped body by stripping legacy keys and adding
	// messages. Keep every other top-level field intact so client
	// passthrough still works (max_tokens, temperature, etc.).
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "rebuild chat body: "+err.Error())
		return
	}
	delete(raw, "prompt")
	delete(raw, "suffix")
	raw["messages"] = []map[string]any{
		{"role": "user", "content": prompt},
	}
	newBody, err := json.Marshal(raw)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "remarshal: "+err.Error())
		return
	}
	r.Body = io.NopCloser(strings.NewReader(string(newBody)))
	r.ContentLength = int64(len(newBody))
	// Wrap the writer so we can transform the chat-shape response
	// back into the legacy completions shape on the way out. Streams
	// (`legacy.Stream`) are forwarded unchanged - clients that ask for
	// completion streams on the legacy endpoint will see chat.completion.chunk
	// frames; they generally treat all SSE shapes as opaque text deltas
	// so this is acceptable, and the alternative (per-chunk reshape) is
	// a maintenance burden for a deprecated wire format.
	if legacy.Stream {
		h.ChatCompletions(w, r)
		return
	}
	rw := &legacyCompletionsResponseRecorder{ResponseWriter: w}
	h.ChatCompletions(rw, r)
	rw.flush(w)
}

// legacyCompletionsResponseRecorder buffers the JSON response from
// ChatCompletions so we can rewrite it into the OpenAI 2023 completions
// shape ({"text": "...", "finish_reason": "..."}). Headers + status are
// passed through verbatim.
type legacyCompletionsResponseRecorder struct {
	http.ResponseWriter
	buf    []byte
	status int
}

func (rw *legacyCompletionsResponseRecorder) WriteHeader(status int) {
	rw.status = status
}

func (rw *legacyCompletionsResponseRecorder) Write(p []byte) (int, error) {
	rw.buf = append(rw.buf, p...)
	return len(p), nil
}

func (rw *legacyCompletionsResponseRecorder) flush(w http.ResponseWriter) {
	status := rw.status
	if status == 0 {
		status = http.StatusOK
	}
	// Non-200: pass the body through unchanged; error shapes are
	// already {"detail": ...} which clients of either endpoint expect.
	if status >= 400 {
		w.WriteHeader(status)
		_, _ = w.Write(rw.buf)
		return
	}
	var chat map[string]any
	if err := json.Unmarshal(rw.buf, &chat); err != nil {
		w.WriteHeader(status)
		_, _ = w.Write(rw.buf)
		return
	}
	out := map[string]any{
		"id":      chat["id"],
		"object":  "text_completion",
		"created": chat["created"],
		"model":   chat["model"],
		"usage":   chat["usage"],
	}
	if fp, ok := chat["system_fingerprint"]; ok {
		out["system_fingerprint"] = fp
	}
	if prov, ok := chat["provider"]; ok {
		out["provider"] = prov
	}
	rawChoices, _ := chat["choices"].([]any)
	choices := make([]map[string]any, 0, len(rawChoices))
	for i, c := range rawChoices {
		obj, ok := c.(map[string]any)
		if !ok {
			continue
		}
		text := ""
		if msg, ok := obj["message"].(map[string]any); ok {
			if s, ok := msg["content"].(string); ok {
				text = s
			}
		}
		choices = append(choices, map[string]any{
			"index":         i,
			"text":          text,
			"logprobs":      nil,
			"finish_reason": obj["finish_reason"],
		})
	}
	out["choices"] = choices
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}

func (h *ChatHandler) ChatCompletions(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "failed to read body: "+err.Error())
		return
	}

	req, err := decodeChatRequest(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "could not parse request: "+err.Error())
		return
	}
	if req.Model == "" {
		writeError(w, http.StatusBadRequest, "missing_field", "model is required")
		return
	}
	if len(req.Messages) == 0 {
		writeError(w, http.StatusBadRequest, "missing_field", "messages must be non-empty")
		return
	}

	// Response cache check BEFORE model/credential resolution: a cache hit
	// has no need for either lookup (and skips any potential DB roundtrip
	// when the TTL caches expire). For identical-body chats this collapses
	// the hot path to: middleware -> cache map.Get -> JSON encode.
	//
	// Cache hits MUST still bump the per-user quota counter and emit a
	// usage event (cached=true). Without this, a user could fire the
	// same prompt 1000 times for the price of 1 — bypassing the
	// per_minute / per_day request limits and producing analytics
	// that under-count traffic by an order of magnitude.
	//
	// We DO NOT bump token counters: tokens were billed on the first
	// call, the cache hit costs us nothing upstream. We bump only the
	// "requests" + "messages" metrics, which rate-limit the request
	// itself, not the spend.
	if h.ResponseCache != nil && !req.Stream {
		uid := userIDFromCtx(r)
		// Include the caller's CURRENT plan_id in the cache key so a plan
		// change (e.g. PUT /admin/quota/plans/{id} with stricter
		// allowed_categories) instantly invalidates cached responses for
		// affected users — they hit a cache miss, run through resolveModel
		// → FilterByCategory → the plan-gate sentinel returns 403. Without
		// this, a user whose plan was just locked can keep accessing
		// models the new plan forbids by re-sending the EXACT same prompt.
		planScope := ""
		if uid != "" && h.Plans != nil {
			if _, planID, perr := h.Plans.ResolveForUser(r.Context(), uid); perr == nil {
				planScope = planID
			}
		}
		var bodyMap map[string]any
		if jerr := json.Unmarshal(body, &bodyMap); jerr == nil {
			scopedUID := uid
			if planScope != "" {
				scopedUID = uid + "#" + planScope
			}
			if key := responsecache.ComputeKey(scopedUID, bodyMap); key != "" {
				if cached, servedBy, ok := h.ResponseCache.GetWithMeta(key); ok {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("X-Runtime-Cache", "hit")
					_ = json.NewEncoder(w).Encode(cached)
					// Extract usage from the cached response so the cache-hit
					// usage_event carries non-zero token counts (lets analytics
					// answer "how much would have been paid without cache?").
					promptTokens, completionTokens := extractUsageTokens(cached)
					h.recordCacheHit(r, req.Model, servedBy, promptTokens, completionTokens)
					return
				}
			}
		}
	}

	provider, model, resolvedModel, ctxOut := h.resolveModel(r, req.Model)
	// Primary model is unknown OR plan-blocked. OpenRouter parity:
	// if the client supplied a `models[]` fallback list, walk it now
	// and dispatch against the first one that resolves cleanly. Lets
	// clients survive a stale primary alias without round-tripping a
	// 400.
	if provider == "" || ctxOut.Value(routeBlockedByPlanKey) != nil {
		if len(req.Models) > 0 {
			for _, alt := range req.Models {
				alt = strings.TrimSpace(alt)
				if alt == "" {
					continue
				}
				altProvider, altModel, altResolved, altCtx := h.resolveModel(r, alt)
				if altProvider == "" || altCtx.Value(routeBlockedByPlanKey) != nil {
					continue
				}
				provider = altProvider
				model = altModel
				resolvedModel = altResolved
				ctxOut = altCtx
				req.Model = alt
				break
			}
		}
	}
	if provider == "" {
		writeError(w, http.StatusBadRequest, "invalid_model",
			fmt.Sprintf("model %q is unknown (no DB alias, no provider prefix)", req.Model))
		return
	}
	// Plan-aware filter wiped every candidate for this provider. Surface
	// a 403 with structured detail instead of dispatching toward Bifrost
	// without a credential (which would yield a misleading 500 "no keys
	// found for provider X").
	if blocked, ok := ctxOut.Value(routeBlockedByPlanKey).(planBlockInfo); ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"detail": map[string]any{
				"code":     "plan_restriction_no_credential",
				"category": "authorization",
				"plan_id":  blocked.PlanID,
				"provider": blocked.Provider,
				"model":    blocked.Alias,
				"message": fmt.Sprintf(
					"Your plan '%s' does not whitelist any credential category for provider '%s'. "+
						"Add a credential of an allowed tier on the Credentials page, "+
						"or extend this plan's allowed_categories to include a tier you own.",
					blocked.PlanID, blocked.Provider,
				),
			},
		})
		return
	}
	// If we fell back to provider/model split (resolvedModel == nil) AND the
	// provider isn't one Bifrost knows about, fail fast with a
	// 404 shape instead of letting the dispatcher hang on an unknown upstream.
	if resolvedModel == nil && !account.IsKnown(string(provider)) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"detail": map[string]any{
				"code":            "model_not_provided_by_tide",
				"category":        "configuration",
				"provider":        string(provider),
				"model":           req.Model,
				"missing_env_key": nil,
				"message": fmt.Sprintf(
					"The model '%s' (provider: %s) is not provided by this gateway. "+
						"To use this app, configure your own credentials for this provider, "+
						"or pick a model from the supported list.",
					req.Model, string(provider),
				),
			},
		})
		return
	}

	// Clamp requested output to the model's real ceiling — the gateway is the
	// source of truth (strict providers 400 on max_tokens > limit).
	if resolvedModel != nil && resolvedModel.MaxOutputTokens > 0 &&
		req.MaxTokens != nil && *req.MaxTokens > resolvedModel.MaxOutputTokens {
		capped := resolvedModel.MaxOutputTokens
		req.MaxTokens = &capped
	}

	if resolvedModel != nil && resolvedModel.MaxContextTokens > 0 && len(req.Messages) > 1 {
		ttMsgs := openAIToTruncationMsgs(req.Messages)
		if !truncation.CanSkipTokenization(ttMsgs, resolvedModel.MaxContextTokens) {
			maxOut := 1024
			if req.MaxTokens != nil {
				maxOut = *req.MaxTokens
			}
			if tokenCount, ok := truncation.CountTokens(model, ttMsgs); ok {
				if overflow, budget := truncation.CheckOverflow(tokenCount, resolvedModel.MaxContextTokens, maxOut); overflow {
					kept, dropped := truncation.HeadDrop(ttMsgs, budget, model)
					if dropped > 0 {
						req.Messages = truncationMsgsToOpenAI(kept)
						log.Info().
							Int("original", len(ttMsgs)).
							Int("kept", len(kept)).
							Int("budget", budget).
							Msg("chat: head-drop truncation")
					}
				}
			}
		}
	}

	// Wire-format normalisation. Runs BEFORE convertMessages so
	// provider quirks are handled while we still own the raw OpenAI
	// shape (easier to mutate maps + nil content than the typed
	// Bifrost schema). Lock-free, sub-µs, every rule observed via
	// Prometheus. See internal/messagenorm/doc.go for the design.
	normalizeRequestForProvider(&req, string(provider), model)

	messages := convertMessages(req.Messages)
	params := buildParams(req)
	sanitizeParamsForModel(params, model)
	// Forward the extra params (client-supplied or rule-injected, e.g.
	// reasoning_effort) to the upstream. They ride in ChatParameters.ExtraParams
	// and Bifrost merges them verbatim into the wire body when the
	// passthrough flag is set on the context below.
	params = attachExtraParams(params, req.Extra)
	// A caller that sends Prompt-Cache: off asks for no cache marker: a one-shot request that nothing will read
	// back (a summary, a title) would only pay to write the cache.
	cacheOff := promptCacheOff(r)
	keepMarkers := account.Default().KeepsCacheMarkers(string(provider)) && (hasWireCacheMarkers(req) || (takesAnthropicMarkers(model) && !cacheOff))
	if keepMarkers && !hasWireCacheMarkers(req) {
		markWireCachePrefix(&req)
	}
	if keepMarkers {
		params = keepWireCacheMarkers(params, req)
	}

	// Prompt caching. OpenAI-family providers cache automatically; the
	// explicit-marker providers (Anthropic, Bedrock, Vertex) only cache
	// what carries a cache_control breakpoint, so mark the stable prefix
	// (system + tools) when the caller didn't already.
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
	// Merge normalisation headers (e.g. anthropic-beta extended-thinking)
	// and enable verbatim ExtraParams passthrough so the params survive
	// Bifrost's provider-specific filtering and reach the upstream body.
	mergeNormalizationHeaders(bfCtx, req.Headers)
	if len(req.Extra) > 0 || keepMarkers {
		bfCtx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
	}

	attr := chatAttribution(r)
	attr.body = body

	started := time.Now()
	if req.Stream {
		h.handleStream(w, r, bfCtx, bfReq, started, resolvedModel, attr)
		return
	}
	h.handleUnary(w, r, bfCtx, bfReq, started, resolvedModel, attr, body, req.Models)
}

func openAIToTruncationMsgs(msgs []openAIChatMessage) []truncation.Message {
	out := make([]truncation.Message, 0, len(msgs))
	for _, m := range msgs {
		tm := truncation.Message{Role: m.Role}
		switch v := m.Content.(type) {
		case string:
			tm.Content = v
		case []any:
			for _, p := range v {
				if obj, ok := p.(map[string]any); ok {
					t, _ := obj["type"].(string)
					txt, _ := obj["text"].(string)
					part := truncation.ContentPart{Type: t, Text: txt}
					if t != "text" {
						part.Raw = obj
					}
					tm.Parts = append(tm.Parts, part)
				}
			}
		}
		// Stash tool-use plumbing on the side so head-drop can give it
		// back unchanged. Truncation only operates on content tokens.
		if len(m.ToolCalls) > 0 || m.ToolCallID != "" || m.Name != "" {
			tm.Extra = map[string]any{}
			if len(m.ToolCalls) > 0 {
				tm.Extra["tool_calls"] = m.ToolCalls
			}
			if m.ToolCallID != "" {
				tm.Extra["tool_call_id"] = m.ToolCallID
			}
			if m.Name != "" {
				tm.Extra["name"] = m.Name
			}
		}
		out = append(out, tm)
	}
	return out
}

func truncationMsgsToOpenAI(msgs []truncation.Message) []openAIChatMessage {
	out := make([]openAIChatMessage, 0, len(msgs))
	for _, m := range msgs {
		om := openAIChatMessage{Role: m.Role}
		if m.Content != "" {
			om.Content = m.Content
		} else if len(m.Parts) > 0 {
			parts := []any{}
			for _, p := range m.Parts {
				if p.Raw != nil {
					parts = append(parts, p.Raw)
					continue
				}
				parts = append(parts, map[string]any{"type": p.Type, "text": p.Text})
			}
			om.Content = parts
		}
		if m.Extra != nil {
			if tcs, ok := m.Extra["tool_calls"].([]map[string]any); ok {
				om.ToolCalls = tcs
			}
			if tcid, ok := m.Extra["tool_call_id"].(string); ok {
				om.ToolCallID = tcid
			}
			if name, ok := m.Extra["name"].(string); ok {
				om.Name = name
			}
		}
		out = append(out, om)
	}
	return out
}

type chatAttr struct {
	RunID, AgentID, AgentRole, AppID, SessionID, EndUser string
	TraceID, ParentSpanID                                string
	ClientVersion, Experiment, Variant                   string
	body                                                 []byte
}

func chatAttribution(r *http.Request) chatAttr {
	attr := chatAttr{
		RunID:         wire.Header(r.Header, "Run-Id"),
		AgentID:       wire.Header(r.Header, "Agent-Id"),
		AgentRole:     wire.Header(r.Header, "Agent-Role"),
		AppID:         wire.Header(r.Header, "App-Id"),
		SessionID:     wire.Header(r.Header, "Session-Id"),
		EndUser:       wire.Header(r.Header, "End-User"),
		ClientVersion: wire.Header(r.Header, "Version"),
		Experiment:    wire.Header(r.Header, "Experiment"),
		Variant:       wire.Header(r.Header, "Variant"),
	}
	attr.TraceID, attr.ParentSpanID = traceParent(r.Header.Get("traceparent"))
	return attr
}

// applyOAuthHeaders adapts the Bifrost context for non-api_key providers
// (claude_code OAuth, generic oauth2, github_copilot): swap the provider's default header (x-api-key
// for Anthropic, Authorization: Bearer for OpenAI-compat) for the OAuth
// access token, and tag the request with the right beta + UA so Anthropic
// (or Copilot) recognises the session.
func applyOAuthHeaders(bfCtx *schemas.BifrostContext, parent context.Context) {
	cred, ok := credentials.FromContext(parent)
	if !ok {
		return
	}
	extras := map[string][]string{}

	switch cred.AuthType {
	case "claude_code":
		token := cred.APIKey
		if token == "" {
			return
		}
		extras["Authorization"] = []string{"Bearer " + token}
		extras["anthropic-beta"] = []string{"oauth-2025-04-20,claude-code-20250219"}
		extras["x-app"] = []string{"cli"}
		extras["User-Agent"] = []string{"claude-cli/1.0.34 (external, cli)"}
		extras["X-Claude-Code-Session-Id"] = []string{uuid.New().String()}
		_ = bfCtx.WithValue(schemas.BifrostContextKeyUserAgent, "claude-cli/1.0.34 (external, cli)")
		_ = bfCtx.WithValue(schemas.BifrostContextKeySkipKeySelection, true)
	case "oauth2", "github_copilot":
		token := cred.APIKey
		if token != "" {
			extras["Authorization"] = []string{"Bearer " + token}
		}
	}

	// Merge provider metadata.dispatch_headers (e.g. Copilot's Editor-Version,
	// Copilot-Integration-Id, User-Agent: GithubCopilot/...). These are
	// resolved from the route/provider DB row by ResolveForProvider.
	for k, v := range cred.DispatchHeader {
		if v == "" {
			continue
		}
		extras[k] = []string{v}
	}

	if len(extras) > 0 {
		_ = bfCtx.WithValue(schemas.BifrostContextKeyExtraHeaders, extras)
	}
}

func (h *ChatHandler) resolveModel(r *http.Request, requestedModel string) (schemas.ModelProvider, string, *models.Model, context.Context) {
	ctx := r.Context()
	if h.Models != nil {
		if m, err := h.Models.Get(ctx, requestedModel); err == nil {
			resolved := m
			if h.Credentials != nil {
				// Load-aware multi-route pick. When the alias resolves to
				// many credentials (same model across 20 providers, say),
				// the picker spreads requests across the least-loaded
				// non-blocked route in the top priority tier. Falls back
				// to single-credential resolve if no routes exist or the
				// picker rejects everything.
				if routes, rerr := h.Credentials.ResolveAllRoutesForAlias(ctx, requestedModel); rerr == nil && len(routes) > 0 {
					// Tier gate: filter out routes whose credential
					// category is not in the caller's plan whitelist.
					// `h.Categories.IsPlanAllowed` is lock-free (sync.Map
					// nested lookup) so the cost stays sub-microsecond
					// even with 50+ candidate routes.
					if h.Categories != nil && h.Plans != nil {
						uid := userIDFromCtx(r)
						if uid != "" {
							if _, planID, perr := h.Plans.ResolveForUser(ctx, uid); perr == nil && planID != "" {
								routes = routing.FilterByCategory(routes, h.Categories, planID)
							}
						}
					}
					if pick, ok := routing.PickBestRoute(routes, h.Health); ok {
						ctx = credentials.WithResolved(ctx, *pick)
						realModel := m.RealModelID
						if pick.RealModelID != "" {
							realModel = pick.RealModelID
						}
						provider := pick.ProviderSlug
						if provider == "" {
							provider = m.ProviderSlug
						}
						return schemas.ModelProvider(provider), realModel, &resolved, ctx
					}
				}
				// Fallback path: no explicit route wired for this alias.
				// Pull ALL active credentials on this provider so we can
				// apply the same per-plan category filter the route-based
				// path uses. Without this, the picker would default to
				// loadDefaultCredentialForProvider (most-recent-active),
				// which silently bypasses the user's plan allowlist.
				if h.Categories != nil && h.Plans != nil {
					if uid := userIDFromCtx(r); uid != "" {
						if _, planID, perr := h.Plans.ResolveForUser(ctx, uid); perr == nil && planID != "" {
							if candidates, lerr := h.Credentials.ListActiveForProvider(ctx, m.ProviderSlug); lerr == nil && len(candidates) > 0 {
								filtered := routing.FilterByCategory(candidates, h.Categories, planID)
								if pick, ok := routing.PickBestRoute(filtered, h.Health); ok {
									ctx = credentials.WithResolved(ctx, *pick)
									realModel := m.RealModelID
									if pick.RealModelID != "" {
										realModel = pick.RealModelID
									}
									return schemas.ModelProvider(m.ProviderSlug), realModel, &resolved, ctx
								}
								// Filter wiped every candidate: signal to the
								// handler so it returns a clean 403 instead of
								// letting Bifrost fail with a confusing 500
								// "no keys found for provider X". The handler
								// at the call site checks for this sentinel.
								// DIAG: dump exactly why each candidate was filtered
								// out (its category + the plan-allow verdict) so we
								// can see the live cache state instead of guessing.
								for _, cnd := range candidates {
									log.Warn().
										Str("alias", requestedModel).
										Str("plan_id", planID).
										Str("cred_id", cnd.CredentialID).
										Str("cred_category", cnd.Category).
										Bool("is_plan_allowed", h.Categories.IsPlanAllowed(planID, cnd.CredentialID)).
										Msg("DIAG candidate filtered")
								}
								log.Warn().
									Str("alias", requestedModel).
									Str("plan_id", planID).
									Str("provider", m.ProviderSlug).
									Int("candidates_before_filter", len(candidates)).
									Msg("no credential matches plan's allowed_categories for this provider")
								ctx = context.WithValue(ctx, routeBlockedByPlanKey, planBlockInfo{
									PlanID:   planID,
									Provider: m.ProviderSlug,
									Alias:    requestedModel,
								})
								return schemas.ModelProvider(m.ProviderSlug), m.RealModelID, &resolved, ctx
							}
						}
					}
				}
				// Legacy fallback: no plan-aware filtering possible
				// (categories/plans store unwired, or anonymous request).
				if cred, cerr := h.Credentials.ResolveForProvider(ctx, requestedModel, m.ProviderSlug); cerr == nil {
					ctx = credentials.WithResolved(ctx, cred)
					realModel := m.RealModelID
					if cred.RealModelID != "" {
						realModel = cred.RealModelID
					}
					return schemas.ModelProvider(m.ProviderSlug), realModel, &resolved, ctx
				} else {
					log.Warn().Err(cerr).Str("alias", requestedModel).Msg("credential resolve failed — falling back to env keys")
				}
			}
			return schemas.ModelProvider(m.ProviderSlug), m.RealModelID, &resolved, ctx
		}
	}
	provider, real := splitProviderModel(requestedModel)
	if provider != "" && h.Credentials != nil {
		if cred, cerr := h.Credentials.ResolveForProvider(ctx, requestedModel, string(provider)); cerr == nil {
			ctx = credentials.WithResolved(ctx, cred)
		}
	}
	return provider, real, nil, ctx
}

func (h *ChatHandler) handleUnary(w http.ResponseWriter, r *http.Request, ctx *schemas.BifrostContext, req *schemas.BifrostChatRequest, started time.Time, resolved *models.Model, attr chatAttr, rawBody []byte, clientFallbacks []string) {
	resp, bfErr, servedBy, attempts, trail := h.dispatch(r, ctx, req, resolved)
	// OpenRouter-style models[] fallback: if the primary dispatch fails
	// with a retriable error AND the client supplied a list of
	// fallback aliases, walk them in order. Each fallback gets a fresh
	// resolveModel pass (so it lands on its own provider+credential)
	// and a fresh dispatch. The first success serves; failures are
	// recorded as separate usage_events so analytics see the cascade.
	if bfErr != nil && len(clientFallbacks) > 0 && isRetriable(bfErr) {
		for _, altAlias := range clientFallbacks {
			altAlias = strings.TrimSpace(altAlias)
			if altAlias == "" {
				continue
			}
			altResp, altErr, altServedBy, altAttempts, altTrail, altResolved, ok := h.tryAlternativeAlias(r, altAlias, rawBody, started)
			if !ok {
				// Resolve failed (plan-blocked, no route, etc.) - skip
				// this candidate, try the next.
				continue
			}
			if altErr == nil {
				resp, bfErr = altResp, nil
				servedBy, attempts, trail = altServedBy, altAttempts, altTrail
				resolved = altResolved
				req = &schemas.BifrostChatRequest{
					Provider: altResp.ExtraFields.Provider,
					Model:    altResolved.RealModelID,
					Input:    req.Input,
					Params:   req.Params,
				}
				break
			}
			if !isRetriable(altErr) {
				bfErr = altErr
				break
			}
			// Retriable failure on the fallback - keep going.
			bfErr = altErr
		}
	}
	if bfErr != nil {
		h.recordError(r, req, started, bfErr, resolved, attr)
		writeBifrostError(w, bfErr)
		return
	}
	if h.Health != nil && servedBy != "" {
		h.Health.MarkSuccess(servedBy)
	}
	h.recordResponseWithTrail(r, req, started, resp, resolved, attr, servedBy, attempts, trail)
	w.Header().Set("Content-Type", "application/json")
	// Failover transparency: every successful unary response carries
	// the provider that ultimately served and how many attempts it
	// took. Clients can self-monitor cascade failures + provider
	// rebalance without hitting /admin endpoints.
	emitFailoverHeaders(w, resp, attempts, trail)
	out := bifrostToLiteLLM(resp)
	// OpenRouter parity: surface the actual provider that served and
	// the computed total cost so SDK consumers can attribute spend per
	// provider without rebuilding the cost table client-side.
	enrichResponseWithProviderAndCost(out, resp, resolved)
	// We can only return the maps to the pool if we're NOT caching them:
	// the cache holds the map by reference, so releasing would corrupt
	// the next cache hit. When caching, the GC reclaims via TTL eviction.
	cached := false
	if h.ResponseCache != nil {
		uid := userIDFromCtx(r)
		// Store with the same plan-scoped key shape as the lookup site
		// so a plan change wipes effective access without rebuilding the
		// cache.
		planScope := ""
		if uid != "" && h.Plans != nil {
			if _, planID, perr := h.Plans.ResolveForUser(r.Context(), uid); perr == nil {
				planScope = planID
			}
		}
		var bodyMap map[string]any
		if jerr := json.Unmarshal(rawBody, &bodyMap); jerr == nil {
			scopedUID := uid
			if planScope != "" {
				scopedUID = uid + "#" + planScope
			}
			if key := responsecache.ComputeKey(scopedUID, bodyMap); key != "" {
				// Preserve the original provider attribution so cache
				// hits show up correctly in usage_events.served_by.
				origServedBy := ""
				if resp != nil && resp.ExtraFields.Provider != "" {
					origServedBy = string(resp.ExtraFields.Provider)
				}
				h.ResponseCache.SetWithMeta(key, out, origServedBy)
				cached = true
			}
		}
	}
	_ = json.NewEncoder(w).Encode(out)
	if !cached {
		releaseLiteLLMResponse(out)
	}
}

// dispatchWithFailover walks priority-ordered routes for the request's model
// alias and retries on retriable upstream errors. The current bfCtx already
// carries a credential resolved by resolveModel (priority-0 / default); if
// that fails with a retriable class, we look up the alternate routes in DB
// and retry in priority order, swapping the credential each time.
//
// Returns: response, error, served_by (credID that succeeded), attempts,
// failover_trail (list of cred IDs we tried before success).
func (h *ChatHandler) dispatchWithFailover(
	r *http.Request,
	ctx *schemas.BifrostContext,
	req *schemas.BifrostChatRequest,
	resolved *models.Model,
) (*schemas.BifrostChatResponse, *schemas.BifrostError, string, int, []string) {
	primaryCredID := ""
	primaryCategory := ""
	if cred, ok := credentials.FromContext(r.Context()); ok {
		primaryCredID = cred.CredentialID
		primaryCategory = cred.Category
	}

	// Inflight tracking MUST be deferred — a panic deep inside the
	// Bifrost dispatch would otherwise leave the counter
	// monotonically increasing for this credential, and the routing
	// picker would route around it forever (until process restart).
	if h.Health != nil && primaryCredID != "" {
		h.Health.IncInflight(primaryCredID)
		defer h.Health.DecInflight(primaryCredID)
	}
	primaryStart := time.Now()
	resp, bfErr := h.Client.ChatCompletionRequest(ctx, req)
	primaryElapsedMs := float64(time.Since(primaryStart).Microseconds()) / 1000.0

	if bfErr == nil {
		if h.Health != nil && primaryCredID != "" {
			h.Health.RecordLatency(primaryCredID, primaryElapsedMs)
		}
		return resp, nil, primaryCredID, 1, nil
	}

	// Mark the primary as failing in the health store so future dispatches
	// route around it for a short cooldown. Use the per-category
	// fail-fast policy so free-tier credentials block on the FIRST
	// 429 instead of waiting for 3 (the default tolerance).
	upstreamStatus := 0
	if bfErr.StatusCode != nil {
		upstreamStatus = *bfErr.StatusCode
	}
	errMsg := errMessageBfChat(bfErr)
	primaryPolicy := h.policyForCategory(primaryCategory)

	// Does this alias have anywhere to fail over to? A model with a SOLE route
	// (the cloud-only norm here: one Cloudflare route per model) has no
	// alternative, so quarantining it on a TRANSIENT error (timeout / network /
	// 429 — e.g. one very large generation that ran past the deadline) only
	// self-sabotages: the next request finds the one route blocked and returns a
	// misleading 403 for the whole cooldown. We resolve the routes once here and
	// reuse the list for the failover walk below.
	var routes []credentials.Resolved
	if h.Credentials != nil && resolved != nil {
		routes, _ = h.Credentials.ResolveAllRoutesForAlias(r.Context(), resolved.Alias)
	}
	hasFailover := len(routes) > 1

	if h.Health != nil && primaryCredID != "" {
		h.markUpstreamFailure(primaryCredID, classifyBfErr(bfErr), errMsg, upstreamStatus, primaryPolicy, hasFailover)
	}

	// Decide whether to attempt failover.
	if !isRetriable(bfErr) || h.Credentials == nil || resolved == nil {
		return nil, bfErr, primaryCredID, 1, nil
	}

	if len(routes) <= 1 {
		return nil, bfErr, primaryCredID, 1, nil
	}

	// Filter alternates by category so we don't cascade into a tier
	// the caller is not entitled to.
	if h.Categories != nil && h.Plans != nil {
		uid := userIDFromCtx(r)
		if uid != "" {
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
	// Max-attempts is the MAX of the primary's category policy. Free
	// tier ships max_attempts=10 by default so cascade is aggressive;
	// pro/enterprise stay conservative.
	maxAttempts := primaryPolicy.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 4
	}

	// Walk the alternates in load-aware order (tier asc, inflight asc,
	// blocked dropped) instead of strict DB priority. This keeps the
	// dispatcher from stampeding the next-priority credential while a
	// less-loaded peer in the same tier sits idle.
	walkOrder := routing.WalkOrder(routes, h.Health)

	for _, altPtr := range walkOrder {
		alt := *altPtr
		if alt.CredentialID == primaryCredID {
			continue
		}
		if attempts >= maxAttempts {
			break
		}

		// Build a fresh context with the alternate credential injected so
		// OAuth headers / extra headers are re-applied via applyOAuthHeaders.
		altCtx := credentials.WithResolved(r.Context(), alt)
		altBf := schemas.NewBifrostContext(altCtx, time.Now().Add(10*time.Minute))
		applyOAuthHeaders(altBf, altCtx)
		if needsRawResponse(alt.ProviderSlug) {
			altBf.SetValue(schemas.BifrostContextKeyAllowPerRequestRawOverride, true)
			altBf.SetValue(schemas.BifrostContextKeySendBackRawResponse, true)
		}

		realModel := req.Model
		if alt.RealModelID != "" {
			realModel = alt.RealModelID
		}
		altReq := *req
		altReq.Provider = schemas.ModelProvider(alt.ProviderSlug)
		altReq.Model = realModel

		// Scope Inc/Dec via a closure so a panic inside Bifrost's
		// dispatch path still triggers Dec on this iteration. A plain
		// `defer` here would queue ALL iterations' Decs to the
		// function exit instead of per-iteration cleanup.
		var resp2 *schemas.BifrostChatResponse
		var bfErr2 *schemas.BifrostError
		altStart := time.Now()
		func() {
			if h.Health != nil {
				h.Health.IncInflight(alt.CredentialID)
				defer h.Health.DecInflight(alt.CredentialID)
			}
			resp2, bfErr2 = h.Client.ChatCompletionRequest(altBf, &altReq)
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
			altPolicy := h.policyForCategory(alt.Category)
			// In the failover loop by definition there are multiple routes, so
			// quarantining a failing alternate is always the right call.
			h.markUpstreamFailure(alt.CredentialID, classifyBfErr(bfErr2), errMessageBfChat(bfErr2), status2, altPolicy, true)
		}
		trail = append(trail, alt.CredentialID)
		bfErr = bfErr2
		if !isRetriable(bfErr2) {
			break
		}
	}
	return nil, bfErr, primaryCredID, attempts, trail
}

// policyForCategory returns the per-category failure policy. Falls
// back to categories.DefaultPolicy (3 fails, 30s cooldown, 3 attempts,
// no race) when the credential has no category or the categories
// store is not wired.
func (h *ChatHandler) policyForCategory(categorySlug string) categories.Policy {
	if h.Categories == nil {
		return categories.DefaultPolicy
	}
	return h.Categories.PolicyForCategorySlug(categorySlug)
}

// markUpstreamFailure routes an upstream failure through the right
// MarkBlocked / MarkFailureWithPolicy path depending on the HTTP
// status. 4xx auth/credit errors are sticky (long cooldown); 429 uses
// the per-category cooldown; 5xx and network errors increment the
// fail counter and only block after `fails_before_block`.
// markUpstreamFailure records (and, for most failures, quarantines) a
// credential that just errored. `hasFailover` says whether the model has an
// alternate route to serve while this one cools down. For a SOLE-route model
// (no alternate), a TRANSIENT failure (timeout / network / 429) must NOT
// quarantine the credential: there is nowhere to route the next request, so a
// block only converts one transient failure into a run of misleading 403s for
// the whole cooldown. Genuine credential-level breakage (401/403 auth, 402
// out-of-credit) still blocks even when sole — retrying immediately would just
// re-hit the same broken state, and the operator needs to see it.
func (h *ChatHandler) markUpstreamFailure(credID, errClass, errMsg string, status int, policy categories.Policy, hasFailover bool) {
	cooldownS := policy.DefaultCooldownS
	if cooldownS <= 0 {
		cooldownS = 30
	}
	switch {
	case status == 401 || status == 403:
		// Auth invalid — credential is broken until rotated. Block
		// for 5 minutes so the dashboard can show the operator without
		// permanent-marking a transient JWKS hiccup.
		h.Health.MarkBlocked(credID, time.Now().Add(5*time.Minute), "auth_invalid_"+errClass)
	case status == 402:
		// Out of credit / billing rejected. Sticky 1h block —
		// unlikely to recover without an admin top-up, but we don't
		// nuke it forever in case the provider auto-resets.
		h.Health.MarkBlocked(credID, time.Now().Add(1*time.Hour), "out_of_credit")
	case status == 429:
		if hasFailover {
			h.Health.MarkBlocked(credID, time.Now().Add(time.Duration(cooldownS)*time.Second), "rate_limit_429")
		}
	case status == 0 || status == 408 || status == 504:
		// Network / timeout / gateway-timeout: the upstream is unreachable
		// or hung. With an alternate route, quarantine IMMEDIATELY so the
		// next request routes around it instead of re-paying the full
		// timeout (the route prober recovers it after the cooldown). With no
		// alternate, do NOT block — see the function doc.
		if hasFailover {
			h.Health.MarkBlocked(credID, time.Now().Add(time.Duration(cooldownS)*time.Second), "upstream_timeout_"+errClass)
		}
	default:
		// 5xx with a real HTTP response — upstream is up but erroring, more
		// likely transient. Count and block only after the policy threshold,
		// and only when there is an alternate route to fall back on.
		if hasFailover {
			h.Health.MarkFailureWithPolicy(credID, errClass, errMsg, status, policy.FailsBeforeBlock, policy.DefaultCooldownS)
		}
	}
}

// isRetriable reports whether a Bifrost upstream error should trigger
// failover to the next priority route. Retriable = transient or capacity
// errors that another credential might serve: 429, 5xx, network failures,
// "unreachable". NOT retriable: 400 (bad request payload — same shape would
// fail on any cred), 401/403 (cred-specific auth issues should propagate
// so the operator sees the real cause).
func isRetriable(bfErr *schemas.BifrostError) bool {
	if bfErr == nil {
		return false
	}
	if bfErr.StatusCode == nil {
		// Network / unreachable / timeout — retry.
		return true
	}
	code := *bfErr.StatusCode
	if code == 429 {
		return true
	}
	if code >= 500 && code < 600 {
		return true
	}
	if code == 408 || code == 425 {
		return true
	}
	return false
}

func classifyBfErr(bfErr *schemas.BifrostError) string {
	if bfErr == nil {
		return ""
	}
	if bfErr.StatusCode == nil {
		return "network"
	}
	code := *bfErr.StatusCode
	switch {
	case code == 401, code == 403:
		return "auth"
	case code == 429:
		return "rate_limit"
	case code == 402:
		return "billing"
	case code >= 500:
		return "upstream_5xx"
	case code >= 400:
		return "bad_request"
	}
	return "unknown"
}

func errMessageBfChat(bfErr *schemas.BifrostError) string {
	if bfErr == nil {
		return ""
	}
	if bfErr.Error != nil && bfErr.Error.Message != "" {
		return bfErr.Error.Message
	}
	return "upstream call failed"
}

func (h *ChatHandler) openStreamWithFailover(r *http.Request, ctx *schemas.BifrostContext, req *schemas.BifrostChatRequest, resolved *models.Model) (chan *schemas.BifrostStreamChunk, *schemas.BifrostError, string) {
	primaryCredID, primaryCategory := "", ""
	if cred, ok := credentials.FromContext(r.Context()); ok {
		primaryCredID, primaryCategory = cred.CredentialID, cred.Category
	}
	stream, bfErr := h.Client.ChatCompletionStreamRequest(ctx, req)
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
		if needsRawResponse(alt.ProviderSlug) {
			altBf.SetValue(schemas.BifrostContextKeyAllowPerRequestRawOverride, true)
			altBf.SetValue(schemas.BifrostContextKeySendBackRawResponse, true)
		}
		altReq := *req
		altReq.Provider = schemas.ModelProvider(alt.ProviderSlug)
		if alt.RealModelID != "" {
			altReq.Model = alt.RealModelID
		}
		altStream, altErr := h.Client.ChatCompletionStreamRequest(altBf, &altReq)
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

func (h *ChatHandler) handleStream(w http.ResponseWriter, r *http.Request, ctx *schemas.BifrostContext, req *schemas.BifrostChatRequest, started time.Time, resolved *models.Model, attr chatAttr) {
	stream, bfErr, servingCredID := h.openStreamWithFailover(r, ctx, req, resolved)
	if bfErr != nil {
		h.recordError(r, req, started, bfErr, resolved, attr)
		writeBifrostError(w, bfErr)
		return
	}

	var generated generatedText
	generated.keep = h.Content != nil && h.Content.ContentEnabled()
	acc := usageAccumulator{output: &generated}

	// xmlBuffer accumulates the assistant's content across stream
	// chunks. When the stream terminates we scan it for `<tool_call>`
	// blocks (MiMo / Qwen / GLM-coding dialect) and emit a corrective
	// chunk with structured tool_calls + finish_reason="tool_calls" so
	// OpenAI-shaped clients receive the right signal even though the
	// raw text already streamed past. Index by choice index to support
	// multi-choice streams.
	xmlBuffer := map[int]*strings.Builder{}
	streamID := ""
	xmlLastModel := ""

	// finishReasonSeen tracks whether the upstream model has emitted a
	// terminal choice (stop / length / tool_calls / content_filter).
	// If the stream channel closes WITHOUT any chunk carrying a
	// finish_reason, the upstream connection dropped mid-response and
	// the client is about to receive a truncated answer with no signal.
	// We want to surface that explicitly instead of pretending the
	// response completed normally.
	finishReasonSeen := false

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "stream_unsupported", "response writer does not support flush")
		return
	}

	// Extract the credential that served this stream so we can mark
	// it failed on truncation — the picker routes around it on
	// subsequent requests until the route prober brings it back.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Connection", "keep-alive")
	// Surface provider attribution even on streams. attempts=1 + trail
	// empty because the simple stream path runs on the primary
	// credential only; if you want full mid-stream failover, the unary
	// path covers it.
	if servingCredID != "" {
		w.Header().Set("X-Runtime-Served-By", servingCredID)
		w.Header().Set("X-Runtime-Attempts", "1")
	}
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	notify := r.Context().Done()
	for {
		select {
		case <-notify:
			log.Debug().Msg("client disconnected mid-stream")
			fillMissingUsage(&acc, req, &generated)
			h.recordStream(r, req, started, acc, "client_disconnect", resolved, attr, nil)
			return
		case chunk, ok := <-stream:
			if !ok {
				if !finishReasonSeen {
					// Upstream closed without sending a terminal
					// finish_reason — the response is TRUNCATED. Tell
					// the client explicitly so it can decide whether
					// to retry, show "interrupted", or fall back to
					// content already streamed.
					_ = writeSSEEvent(w, map[string]any{
						"error": map[string]any{
							"message":  "upstream connection closed before completion",
							"type":     "upstream_truncated",
							"category": "network",
						},
					})
					if h.Health != nil && servingCredID != "" {
						h.Health.MarkFailure(
							servingCredID,
							"stream_truncated",
							"stream channel closed without finish_reason",
							0,
						)
					}
					log.Warn().
						Str("cred", servingCredID).
						Str("model", req.Model).
						Msg("stream truncated: upstream closed without finish_reason")
					metrics.StreamTruncatedTotal.WithLabelValues(string(req.Provider), req.Model).Inc()
					_ = writeSSELiteral(w, "[DONE]")
					flusher.Flush()
					fillMissingUsage(&acc, req, &generated)
					h.recordStream(r, req, started, acc, "stream_truncated", resolved, attr, nil)
					return
				}
				// Before the [DONE] sentinel, check if the accumulated
				// content carried XML tool calls (MiMo / Qwen / GLM-
				// coding) and emit a corrective synthetic chunk so
				// OpenAI clients see structured tool_calls + the right
				// finish_reason.
				emitXMLToolCallsCorrection(w, flusher, xmlBuffer, streamID, xmlLastModel)
				_ = writeSSELiteral(w, "[DONE]")
				flusher.Flush()
				fillMissingUsage(&acc, req, &generated)
				h.recordStream(r, req, started, acc, "", resolved, attr, nil)
				return
			}
			if chunk == nil {
				continue
			}
			if chunk.BifrostError != nil {
				_ = writeSSEEvent(w, map[string]any{
					"error": map[string]any{
						"message": errMessage(chunk.BifrostError),
						"type":    "upstream_error",
					},
				})
				_ = writeSSELiteral(w, "[DONE]")
				flusher.Flush()
				fillMissingUsage(&acc, req, &generated)
				h.recordStream(r, req, started, acc, "upstream_error", resolved, attr, chunk.BifrostError)
				return
			}
			// Track the terminal marker BEFORE forwarding so the early
			// exit on next iteration knows we ended cleanly.
			if !finishReasonSeen && hasFinishReason(chunk) {
				finishReasonSeen = true
			}
			accumulateUsage(&acc, chunk)
			noteStreamProgress(&acc, chunk)
			generated.add(chunk)
			// Capture content for end-of-stream XML tool-call detection
			// + remember the last chunk id/model so the corrective
			// chunk shares them.
			if chunk != nil && chunk.BifrostChatResponse != nil {
				if chunk.BifrostChatResponse.Model != "" {
					xmlLastModel = chunk.BifrostChatResponse.Model
				}
				for _, ch := range chunk.BifrostChatResponse.Choices {
					if ch.ChatStreamResponseChoice == nil || ch.ChatStreamResponseChoice.Delta == nil {
						continue
					}
					d := ch.ChatStreamResponseChoice.Delta
					if d.Content == nil || *d.Content == "" {
						continue
					}
					buf, ok := xmlBuffer[ch.Index]
					if !ok {
						buf = &strings.Builder{}
						xmlBuffer[ch.Index] = buf
					}
					buf.WriteString(*d.Content)
				}
			}
			if streamID == "" {
				streamID = streamResponseID(chunk)
			}
			if err := writeSSEEvent(w, bifrostStreamChunkToLiteLLM(chunk, streamID)); err != nil {
				log.Warn().Err(err).Msg("failed to write stream chunk")
				continue
			}
			flusher.Flush()
		}
	}
}

// hasFinishReason reports whether any choice in this stream chunk
// carries a terminal finish_reason. Bifrost only sets it on the LAST
// content frame for that choice; everything before is nil.
func hasFinishReason(chunk *schemas.BifrostStreamChunk) bool {
	if chunk == nil || chunk.BifrostChatResponse == nil {
		return false
	}
	for _, ch := range chunk.BifrostChatResponse.Choices {
		if ch.FinishReason != nil && *ch.FinishReason != "" {
			return true
		}
	}
	return false
}

var rawCacheTokenExtractors = map[string]func([]byte) (int, int, bool){
	"deepseek": extractPromptCacheHitTokens,
	"zhipu":    extractPromptCacheHitTokens,
	"zai":      extractPromptCacheHitTokens,
	"glm":      extractPromptCacheHitTokens,
	"moonshot": extractPromptCacheHitTokens,
	"kimi":     extractPromptCacheHitTokens,
	"xiaomi":   extractPromptCacheHitTokens,
	"mimo":     extractPromptCacheHitTokens,
	"yi":       extractPromptCacheHitTokens,
	"01ai":     extractPromptCacheHitTokens,
}

func needsRawResponseCapture(providerSlug string) bool {
	_, ok := rawCacheTokenExtractors[providerSlug]
	return ok
}

func extractPromptCacheHitTokens(raw []byte) (int, int, bool) {
	var body struct {
		Usage struct {
			PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &body); err != nil || body.Usage.PromptCacheHitTokens <= 0 {
		return 0, 0, false
	}
	return body.Usage.PromptCacheHitTokens, 0, true
}

func rawResponseBytes(raw any) []byte {
	switch v := raw.(type) {
	case json.RawMessage:
		return []byte(v)
	case []byte:
		return v
	case string:
		return []byte(v)
	}
	return nil
}

func fallbackCacheTokensFromRaw(providerSlug string, extra schemas.BifrostResponseExtraFields) (int, int, bool) {
	extractor, ok := rawCacheTokenExtractors[providerSlug]
	if !ok {
		return 0, 0, false
	}
	raw := rawResponseBytes(extra.RawResponse)
	if len(raw) == 0 {
		return 0, 0, false
	}
	return extractor(raw)
}

func accumulateUsage(acc *usageAccumulator, chunk *schemas.BifrostStreamChunk) {
	if chunk == nil || chunk.BifrostChatResponse == nil {
		return
	}
	if c := reportedCost(chunk.BifrostChatResponse.Usage, chunk.BifrostChatResponse.ExtraFields); c > 0 {
		acc.reported = c
	}
	if r, w := inlineCacheTokens(rawResponseBytes(chunk.BifrostChatResponse.ExtraFields.RawResponse)); w > 0 || r > 0 {
		acc.inlineCacheRead, acc.inlineCacheWrite = max(acc.inlineCacheRead, r), max(acc.inlineCacheWrite, w)
	}
	if u := chunk.BifrostChatResponse.Usage; u != nil {
		acc.webSearches = max(acc.webSearches, webSearchesIn(u))
		if u.PromptTokens > 0 {
			acc.prompt = u.PromptTokens
		}
		if u.CompletionTokens > 0 {
			acc.completion = u.CompletionTokens
		}
		if u.PromptTokensDetails != nil {
			if u.PromptTokensDetails.CachedReadTokens > 0 {
				acc.cacheRead = u.PromptTokensDetails.CachedReadTokens
			}
			if u.PromptTokensDetails.CachedWriteTokens > 0 {
				acc.cacheWrite = u.PromptTokensDetails.CachedWriteTokens
			}
		}
		if acc.cacheRead == 0 && acc.cacheWrite == 0 {
			provider := string(chunk.BifrostChatResponse.ExtraFields.Provider)
			if r, w, ok := fallbackCacheTokensFromRaw(provider, chunk.BifrostChatResponse.ExtraFields); ok {
				acc.cacheRead = r
				acc.cacheWrite = w
			}
		}
	}
}

func (h *ChatHandler) recordResponse(r *http.Request, req *schemas.BifrostChatRequest, started time.Time, resp *schemas.BifrostChatResponse, m *models.Model, attr chatAttr) {
	h.recordResponseWithTrail(r, req, started, resp, m, attr, "", 1, nil)
}

// recordResponseWithTrail is the failover-aware variant: it records which
// credential served the request, how many attempts were needed, and the
// list of credentials that were tried-and-failed before the success.
func (h *ChatHandler) recordResponseWithTrail(
	r *http.Request,
	req *schemas.BifrostChatRequest,
	started time.Time,
	resp *schemas.BifrostChatResponse,
	m *models.Model,
	attr chatAttr,
	servedCredID string,
	attempts int,
	failoverTrail []string,
) {
	if h.Recorder == nil || resp == nil {
		return
	}
	uid := userIDFromCtx(r)
	if uid == "" {
		return
	}
	event := buildEvent(uid, req, started, "")
	attachAttribution(&event, attr)
	attachAPIKeyID(&event, r)
	for _, ch := range resp.Choices {
		if ch.FinishReason != nil && *ch.FinishReason != "" {
			event.FinishReason = *ch.FinishReason
			break
		}
	}
	if u := resp.Usage; u != nil {
		event.PromptTokens = u.PromptTokens
		event.CompletionTokens = u.CompletionTokens
		event.WebSearches = webSearchesIn(u)
		if u.PromptTokensDetails != nil {
			event.CacheReadTokens = u.PromptTokensDetails.CachedReadTokens
			event.CacheWriteTokens = u.PromptTokensDetails.CachedWriteTokens
		}
		if event.CacheReadTokens == 0 && event.CacheWriteTokens == 0 {
			provider := string(resp.ExtraFields.Provider)
			if r, w, ok := fallbackCacheTokensFromRaw(provider, resp.ExtraFields); ok {
				event.CacheReadTokens = r
				event.CacheWriteTokens = w
			}
		}
		if event.CacheWriteTokens == 0 {
			if r, w := inlineCacheTokens(rawResponseBytes(resp.ExtraFields.RawResponse)); w > 0 {
				event.CacheWriteTokens = w
				event.CacheReadTokens = max(event.CacheReadTokens, r)
			}
		}
	}
	if resp.ExtraFields.Provider != "" {
		event.ServedBy = string(resp.ExtraFields.Provider)
	}
	if attempts > 0 {
		event.Attempts = attempts
	}
	if len(failoverTrail) > 0 {
		event.FailoverTrail = failoverTrail
	}
	if event.PromptTokens == 0 && event.CompletionTokens == 0 {
		event.PromptTokens = promptTokens(req)
		event.CompletionTokens = truncation.TextTokens(req.Model, choicesText(resp.Choices))
		event.UsageSource = db.UsageEstimated
	}
	event.EffectiveTokensTotal = event.PromptTokens + event.CompletionTokens
	attachCost(&event, m, reportedCost(resp.Usage, resp.ExtraFields))
	h.offerContent(&event, started, attr, resp.Choices)
	h.Recorder.Record(event)
	h.incrementQuota(r, event, m)
	if h.GlobalCost != nil && event.UpstreamCostUSD > 0 {
		h.GlobalCost.Record(event.UpstreamCostUSD)
	}
	emitChatMetrics(event, "ok")
}

func attachAttribution(e *db.UsageEvent, attr chatAttr) {
	if attr.RunID != "" {
		v := attr.RunID
		e.RunID = &v
	}
	if attr.AgentID != "" {
		v := attr.AgentID
		e.AgentID = &v
	}
	if attr.AgentRole != "" {
		v := attr.AgentRole
		e.AgentRole = &v
	}
	if attr.AppID != "" {
		v := attr.AppID
		e.AppID = &v
	}
	if attr.SessionID != "" {
		v := attr.SessionID
		e.ExternalSID = &v
	}
	if attr.ClientVersion != "" {
		v := attr.ClientVersion
		e.ClientVersion = &v
	}
	if attr.Experiment != "" {
		v := attr.Experiment
		e.Experiment = &v
		if attr.Variant != "" {
			w := attr.Variant
			e.Variant = &w
		}
	}
	if attr.TraceID != "" {
		t, p := attr.TraceID, attr.ParentSpanID
		e.TraceID, e.ParentSpanID = &t, &p
	}
	if attr.EndUser != "" && quota.IsProjectIdentity(e.UserID) {
		v := attr.EndUser
		if len(v) > 128 {
			v = v[:128]
		}
		e.EndUser = &v
	}
}

func (h *ChatHandler) recordStream(r *http.Request, req *schemas.BifrostChatRequest, started time.Time, acc usageAccumulator, errClass string, m *models.Model, attr chatAttr, bfErr *schemas.BifrostError) {
	if h.Recorder == nil {
		return
	}
	uid := userIDFromCtx(r)
	if uid == "" {
		return
	}
	event := buildEvent(uid, req, started, errClass)
	attachAttribution(&event, attr)
	attachAPIKeyID(&event, r)
	enrichEventError(&event, bfErr)
	event.PromptTokens = acc.prompt
	event.CompletionTokens = acc.completion
	event.CacheReadTokens = acc.cacheRead
	event.CacheWriteTokens = acc.cacheWrite
	event.WebSearches = acc.webSearches
	if event.CacheWriteTokens == 0 && acc.inlineCacheWrite > 0 {
		event.CacheWriteTokens = acc.inlineCacheWrite
		event.CacheReadTokens = max(event.CacheReadTokens, acc.inlineCacheRead)
	}
	event.EffectiveTokensTotal = acc.prompt + acc.completion
	if acc.estimated {
		event.UsageSource = db.UsageEstimated
	}
	event.FinishReason = acc.finish
	if !acc.firstAt.IsZero() {
		event.FirstTokenMS = acc.firstAt.Sub(started).Milliseconds()
	}
	if acc.servedBy != "" {
		event.ServedBy = acc.servedBy
	}
	attachCost(&event, m, acc.reported)
	if acc.output != nil {
		h.offerContent(&event, started, attr, acc.output.choicesOf())
	}
	h.Recorder.Record(event)
	if errClass == "" || event.PromptTokens+event.CompletionTokens > 0 {
		h.incrementQuota(r, event, m)
		if h.GlobalCost != nil && event.UpstreamCostUSD > 0 {
			h.GlobalCost.Record(event.UpstreamCostUSD)
		}
	}
	if errClass == "" {
		emitChatMetrics(event, "ok_stream")
	} else {
		emitChatMetrics(event, errClass)
	}
}

func (h *ChatHandler) recordError(r *http.Request, req *schemas.BifrostChatRequest, started time.Time, bfErr *schemas.BifrostError, m *models.Model, attr chatAttr) {
	if h.Recorder == nil {
		return
	}
	uid := userIDFromCtx(r)
	if uid == "" {
		return
	}
	errClass := "upstream_error"
	if bfErr != nil && bfErr.IsBifrostError {
		errClass = "gateway_error"
	}
	event := buildEvent(uid, req, started, errClass)
	attachAttribution(&event, attr)
	attachAPIKeyID(&event, r)
	attachCost(&event, m, 0)
	enrichEventError(&event, bfErr)
	h.Recorder.Record(event)
	emitChatMetrics(event, errClass)
}

func emitChatMetrics(e db.UsageEvent, status string) {
	metrics.ChatRequestsTotal.WithLabelValues(e.Provider, e.Model, status).Inc()
	if e.PromptTokens > 0 {
		metrics.ChatTokensTotal.WithLabelValues(e.Provider, e.Model, "prompt").Add(float64(e.PromptTokens))
	}
	if e.CompletionTokens > 0 {
		metrics.ChatTokensTotal.WithLabelValues(e.Provider, e.Model, "completion").Add(float64(e.CompletionTokens))
	}
}

// tryAlternativeAlias re-runs the resolve+dispatch pipeline for a
// client-supplied fallback alias (from the request's `models[]`
// array). Returns (response, err, served_by, attempts, trail,
// resolved, true) on a clean attempt - even if dispatch errored, the
// boolean is true so the caller can decide retriability. False means
// the alias itself wasn't routable (no plan access, no models row,
// etc.) and the caller should skip to the next candidate.
func (h *ChatHandler) tryAlternativeAlias(r *http.Request, alias string, rawBody []byte, started time.Time) (
	*schemas.BifrostChatResponse,
	*schemas.BifrostError,
	string,
	int,
	[]string,
	*models.Model,
	bool,
) {
	provider, realModel, resolved, ctxOut := h.resolveModel(r, alias)
	if resolved == nil {
		return nil, nil, "", 0, nil, nil, false
	}
	// Plan gate sentinel: resolveModel stashed a planBlockInfo if the
	// alias was knocked out by FilterByCategory. We treat that as
	// "skip" rather than "fail" so the next fallback gets a shot.
	if v := ctxOut.Value(routeBlockedByPlanKey); v != nil {
		return nil, nil, "", 0, nil, nil, false
	}

	// Rebuild a minimal openAIChatRequest from the raw body so we can
	// recompute messages + params for the new provider. This is the
	// same shape used by the top-level handler — re-parsing the body
	// is the simplest way to apply provider-specific normalisation
	// without dragging the original `req` from upstairs.
	var altReq openAIChatRequest
	if err := json.Unmarshal(rawBody, &altReq); err != nil {
		return nil, nil, "", 0, nil, nil, false
	}
	altReq.Model = alias
	captureExtraParams(&altReq, rawBody)
	normalizeRequestForProvider(&altReq, string(provider), realModel)

	messages := convertMessages(altReq.Messages)
	params := buildParams(altReq)
	sanitizeParamsForModel(params, realModel)
	params = attachExtraParams(params, altReq.Extra)
	if !promptCacheOff(r) {
		enablePromptCaching(provider, messages, params)
	}
	bfReq := &schemas.BifrostChatRequest{
		Provider: provider,
		Model:    realModel,
		Input:    messages,
		Params:   params,
	}
	bfCtx := schemas.NewBifrostContext(ctxOut, time.Now().Add(10*time.Minute))
	defer bfCtx.Cancel()
	applyOAuthHeaders(bfCtx, ctxOut)
	mergeNormalizationHeaders(bfCtx, altReq.Headers)
	if len(altReq.Extra) > 0 {
		bfCtx.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
	}
	if needsRawResponse(string(provider)) {
		bfCtx.SetValue(schemas.BifrostContextKeyAllowPerRequestRawOverride, true)
		bfCtx.SetValue(schemas.BifrostContextKeySendBackRawResponse, true)
	}
	_ = started // attempts measured by dispatchWithFailover internally
	resp, bfErr, servedBy, attempts, trail := h.dispatch(r, bfCtx, bfReq, resolved)
	return resp, bfErr, servedBy, attempts, trail, resolved, true
}

func attachCost(e *db.UsageEvent, m *models.Model, reported float64) {
	if m == nil && reported <= 0 {
		return
	}
	if m != nil && e.CacheReadTokens == 0 && e.CacheWriteTokens == 0 && (m.CostPer1KCacheRead > 0 || m.CostPer1KCacheWrite > 0) && e.PromptTokens > 0 {
		metrics.CacheDiscountMissing.WithLabelValues(string(m.ProviderSlug), m.Alias).Inc()
	}
	provider := e.Provider
	var c models.Charge
	if m != nil {
		provider = string(m.ProviderSlug)
		c = m.ChargeFor(models.Usage{PromptTokens: e.PromptTokens, CompletionTokens: e.CompletionTokens, CacheReadTokens: e.CacheReadTokens, CacheWriteTokens: e.CacheWriteTokens, AudioSeconds: e.AudioSeconds, WebSearches: e.WebSearches}, reported)
	} else {
		c = models.Charge{Upstream: reported, Billed: reported, Source: "provider"}
	}
	e.CostBreakdown = map[string]any{provider: map[string]any{
		"total_usd": c.Billed, "upstream_usd": c.Upstream, "list_price_usd": c.ListPrice,
		"markup_percent": c.MarkupPercent, "source": c.Source, "web_searches": e.WebSearches,
	}}
	e.TotalCostUSD = c.Billed
	e.UpstreamCostUSD = c.Upstream
	// Record the user-facing alias (e.g. "anthropic/claude-haiku-4-5") rather
	// than the upstream real_model_id so analytics group by what the user sees.
	if m != nil && m.Alias != "" {
		e.Model = m.Alias
	}
}

// enrichResponseWithProviderAndCost adds OpenRouter-compatible fields
// to a successful LiteLLM-shape chat response:
//   - `provider`: top-level string with the actual upstream provider slug
//   - `usage.total_cost`: USD cost the gateway computed for this request
//
// Both are silent no-ops when the input doesn't have the expected shape
// (cached responses or non-map types) so they never break clients.
func enrichResponseWithProviderAndCost(out map[string]any, resp *schemas.BifrostChatResponse, m *models.Model) {
	if out == nil {
		return
	}
	if resp != nil && resp.ExtraFields.Provider != "" {
		out["provider"] = string(resp.ExtraFields.Provider)
	}
	if m == nil || resp == nil || resp.Usage == nil {
		return
	}
	u := resp.Usage
	var cacheRead, cacheWrite int
	if u.PromptTokensDetails != nil {
		cacheRead = u.PromptTokensDetails.CachedReadTokens
		cacheWrite = u.PromptTokensDetails.CachedWriteTokens
	}
	if cacheRead == 0 && cacheWrite == 0 {
		provider := string(resp.ExtraFields.Provider)
		if r, w, ok := fallbackCacheTokensFromRaw(provider, resp.ExtraFields); ok {
			cacheRead, cacheWrite = r, w
		}
	}
	cost := m.ChargeFor(models.Usage{PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens, CacheReadTokens: cacheRead, CacheWriteTokens: cacheWrite, WebSearches: webSearchesIn(u)}, reportedCost(u, resp.ExtraFields)).Billed
	if usage, ok := out["usage"].(map[string]any); ok {
		usage["total_cost"] = cost
	}
}

// emitFailoverHeaders writes X-Runtime-{Served-By,Attempts,Failover-Trail}
// for unary responses. Lets clients tell at a glance whether a 200
// came from the primary route or a fallback, and which providers were
// tried — all without rebuilding the data from the admin/usage event
// store.
func emitFailoverHeaders(w http.ResponseWriter, resp *schemas.BifrostChatResponse, attempts int, trail []string) {
	if resp != nil && resp.ExtraFields.Provider != "" {
		w.Header().Set("X-Runtime-Provider", string(resp.ExtraFields.Provider))
	}
	if attempts > 0 {
		w.Header().Set("X-Runtime-Attempts", fmt.Sprintf("%d", attempts))
	}
	if len(trail) > 0 {
		// Comma-joined credential IDs (UUIDs). Caller can parse without
		// JSON decoding.
		w.Header().Set("X-Runtime-Failover-Trail", strings.Join(trail, ","))
	}
}

// recordCacheHit fires the minimal-bookkeeping side effects that
// otherwise only happen on a real dispatch: bump the per-user
// request-count quota (so cache hits still count against
// requests/per_minute), emit a usage_event tagged cached=true, and
// increment the Prometheus chat counter under a "cache_hit" status
// so dashboards can distinguish cached from dispatched.
//
// We deliberately DO NOT bump token/cost counters — those were paid
// for on the first call. Bumping them again would double-bill the
// user.
func (h *ChatHandler) recordCacheHit(r *http.Request, modelAlias string, servedBy string, promptTokens, completionTokens int) {
	uid := userIDFromCtx(r)
	if uid == "" {
		return
	}
	// 1. Quota counters (requests + messages only — tokens were billed
	//    on the original call). We do not double-bill the user but we
	//    DO record the equivalent-tokens-if-uncached on the usage_event
	//    so analytics aren't blind to cache savings.
	if h.Quota != nil {
		h.Quota.Record(h.Quota.BillingIdentity(uid), []quota.Increment{
			{Metric: "requests", Delta: 1},
			{Metric: "messages", Delta: 1},
		})
	}
	// 2. Usage event for analytics. cached=true + tokens > 0 lets
	//    /admin/usage/* queries answer "how many tokens would have
	//    been paid for if this cache hadn't existed?". servedBy
	//    preserves the original provider attribution.
	if h.Recorder != nil {
		ev := db.UsageEvent{
			UserID:           uid,
			Model:            modelAlias,
			Kind:             "completion",
			LatencyMS:        0,
			CacheHit:         true,
			ServedBy:         servedBy,
			PromptTokens:     promptTokens,
			CompletionTokens: completionTokens,
		}
		attachAttribution(&ev, chatAttribution(r))
		attachAPIKeyID(&ev, r)
		h.Recorder.Record(ev)
	}
	// 3. Prometheus visibility — separate "cache_hit" status so the
	//    grafana chat-rate panel can split dispatched vs served.
	metrics.ChatRequestsTotal.WithLabelValues("", modelAlias, "cache_hit").Inc()
}

// extractUsageTokens pulls prompt_tokens + completion_tokens from a
// cached LiteLLM-shaped response (any). Returns zeros if either field
// is missing or unparseable. Used to populate cache-hit usage events
// with the "would-have-been-paid" token counts.
func extractUsageTokens(cached any) (int, int) {
	if cached == nil {
		return 0, 0
	}
	m, ok := cached.(map[string]any)
	if !ok {
		return 0, 0
	}
	usage, ok := m["usage"].(map[string]any)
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
	return asInt(usage["prompt_tokens"]), asInt(usage["completion_tokens"])
}

func (h *ChatHandler) incrementQuota(r *http.Request, e db.UsageEvent, m *models.Model) {
	if sub, ok := products.FromContext(r.Context()); ok {
		if e.TotalCostUSD > 0 {
			h.Products.Record(sub, e.TotalCostUSD)
		}
		return
	}
	if h.Quota == nil || e.UserID == "" {
		return
	}
	billTo := h.Quota.BillingIdentity(e.UserID) // a project in test mode bills its creator
	incs := []quota.Increment{
		{Metric: "requests", Delta: 1},
	}
	if e.PromptTokens > 0 || e.CompletionTokens > 0 || e.CacheReadTokens > 0 || e.CacheWriteTokens > 0 {
		totalInput := e.PromptTokens
		incs = append(incs,
			quota.Increment{Metric: "tokens_input", Delta: float64(totalInput)},
			quota.Increment{Metric: "tokens_output", Delta: float64(e.CompletionTokens)},
			quota.Increment{Metric: "tokens_total", Delta: float64(totalInput + e.CompletionTokens)},
		)
		if e.CacheReadTokens > 0 {
			incs = append(incs, quota.Increment{Metric: "tokens_cache_read", Delta: float64(e.CacheReadTokens)})
		}
		if e.CacheWriteTokens > 0 {
			incs = append(incs, quota.Increment{Metric: "tokens_cache_write", Delta: float64(e.CacheWriteTokens)})
		}
	}
	overage := quota.IsOverageMode(r.Context())
	if cost := e.TotalCostUSD; cost > 0 {
		incs = append(incs, quota.Increment{Metric: "cost_usd", Delta: cost})
		// Served past the plan limit on the USD wallet: drain it by this
		// request's real cost (RAM now, DB async).
		if overage {
			h.Quota.ChargeOverage(billTo, cost)
		}
	}
	// In overage mode the USD wallet pays for this request, so the plan cycle
	// the user is entitled to (day/week/month/cycle counters) MUST stay
	// untouched — otherwise extra usage would eat into it and block the user
	// early. Debit the wallet only (above) and skip the plan counters entirely.
	// The counters were already at their limit when overage began, so the block
	// reasserts the moment the wallet empties. Real usage is still recorded in
	// gateway_usage_events for billing/analytics — that path is separate.
	if overage {
		return
	}
	h.Quota.Record(billTo, incs)
}

func buildEvent(userID string, req *schemas.BifrostChatRequest, started time.Time, errClass string) db.UsageEvent {
	e := db.UsageEvent{
		UserID:    userID,
		Provider:  string(req.Provider),
		Model:     req.Model,
		Kind:      "completion",
		LatencyMS: time.Since(started).Milliseconds(),
		ServedBy:  string(req.Provider),
		Attempts:  1,
	}
	if errClass != "" {
		e.ErrorClass = &errClass
	}
	if p := req.Params; p != nil {
		e.Temperature = p.Temperature
		if p.MaxCompletionTokens != nil {
			e.MaxTokens = *p.MaxCompletionTokens
		}
		e.ToolsOffered = len(p.Tools)
	}
	return e
}

// enrichEventError fills the fine-grained error fields (error_code,
// upstream_status, error_detail) from a BifrostError so a failed request records
// WHY it failed, not just the coarse error_class. All values are already computed
// on the failure path; this only persists them. No-op when bfErr is nil.
func enrichEventError(e *db.UsageEvent, bfErr *schemas.BifrostError) {
	if e == nil || bfErr == nil {
		return
	}
	if code := classifyBfErr(bfErr); code != "" {
		e.ErrorCode = &code
	}
	if bfErr.StatusCode != nil {
		s := *bfErr.StatusCode
		e.UpstreamStatus = &s
	}
	msg := errMessageBfChat(bfErr)
	// When bifrost only produced its generic placeholder ("provider API
	// error (status N)") it means it couldn't map the upstream body to the
	// OpenAI {"error":{"message"}} shape - which is exactly what Cloudflare
	// Workers AI does. Bifrost still stashes the raw body in
	// ExtraFields.RawResponse, so fall back to it: error_detail must say WHY.
	if isGenericProviderErr(msg) {
		if raw := rawProviderErrBody(bfErr); raw != "" {
			st := 0
			if bfErr.StatusCode != nil {
				st = *bfErr.StatusCode
			}
			// Surface it in the logs too so a fresh upstream rejection is
			// visible without querying the usage table.
			log.Warn().
				Str("provider", string(bfErr.ExtraFields.Provider)).
				Int("status", st).
				Str("body", truncate(raw, 800)).
				Msg("upstream provider error (raw body)")
			if msg == "" || msg == "upstream call failed" {
				msg = raw
			} else {
				msg = msg + ": " + raw
			}
		}
	}
	if msg != "" && msg != "upstream call failed" {
		d := truncate(msg, 500)
		e.ErrorDetail = &d
	}
}

// isGenericProviderErr reports whether msg is bifrost's placeholder for an
// upstream error whose body it could not parse (no real provider text).
func isGenericProviderErr(msg string) bool {
	m := strings.TrimSpace(msg)
	return m == "" || m == "upstream call failed" || strings.HasPrefix(m, "provider API error")
}

// rawProviderErrBody serialises the upstream provider's raw error body,
// which bifrost stashes in ExtraFields.RawResponse even when it can't map
// it to the OpenAI error shape. Returns "" when absent.
func rawProviderErrBody(bfErr *schemas.BifrostError) string {
	if bfErr == nil || bfErr.ExtraFields.RawResponse == nil {
		return ""
	}
	raw := bfErr.ExtraFields.RawResponse
	if s, ok := raw.(string); ok {
		return strings.TrimSpace(s)
	}
	if b := rawResponseBytes(raw); len(b) > 0 {
		return strings.TrimSpace(string(b))
	}
	if b, err := json.Marshal(raw); err == nil {
		return strings.TrimSpace(string(b))
	}
	return ""
}

func userIDFromCtx(r *http.Request) string {
	p, ok := auth.FromContext(r.Context())
	if ok && p != nil && p.UserID != "" {
		return p.UserID
	}
	// Auth-off mode (TIDE_GATEWAY_AUTH_DISABLED=1, tests + local
	// dev): no Principal in context. Honour an explicit X-Runtime-
	// User-Id header so quota/plan routing, usage events and audit
	// tagging still work. The Caddy reverse-proxy strips this header
	// from external traffic in production, so it's only set by trusted
	// internal callers.
	if uid := wire.Header(r.Header, "User-Id"); uid != "" {
		return uid
	}
	return ""
}

// attachAPIKeyID stamps e.APIKeyID when the request was authenticated
// via a personal API key (sk-tide-*) rather than a JWT session -
// auth.APIKeyVerifier puts the key's UUID in Principal.JTI (see
// internal/auth/apikey_verifier.go). This is what /v1/api-keys/{id}/stats
// and /admin/api-keys aggregate against; without it those endpoints can
// only ever show zero usage for every key.
func attachAPIKeyID(e *db.UsageEvent, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil || p.TokenType != "api_key" || p.JTI == "" {
		return
	}
	v := p.JTI
	e.APIKeyID = &v
}

func splitProviderModel(s string) (schemas.ModelProvider, string) {
	idx := strings.Index(s, "/")
	if idx <= 0 {
		return "", s
	}
	return schemas.ModelProvider(s[:idx]), s[idx+1:]
}

// normalizeRequestForProvider applies the messagenorm rule chain to
// the inbound chat request. Conversion to the messagenorm Message
// type is one inline field copy per message (~20 ns each); zero
// allocation beyond the destination slice. After Normalize() mutates,
// we copy back into req in place.
//
// We keep the round-trip inline (no helper function) so the function
// body is one entry on the call stack, not two — saves ~5 ns and
// keeps escape analysis happy (normMsgs stays on the stack for short
// conversations).
func normalizeRequestForProvider(req *openAIChatRequest, providerSlug, model string) {
	if req == nil || len(req.Messages) == 0 {
		return
	}
	normMsgs := make([]messagenorm.Message, len(req.Messages))
	for i := range req.Messages {
		normMsgs[i] = messagenorm.Message{
			Role:       req.Messages[i].Role,
			Content:    req.Messages[i].Content,
			Name:       req.Messages[i].Name,
			ToolCallID: req.Messages[i].ToolCallID,
			ToolCalls:  req.Messages[i].ToolCalls,
		}
	}
	// Seed the normaliser's Params with the client's extra top-level
	// fields so provider/model rules can read + mutate them (the
	// DeepSeek V4 thinking rule honours a client-supplied
	// reasoning_effort; the R1 rule strips tool_choice). The rules'
	// mutations are plumbed back below.
	var params map[string]any
	if len(req.Extra) > 0 {
		params = make(map[string]any, len(req.Extra))
		for k, v := range req.Extra {
			params[k] = v
		}
	}
	nreq := &messagenorm.Request{
		Model:    model,
		Messages: normMsgs,
		Tools:    req.Tools,
		Params:   params,
	}
	messagenorm.Normalize(nreq, providerSlug, model)
	// Rebuild req.Messages from normalised slice (may have shrunk
	// when e.g. anthropic-extract-system pulled embedded system msgs
	// out). Re-use the backing array via [:0].
	req.Messages = req.Messages[:0]
	for i := range nreq.Messages {
		req.Messages = append(req.Messages, openAIChatMessage{
			Role:       nreq.Messages[i].Role,
			Content:    nreq.Messages[i].Content,
			Name:       nreq.Messages[i].Name,
			ToolCallID: nreq.Messages[i].ToolCallID,
			ToolCalls:  nreq.Messages[i].ToolCalls,
		})
	}
	req.Tools = nreq.Tools
	// Plumb the rules' Params + Headers output back so the dispatcher
	// forwards them upstream. WITHOUT this the rule chain mutated a
	// throwaway copy: ruleDeepSeekEnableThinking set reasoning_effort
	// and ruleClaudeAddThinkingHeader set anthropic-beta, and both were
	// dropped before the request ever left the gateway.
	if len(nreq.Params) > 0 {
		req.Extra = nreq.Params
	} else {
		req.Extra = nil
	}
	if len(nreq.Headers) > 0 {
		req.Headers = nreq.Headers
	}
}

// mediaBlock reads an OpenAI-wire image_url, input_audio or file part into
// the Bifrost block of the same shape; false when it carries nothing.
func mediaBlock(obj map[string]any) (schemas.ChatContentBlock, bool) {
	var blk schemas.ChatContentBlock
	raw, err := json.Marshal(obj)
	if err != nil || json.Unmarshal(raw, &blk) != nil {
		return blk, false
	}
	switch blk.Type {
	case schemas.ChatContentBlockTypeImage:
		return blk, blk.ImageURLStruct != nil && (blk.ImageURLStruct.URL != "" || blk.ImageURLStruct.FileID != nil)
	case schemas.ChatContentBlockTypeInputAudio:
		return blk, blk.InputAudio != nil
	case schemas.ChatContentBlockTypeFile:
		return blk, blk.File != nil
	}
	return blk, false
}

// parseCacheControl reads an OpenAI-wire cache_control block
// ({"type":"ephemeral","ttl":"1h"}) into the Bifrost struct. nil for a
// missing/malformed marker.
func parseCacheControl(v any) *schemas.CacheControl {
	obj, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	t, _ := obj["type"].(string)
	if t == "" {
		t = string(schemas.CacheControlTypeEphemeral)
	}
	cc := &schemas.CacheControl{Type: schemas.CacheControlType(t)}
	if ttl, ok := obj["ttl"].(string); ok && ttl != "" {
		cc.TTL = &ttl
	}
	if sc, ok := obj["scope"].(string); ok && sc != "" {
		cc.Scope = &sc
	}
	return cc
}

// cacheControlProviders are the providers that only cache with an explicit
// per-block cache_control breakpoint (unlike OpenAI-family auto-caching).
var cacheControlProviders = map[schemas.ModelProvider]bool{
	schemas.Anthropic: true,
	schemas.Bedrock:   true,
	schemas.Vertex:    true,
}

// enablePromptCaching marks the stable prefix (system message + last tool)
// with a cache_control breakpoint for the explicit-marker providers, so
// prompt caching is on by default without the caller doing anything. It is
// a no-op for auto-caching providers, and never overrides a caller who
// already placed their own breakpoints (their 4-breakpoint budget is theirs).
func enablePromptCaching(provider schemas.ModelProvider, messages []schemas.ChatMessage, params *schemas.ChatParameters) {
	if !cacheControlProviders[provider] {
		return
	}
	if hasCacheControl(messages, params) {
		return
	}
	ephemeral := &schemas.CacheControl{Type: schemas.CacheControlTypeEphemeral}

	if params != nil && len(params.Tools) > 0 {
		params.Tools[len(params.Tools)-1].CacheControl = ephemeral
	}

	for i := range messages {
		if messages[i].Role != schemas.ChatMessageRoleSystem {
			continue
		}
		markLastBlock(&messages[i], ephemeral)
	}
}

// hasCacheControl reports whether any breakpoint is already present, so we
// respect a caller who manages caching themselves.
func hasCacheControl(messages []schemas.ChatMessage, params *schemas.ChatParameters) bool {
	if params != nil {
		for i := range params.Tools {
			if params.Tools[i].CacheControl != nil {
				return true
			}
		}
	}
	for i := range messages {
		c := messages[i].Content
		if c == nil {
			continue
		}
		for j := range c.ContentBlocks {
			if c.ContentBlocks[j].CacheControl != nil {
				return true
			}
		}
	}
	return false
}

// markLastBlock puts the breakpoint on the message's last content block,
// converting a plain-string content into a single block so it can carry the
// marker (Anthropic caches per content block, not per string).
func markLastBlock(m *schemas.ChatMessage, cc *schemas.CacheControl) {
	if m.Content == nil {
		return
	}
	if m.Content.ContentStr != nil && len(m.Content.ContentBlocks) == 0 {
		text := *m.Content.ContentStr
		m.Content = &schemas.ChatMessageContent{
			ContentBlocks: []schemas.ChatContentBlock{
				{Type: schemas.ChatContentBlockTypeText, Text: &text, CacheControl: cc},
			},
		}
		return
	}
	if n := len(m.Content.ContentBlocks); n > 0 {
		m.Content.ContentBlocks[n-1].CacheControl = cc
	}
}

func convertMessages(msgs []openAIChatMessage) []schemas.ChatMessage {
	out := make([]schemas.ChatMessage, 0, len(msgs))
	for _, m := range msgs {
		cm := schemas.ChatMessage{Role: schemas.ChatMessageRole(m.Role)}
		switch v := m.Content.(type) {
		case string:
			s := v
			cm.Content = &schemas.ChatMessageContent{ContentStr: &s}
		case []any:
			parts := make([]schemas.ChatContentBlock, 0, len(v))
			for _, item := range v {
				if obj, ok := item.(map[string]any); ok {
					switch t, _ := obj["type"].(string); t {
					case "text":
						if text, ok2 := obj["text"].(string); ok2 {
							parts = append(parts, schemas.ChatContentBlock{
								Type:         schemas.ChatContentBlockTypeText,
								Text:         &text,
								CacheControl: parseCacheControl(obj["cache_control"]),
							})
						}
					case string(schemas.ChatContentBlockTypeImage), string(schemas.ChatContentBlockTypeInputAudio), string(schemas.ChatContentBlockTypeFile):
						// An image, a voice clip or a file goes on to the model
						// as it came: the wire shape is OpenAI's, field for field.
						if blk, ok2 := mediaBlock(obj); ok2 {
							parts = append(parts, blk)
						}
					}
				}
			}
			if len(parts) > 0 {
				cm.Content = &schemas.ChatMessageContent{ContentBlocks: parts}
			}
		}

		// role == "tool" -> attach ChatToolMessage so Bifrost emits a real
		// tool-result turn back to the upstream. Without this the message
		// reaches the provider with role=tool and no tool_call_id, which
		// either gets rejected (OpenAI 400) or silently ignored (Anthropic
		// drops it), and the agent loops.
		if m.ToolCallID != "" {
			id := m.ToolCallID
			cm.ChatToolMessage = &schemas.ChatToolMessage{ToolCallID: &id}
		}

		// role == "assistant" with tool_calls -> attach ChatAssistantMessage
		// so the upstream sees the full call/response chain. Round-trip via
		// JSON since the OpenAI-on-the-wire shape matches Bifrost's typed
		// struct field-for-field.
		if len(m.ToolCalls) > 0 {
			if raw, err := json.Marshal(m.ToolCalls); err == nil {
				var tcs []schemas.ChatAssistantMessageToolCall
				if uerr := json.Unmarshal(raw, &tcs); uerr == nil && len(tcs) > 0 {
					cm.ChatAssistantMessage = &schemas.ChatAssistantMessage{ToolCalls: tcs}
				}
			}
		}

		// Note: the legacy "ensure content field" safety-net used to
		// live here. It's now in internal/messagenorm/rules_universal.go
		// (rule "ensure_content_field") which runs BEFORE we convert
		// to the Bifrost schema, covering every provider centrally.
		// Keeping a defence-in-depth: if Content somehow slipped past
		// normalisation, force it to empty string here.
		if cm.Content == nil {
			cm.Content = &schemas.ChatMessageContent{ContentStr: &emptyString}
		}

		if m.Name != "" {
			name := m.Name
			cm.Name = &name
		}

		out = append(out, cm)
	}
	return out
}

// sanitizeTools strips JSON-Schema fields that some upstreams (Copilot,
// some OpenAI-compat hosts, Anthropic in some configs) refuse with a 400.
// Mirrors the Python gateway's _sanitize_tools_for_provider but goes a
// bit broader (Copilot is the strictest validator we see in practice).
//
// Removed:
//   - top-level `strict` (Anthropic, Copilot don't honour it)
//   - parameters.additionalProperties (Copilot rejects when present
//     alongside required[] mismatch)
//   - per-property numeric constraints on integer/number types that
//     Copilot's custom-tool validator rejects: minimum, maximum,
//     exclusiveMinimum, exclusiveMaximum, multipleOf
//
// The function is recursive so nested object schemas (params.properties.foo
// of type object with its own properties) are scrubbed too.
func sanitizeTools(in []map[string]any) []map[string]any {
	if len(in) == 0 {
		return in
	}
	out := make([]map[string]any, 0, len(in))
	for _, tool := range in {
		if tool == nil {
			continue
		}
		copy := make(map[string]any, len(tool))
		for k, v := range tool {
			copy[k] = v
		}
		delete(copy, "strict")
		if fn, ok := copy["function"].(map[string]any); ok {
			fnCopy := make(map[string]any, len(fn))
			for k, v := range fn {
				fnCopy[k] = v
			}
			delete(fnCopy, "strict")
			if params, ok := fnCopy["parameters"].(map[string]any); ok {
				fnCopy["parameters"] = scrubJSONSchema(params)
			}
			copy["function"] = fnCopy
		}
		out = append(out, copy)
	}
	return out
}

// scrubJSONSchema walks a JSON Schema and strips fields that some
// upstream tool validators reject. Pure value-copy (does not mutate
// the input).
func scrubJSONSchema(schema map[string]any) map[string]any {
	out := make(map[string]any, len(schema))
	for k, v := range schema {
		switch k {
		case "additionalProperties",
			"minimum", "maximum",
			"exclusiveMinimum", "exclusiveMaximum",
			"multipleOf",
			"$schema", "$id", "$ref":
			continue
		}
		out[k] = v
	}
	if props, ok := out["properties"].(map[string]any); ok {
		newProps := make(map[string]any, len(props))
		for name, p := range props {
			if pm, ok := p.(map[string]any); ok {
				newProps[name] = scrubJSONSchema(pm)
			} else {
				newProps[name] = p
			}
		}
		out["properties"] = newProps
	}
	if items, ok := out["items"].(map[string]any); ok {
		out["items"] = scrubJSONSchema(items)
	}
	if anyOf, ok := out["anyOf"].([]any); ok {
		out["anyOf"] = scrubJSONSchemaList(anyOf)
	}
	if oneOf, ok := out["oneOf"].([]any); ok {
		out["oneOf"] = scrubJSONSchemaList(oneOf)
	}
	if allOf, ok := out["allOf"].([]any); ok {
		out["allOf"] = scrubJSONSchemaList(allOf)
	}
	return out
}

func scrubJSONSchemaList(in []any) []any {
	out := make([]any, len(in))
	for i, v := range in {
		if m, ok := v.(map[string]any); ok {
			out[i] = scrubJSONSchema(m)
		} else {
			out[i] = v
		}
	}
	return out
}

// sanitizeParamsForModel strips parameters the upstream model rejects.
//
// OpenAI's reasoning models (gpt-5*, o1*, o3*, o4*) accept ONLY the
// default temperature (1.0) and the default top_p — any custom value
// triggers a 400 ("does not support 0.7 with this model. Only the
// default (1) value is supported."). Forwarding what the app YAML
// declared would break perfectly valid configs the moment they get
// pointed at one of these models. We silently drop the offending
// fields here instead of plumbing per-model capability flags up to
// the daemon.
//
// The list mirrors what OpenAI documents under
// platform.openai.com/docs/models — extend it when new families ship.
func sanitizeParamsForModel(params *schemas.ChatParameters, model string) {
	if params == nil {
		return
	}
	if !isReasoningModel(model) {
		return
	}
	params.Temperature = nil
	params.TopP = nil
	params.TopK = nil
}

// isReasoningModel reports whether the model id matches an OpenAI
// reasoning family that rejects custom sampling parameters. Match
// is case-insensitive and tolerant of vendor prefixes / suffixes
// (e.g. "openai/gpt-5-mini", "gpt-5o-2025-04-12").
func isReasoningModel(model string) bool {
	m := strings.ToLower(model)
	if idx := strings.Index(m, "/"); idx >= 0 {
		m = m[idx+1:]
	}
	switch {
	case strings.HasPrefix(m, "gpt-5"),
		strings.HasPrefix(m, "o1"),
		strings.HasPrefix(m, "o3"),
		strings.HasPrefix(m, "o4"):
		return true
	}
	return false
}

func buildParams(req openAIChatRequest) *schemas.ChatParameters {
	if req.MaxTokens == nil && req.Temperature == nil && req.TopP == nil &&
		len(req.Tools) == 0 && req.ToolChoice == nil {
		return nil
	}
	p := &schemas.ChatParameters{}
	if req.MaxTokens != nil {
		mt := *req.MaxTokens
		p.MaxCompletionTokens = &mt
	}
	if req.Temperature != nil {
		t := *req.Temperature
		p.Temperature = &t
	}
	if req.TopP != nil {
		tp := *req.TopP
		p.TopP = &tp
	}
	if len(req.Stop) > 0 {
		p.Stop = req.Stop
	}
	if len(req.Tools) > 0 {
		// The OpenAI tool definition shape ({type, function:{name, description, parameters}})
		// is the same shape Bifrost's ChatTool accepts on unmarshal. Round-trip
		// the dynamic map through JSON to land in the typed struct, after
		// stripping schema fields some upstreams reject (Copilot trips on
		// integer.minimum / maximum, Anthropic strips strict, etc.).
		cleaned := sanitizeTools(req.Tools)
		if raw, err := json.Marshal(cleaned); err == nil {
			var tools []schemas.ChatTool
			if uerr := json.Unmarshal(raw, &tools); uerr == nil {
				p.Tools = tools
			}
		}
	}
	if req.ToolChoice != nil {
		if raw, err := json.Marshal(req.ToolChoice); err == nil {
			var tc schemas.ChatToolChoice
			if uerr := json.Unmarshal(raw, &tc); uerr == nil {
				p.ToolChoice = &tc
			}
		}
	}
	return p
}

// captureExtraParams pulls every top-level field that is not one of the
// typed knobs on openAIChatRequest into req.Extra. The body is already
// in memory, so this is one extra unmarshal into a raw map. Values are
// decoded to `any` so they re-serialise cleanly when forwarded.
func captureExtraParams(req *openAIChatRequest, body []byte) {
	if req == nil || len(body) == 0 {
		return
	}
	dec := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '{' {
		return
	}
	for dec.PeekKind() == '"' {
		name, err := dec.ReadToken()
		if err != nil {
			return
		}
		k := name.String()
		if knownChatField(k) {
			if dec.SkipValue() != nil {
				return
			}
			continue
		}
		raw, err := dec.ReadValue()
		if err != nil {
			return
		}
		var val any
		if err := chatJSON.Unmarshal(raw, &val); err != nil {
			continue
		}
		if req.Extra == nil {
			req.Extra = make(map[string]any, 4)
		}
		req.Extra[k] = val
	}
}

// knownChatField reports whether a top-level JSON key is already covered
// by a typed openAIChatRequest field (so it must NOT be double-captured
// as an extra param).
func knownChatField(k string) bool {
	switch k {
	case "model", "messages", "stream", "max_tokens", "temperature",
		"top_p", "tools", "tool_choice", "stop", "models":
		return true
	default:
		return false
	}
}

// attachExtraParams folds the extra params into ChatParameters.ExtraParams,
// allocating the parameters struct if the request had no typed knobs.
// Bifrost merges ExtraParams into the wire body verbatim (after its own
// serialisation) when the passthrough context flag is set, which is how
// these params survive provider-specific filtering.
func attachExtraParams(params *schemas.ChatParameters, extra map[string]any) *schemas.ChatParameters {
	if len(extra) == 0 {
		return params
	}
	if params == nil {
		params = &schemas.ChatParameters{}
	}
	if params.ExtraParams == nil {
		params.ExtraParams = make(map[string]any, len(extra))
	}
	for k, v := range extra {
		params.ExtraParams[k] = v
	}
	return params
}

// mergeNormalizationHeaders folds rule-chain headers (e.g. anthropic-beta
// extended-thinking) into the BifrostContextKeyExtraHeaders map without
// clobbering headers a prior step (OAuth, dispatch metadata) already set.
func mergeNormalizationHeaders(bfCtx *schemas.BifrostContext, headers map[string]string) {
	if len(headers) == 0 {
		return
	}
	merged := map[string][]string{}
	if existing, ok := bfCtx.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string); ok {
		for k, v := range existing {
			merged[k] = append(merged[k], v...)
		}
	}
	for k, v := range headers {
		if v == "" {
			continue
		}
		merged[k] = append(merged[k], v)
	}
	bfCtx.SetValue(schemas.BifrostContextKeyExtraHeaders, merged)
}

func writeError(w http.ResponseWriter, code int, errType, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	// Dual format: OpenAI-shape "error" block (the contract of a /v1
	// surface — SDK/Bifrost/LiteLLM clients parse error.message/code)
	// + legacy "detail" string for existing tooling. See errPayload.
	_ = json.NewEncoder(w).Encode(errPayload(errType, msg))
}

func writeBifrostError(w http.ResponseWriter, bfErr *schemas.BifrostError) {
	code := http.StatusInternalServerError
	if bfErr.StatusCode != nil {
		code = *bfErr.StatusCode
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"type":    "upstream_error",
			"message": errMessage(bfErr),
		},
	})
}

func errMessage(bfErr *schemas.BifrostError) string {
	if bfErr == nil {
		return "unknown error"
	}
	msg := ""
	if bfErr.Error != nil {
		msg = bfErr.Error.Message
	}
	// If bifrost only has its generic placeholder, append the raw upstream
	// body (Cloudflare Workers AI et al. return an error shape bifrost can't
	// map) so the caller's logs say WHY, not just "status N".
	if isGenericProviderErr(msg) {
		if raw := rawProviderErrBody(bfErr); raw != "" {
			if msg == "" {
				return truncate(raw, 800)
			}
			return msg + ": " + truncate(raw, 800)
		}
	}
	if msg != "" {
		return msg
	}
	return "upstream call failed"
}

var _ = errors.New

var chatJSON = sonic.ConfigStd

func decodeChatRequest(body []byte) (openAIChatRequest, error) {
	var req openAIChatRequest
	if err := chatJSON.Unmarshal(body, &req); err != nil {
		return req, err
	}
	captureExtraParams(&req, body)
	return req, nil
}

// webSearchesIn is the number of web searches a provider billed for a call.
func webSearchesIn(u *schemas.BifrostLLMUsage) int {
	if u == nil {
		return 0
	}
	if u.ToolUsage != nil && u.ToolUsage.WebSearch != nil && u.ToolUsage.WebSearch.NumRequests > 0 {
		return u.ToolUsage.WebSearch.NumRequests
	}
	if u.CompletionTokensDetails != nil && u.CompletionTokensDetails.NumSearchQueries != nil {
		return max(*u.CompletionTokensDetails.NumSearchQueries, 0)
	}
	return 0
}

func noteStreamProgress(acc *usageAccumulator, chunk *schemas.BifrostStreamChunk) {
	if chunk == nil || chunk.BifrostChatResponse == nil {
		return
	}
	for _, ch := range chunk.BifrostChatResponse.Choices {
		if acc.firstAt.IsZero() && ch.ChatStreamResponseChoice != nil && ch.ChatStreamResponseChoice.Delta != nil {
			if d := ch.ChatStreamResponseChoice.Delta; (d.Content != nil && *d.Content != "") || len(d.ToolCalls) > 0 || (d.Reasoning != nil && *d.Reasoning != "") {
				acc.firstAt = time.Now()
			}
		}
		if ch.FinishReason != nil && *ch.FinishReason != "" {
			acc.finish = *ch.FinishReason
		}
	}
}

// ContentSink keeps what a model call received and answered, when the
// gateway is configured to; it never makes the caller wait.
type ContentSink interface {
	ContentEnabled() bool
	OfferContent(traces.Content)
}

func (h *ChatHandler) offerContent(event *db.UsageEvent, started time.Time, attr chatAttr, output any) {
	if h.Content == nil || !h.Content.ContentEnabled() {
		return
	}
	event.CallID = traces.NewCallID()
	trace := ""
	if event.TraceID != nil {
		trace = *event.TraceID
	}
	h.Content.OfferContent(traces.Content{SpanID: event.CallID, TraceID: trace, StartNs: started.UnixNano(), Input: attr.body, Output: output})
}
