package bifrost

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/tidert/tidert/runtime/internal/platform/version"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"time"

	bifrost "github.com/maximhq/bifrost/core"
	schemas "github.com/maximhq/bifrost/core/schemas"
	"golang.org/x/sync/semaphore"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/traceid"
)

var llmRequestLog = os.Getenv("TIDE_LOG_LLM_REQUEST") == "1"

// initialPool is how many request objects are made up front; the pool grows with
// the load.
const initialPool = 16

func logLLMRequest(req *llm.ChatRequest, _ *schemas.BifrostChatRequest) {
	if !llmRequestLog {
		return
	}
	type msgLine struct {
		Role  string `json:"role"`
		Chars int    `json:"chars"`
		Snip  string `json:"snippet"`
	}
	var msgs []msgLine
	totalChars := 0
	for _, m := range req.Messages {
		chars := len(m.Content)
		totalChars += chars
		snip := m.Content
		if len(snip) > 120 {
			snip = snip[:120] + "…"
		}
		msgs = append(msgs, msgLine{m.Role, chars, snip})
	}
	out := map[string]any{
		"model":       req.Model,
		"provider":    req.Provider,
		"byok":        req.BYOK,
		"n_tools":     len(req.Tools),
		"n_messages":  len(req.Messages),
		"total_chars": totalChars,
		"messages":    msgs,
	}
	if len(req.Tools) > 0 {
		toolNames := make([]string, 0, len(req.Tools))
		toolChars := 0
		for _, t := range req.Tools {
			toolNames = append(toolNames, t.Name)
			b, _ := json.Marshal(t)
			toolChars += len(b)
		}
		out["tool_names"] = toolNames
		out["tools_chars"] = toolChars
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	fmt.Fprintf(os.Stderr, "\n[LLM_REQUEST]\n%s\n", b)
}

type Service struct {
	client  *bifrost.Bifrost
	cfg     Config
	plugins *PluginSet

	admission  *semaphore.Weighted
	runHeaders []runHeader
}

func NewService(ctx context.Context, cfg Config) (*Service, error) {
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 4096
	}
	if cfg.BufferSize <= 0 {
		cfg.BufferSize = 16384
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	plugins := NewPluginSet(logger, cfg.AuditEnabled, cfg.CBThreshold, cfg.CBWindow, cfg.CBOpenFor)
	acc := newAccount(cfg)
	client, err := bifrost.Init(ctx, schemas.BifrostConfig{
		Account:            acc,
		LLMPlugins:         plugins.AsLLMPlugins(),
		InitialPoolSize:    min(cfg.BufferSize, initialPool),
		DropExcessRequests: true,
	})
	if err != nil {
		return nil, fmt.Errorf("bifrost init: %w", err)
	}
	return &Service{
		runHeaders: runHeaders(cfg),
		client:     client,
		cfg:        cfg,
		plugins:    plugins,
		admission:  semaphore.NewWeighted(int64(cfg.BufferSize)),
	}, nil
}

func (s *Service) admit(ctx context.Context) error {
	if err := s.admission.Acquire(ctx, 1); err != nil {
		return status.Errorf(codes.ResourceExhausted,
			"llm worker admission denied: %v (in-flight=%d/%d)",
			err, 0, s.cfg.BufferSize)
	}
	return nil
}

func (s *Service) Plugins() *PluginSet { return s.plugins }

func (s *Service) Shutdown() { s.client.Shutdown() }

func (s *Service) Chat(ctx context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	if err := s.admit(ctx); err != nil {
		return nil, err
	}
	defer s.admission.Release(1)
	// Non-streaming: no per-chunk activity to watch, so keep an absolute cap.
	bctx, cancel, route := s.buildContext(ctx, req, 600*time.Second)
	defer cancel()
	defer releaseRouteInfo(route)
	breq := s.buildChatRequest(req)
	keepCacheMarkersOnWire(bctx, breq)
	logLLMRequest(req, breq)
	resp, berr := s.client.ChatCompletionRequest(bctx, breq)
	if berr != nil {
		ec := errCtxForChat(req)
		s.logBifrostError(berr, ec, "chat")
		return nil, translateError(berr, ec)
	}
	return mapChatResponse(resp), nil
}

const (
	// streamIdleTimeout bounds INACTIVITY, not total duration: the stream is cut
	// only if NO chunk arrives for this long. A generation that is actively
	// producing tokens — including a long GLM reasoning stream that emits nothing
	// but reasoning_content for minutes — keeps resetting it and is NEVER cut
	// mid-flight. This replaces the old absolute 600s deadline that killed any
	// turn running past 10 minutes, which is what made long GLM turns "cut all
	// the time" (they'd hit the wall, error mid-stream, and retry).
	streamIdleTimeout = 120 * time.Second
	// streamMaxDuration is only a last-resort guard against a total hang (a
	// provider that streams forever). Generous on purpose — it must never be the
	// thing that ends a real generation.
	streamMaxDuration = 30 * time.Minute
)

func (s *Service) ChatStream(ctx context.Context, req *llm.ChatRequest, sink llm.ChatStreamSink) error {
	if err := s.admit(ctx); err != nil {
		return err
	}
	defer s.admission.Release(1)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	bctx, bcancel, route := s.buildContext(ctx, req, streamMaxDuration)
	defer bcancel()
	defer releaseRouteInfo(route)
	breq := s.buildChatRequest(req)
	keepCacheMarkersOnWire(bctx, breq)
	logLLMRequest(req, breq)
	gwStart := time.Now()
	stream, berr := s.client.ChatCompletionStreamRequest(bctx, breq)
	if berr != nil {
		ec := errCtxForChat(req)
		s.logBifrostError(berr, ec, "chat_stream_init")
		return translateError(berr, ec)
	}
	// Inactivity watchdog: fires cancel() only if the provider goes silent for
	// streamIdleTimeout. Reset on every chunk below, so an actively-streaming
	// (even very long) generation is never interrupted.
	var idleFired atomic.Bool
	idle := time.AfterFunc(streamIdleTimeout, func() {
		idleFired.Store(true)
		cancel()
	})
	defer idle.Stop()
	acc := newToolCallAccumulator()
	ecStream := errCtxForChat(req)
	firstSent := false
	for chunk := range stream {
		idle.Reset(streamIdleTimeout)
		if chunk != nil && chunk.BifrostError != nil {
			s.logBifrostError(chunk.BifrostError, ecStream, "chat_stream_mid")
		}
		acc.add(rawDeltaToolCalls(chunk))

		out := mapChatChunk(chunk)
		if out == nil {
			continue
		}
		if out.Delta == "" && out.ReasoningDelta == "" && out.FinishReason == "" &&
			out.Usage == nil && out.Error == "" && len(out.ToolCallDeltas) == 0 {
			continue
		}
		if err := sink.Send(out); err != nil {
			return err
		}
		if !firstSent {
			firstSent = true
			if lg := s.cfg.Logger; lg != nil {
				lg.Info("bifrost: gateway first token",
					slog.Duration("gateway_ttft", time.Since(gwStart)),
					slog.String("model", req.Model))
			}
		}
	}
	// The provider went silent (no chunk for streamIdleTimeout) and we cut it.
	// Surface a transient error so the turn retries, rather than returning a
	// truncated success.
	if idleFired.Load() {
		return fmt.Errorf("stream: provider stalled — no data for %s (inactivity timeout)", streamIdleTimeout)
	}
	if merged := acc.merged(); len(merged) > 0 {
		if err := sink.Send(&llm.ChatChunk{ToolCalls: merged}); err != nil {
			return err
		}
	}
	return nil
}

// videoPollInterval/videoPollTimeout: video generation is asynchronous on
// every real provider (create job -> poll status -> download once ready) -
// there is no synchronous "generate and get bytes back" call anywhere in
// bifrost's video API, unlike chat or image generation.
const videoPollInterval = 3 * time.Second
const videoPollTimeout = 10 * time.Minute

// GenerateVideo is the BYOK path for kind: video agents - it goes straight
// through bifrost to the resolved provider's own video API (only OpenAI,
// Azure, Gemini, Vertex, Runway, Replicate, and Runware actually implement
// it; every other provider returns bifrost's own clean "not supported"
// error, not a TideRT-side restriction). Gateway-mode video generation is
// unchanged and still goes through mediagen.Client, which the gateway
// service (the gateway) fronts on its own - this function is BYOK-only, called
// from harness/internal/runtime/engine.go's generateMedia only when req.BYOK.
func (s *Service) GenerateVideo(ctx context.Context, req *llm.VideoRequest) (*llm.VideoResponse, error) {
	if err := s.admit(ctx); err != nil {
		return nil, err
	}
	defer s.admission.Release(1)
	// buildContext/errCtxForChat/ResolveProvider all take *llm.ChatRequest -
	// this shell carries exactly the routing fields they read (BYOK, keys,
	// provider, timeout, attribution IDs). Messages/Tools stay empty; video
	// generation has no chat turn to route as one.
	chatShell := &llm.ChatRequest{
		BYOK: req.BYOK, Provider: req.Provider, Model: req.Model,
		APIKey: req.APIKey, UserJWT: req.UserJWT, BaseURL: req.BaseURL,
		Timeout: req.Timeout, CorrelationID: req.CorrelationID,
		AppID: req.AppID, AppOrigin: req.AppOrigin, SessionID: req.SessionID, UserID: req.UserID, AgentID: req.AgentID,
		AgentRole: req.AgentRole,
	}
	bctx, cancel, route := s.buildContext(ctx, chatShell, 600*time.Second)
	defer cancel()
	defer releaseRouteInfo(route)

	provider := ResolveProvider(chatShell)
	ec := errCtxForChat(chatShell)

	resp, berr := s.client.VideoGenerationRequest(bctx, &schemas.BifrostVideoGenerationRequest{
		Provider: provider,
		Model:    req.Model,
		Input:    &schemas.VideoGenerationInput{Prompt: req.Prompt},
	})
	if berr != nil {
		s.logBifrostError(berr, ec, "video_generation")
		return nil, translateError(berr, ec)
	}

	resp, err := s.pollVideoUntilDone(ctx, provider, resp.ID, resp)
	if err != nil {
		return nil, err
	}
	if resp.Status == schemas.VideoStatusFailed {
		msg := "video generation failed"
		if resp.Error != nil && resp.Error.Message != "" {
			msg = resp.Error.Message
		}
		return nil, fmt.Errorf("bifrost: %s", msg)
	}

	parts, err := s.videoOutputsToParts(ctx, provider, resp.ID, resp.Videos)
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("bifrost: video generation completed but returned no usable output")
	}
	return &llm.VideoResponse{Media: parts}, nil
}

func (s *Service) pollVideoUntilDone(ctx context.Context, provider schemas.ModelProvider, id string, first *schemas.BifrostVideoGenerationResponse) (*schemas.BifrostVideoGenerationResponse, error) {
	if first.Status == schemas.VideoStatusCompleted || first.Status == schemas.VideoStatusFailed {
		return first, nil
	}
	deadline := time.Now().Add(videoPollTimeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(videoPollInterval):
		}
		pctx, pcancel := schemas.NewBifrostContextWithTimeout(ctx, 30*time.Second)
		r, berr := s.client.VideoRetrieveRequest(pctx, &schemas.BifrostVideoRetrieveRequest{Provider: provider, ID: id})
		pcancel()
		if berr != nil {
			return nil, translateError(berr, errCallContext{Provider: string(provider)})
		}
		if r.Status == schemas.VideoStatusCompleted || r.Status == schemas.VideoStatusFailed {
			return r, nil
		}
	}
	return nil, fmt.Errorf("bifrost: video generation timed out after %s waiting for provider completion", videoPollTimeout)
}

// videoOutputsToParts prefers whatever the completed job already carries
// (URL or inline base64 - some providers, e.g. Vertex/Runway, put a direct
// URL on the video object itself); only falls back to a separate download
// call when neither is present, mirroring mediagen.Client's own URL-then-
// download fallback for images so BYOK and gateway media behave the same
// way to the rest of the runtime (persistGeneratedMedia doesn't care which
// path produced the ContentPart).
func (s *Service) videoOutputsToParts(ctx context.Context, provider schemas.ModelProvider, id string, outputs []schemas.VideoOutput) ([]llm.ContentPart, error) {
	var parts []llm.ContentPart
	for _, o := range outputs {
		mime := o.ContentType
		if mime == "" {
			mime = "video/mp4"
		}
		if o.Base64Data != nil && *o.Base64Data != "" {
			data, err := base64.StdEncoding.DecodeString(*o.Base64Data)
			if err == nil && len(data) > 0 {
				parts = append(parts, llm.ContentPart{Type: llm.ContentTypeVideo, Mime: mime, Data: data})
				continue
			}
		}
		if o.URL != nil && *o.URL != "" {
			parts = append(parts, llm.ContentPart{Type: llm.ContentTypeVideo, Mime: mime, URL: *o.URL})
		}
	}
	if len(parts) > 0 {
		return parts, nil
	}
	// Nothing playable came back inline - ask the provider for the asset
	// directly (OpenAI Sora's real shape: the job object never carries a
	// URL, only /v1/videos/{id}/content does).
	if s.client == nil {
		return nil, fmt.Errorf("bifrost: video generation completed but no client is wired to download the asset")
	}
	dctx, dcancel := schemas.NewBifrostContextWithTimeout(ctx, 120*time.Second)
	defer dcancel()
	dl, berr := s.client.VideoDownloadRequest(dctx, &schemas.BifrostVideoDownloadRequest{Provider: provider, ID: id})
	if berr != nil {
		return nil, translateError(berr, errCallContext{Provider: string(provider)})
	}
	mime := dl.ContentType
	if mime == "" {
		mime = "video/mp4"
	}
	if len(dl.Content) == 0 {
		return nil, nil
	}
	return []llm.ContentPart{{Type: llm.ContentTypeVideo, Mime: mime, Data: dl.Content}}, nil
}

func (s *Service) Embed(ctx context.Context, req *llm.EmbedRequest) (*llm.EmbedResponse, error) {
	if err := s.admit(ctx); err != nil {
		return nil, err
	}
	defer s.admission.Release(1)
	bctx, cancel := context.WithCancel(ctx)
	defer cancel()
	route := acquireRouteInfo(req.BYOK, req.APIKey, req.UserJWT, req.BaseURL)
	defer releaseRouteInfo(route)
	bc := schemas.NewBifrostContextWithValue(bctx, time.Time{}, ctxKeyRoute, route)

	resp, berr := s.client.EmbeddingRequest(bc, &schemas.BifrostEmbeddingRequest{
		Provider: ResolveProvider(&llm.ChatRequest{
			BYOK:     req.BYOK,
			Provider: req.Provider,
		}),
		Model: req.Model,
		Input: textEmbeddingInput(req.Input),
	})
	if berr != nil {
		ec := errCtxForEmbed(req)
		s.logBifrostError(berr, ec, "embed")
		return nil, translateError(berr, ec)
	}
	out := &llm.EmbedResponse{
		Model:      resp.Model,
		Embeddings: make([][]float64, 0, len(resp.Data)),
	}
	for _, e := range resp.Data {
		if e.Embedding.EmbeddingArray != nil {
			out.Embeddings = append(out.Embeddings, e.Embedding.EmbeddingArray)
		}
	}
	if resp.Usage != nil {
		out.Usage = llm.Usage{
			PromptTokens: resp.Usage.PromptTokens,
			TotalTokens:  resp.Usage.TotalTokens,
		}
	}
	return out, nil
}

func (s *Service) CountTokens(ctx context.Context, req *llm.CountTokensRequest) (*llm.CountTokensResponse, error) {
	return nil, status.Error(codes.Unimplemented, "bifrost: CountTokens is not backed by an exact tokenizer here; the daemon counts by itself, or asks the gateway's /v1/count_tokens for a model without a public tokenizer")
}

func (s *Service) ListProviders(ctx context.Context, _ *llm.ListProvidersRequest) (*llm.ListProvidersResponse, error) {
	names := [...]string{
		"anthropic", "openai", "azure", "bedrock", "cohere", "mistral",
		"gemini", "vertex", "groq", "fireworks", "perplexity", "cerebras",
		"ollama", "vllm", "openrouter", "huggingface", "xai", "sgl",
		"nebius", "parasail", "replicate", "tide",
	}
	out := &llm.ListProvidersResponse{Providers: make([]llm.ProviderInfo, 0, len(names))}
	for _, name := range names {
		out.Providers = append(out.Providers, llm.ProviderInfo{
			Name:         name,
			Modalities:   []string{"chat", "embed"},
			GatewayReady: name == "tide",
		})
	}
	return out, nil
}

func (s *Service) Speak(ctx context.Context, req *llm.SpeechRequest, sink llm.AudioSink) error {
	if err := s.admit(ctx); err != nil {
		return err
	}
	defer s.admission.Release(1)
	bctx, cancel, route := s.buildAudioContext(ctx, audioRoute{
		BYOK: req.BYOK, APIKey: req.APIKey, UserJWT: req.UserJWT, BaseURL: req.BaseURL,
		Timeout: req.Timeout, CorrelationID: req.CorrelationID,
		AppID: req.AppID, SessionID: req.SessionID, UserID: req.UserID, AgentID: req.AgentID,
	})
	defer cancel()
	defer releaseRouteInfo(route)

	var voice *schemas.SpeechVoiceInput
	if req.Voice != "" {
		v := req.Voice
		voice = &schemas.SpeechVoiceInput{Voice: &v}
	}
	sp := &schemas.BifrostSpeechRequest{
		Provider: ResolveProvider(&llm.ChatRequest{BYOK: req.BYOK, Provider: req.Provider}),
		Model:    req.Model,
		Input:    &schemas.SpeechInput{Input: req.Text},
		Params: &schemas.SpeechParameters{
			VoiceConfig:    voice,
			ResponseFormat: req.Format,
			Speed:          req.Speed,
			Instructions:   req.Instructions,
		},
	}
	ec := errCallContext{Provider: req.Provider, Model: req.Model, BYOK: req.BYOK,
		CorrelationID: req.CorrelationID, SessionID: req.SessionID, UserID: req.UserID, AgentID: req.AgentID}

	resp, berr := s.client.SpeechRequest(bctx, sp)
	if berr != nil {
		s.logBifrostError(berr, ec, "speak")
		return translateError(berr, ec)
	}
	if resp != nil {
		audio := resp.Audio
		const chunk = 9600
		for off := 0; off < len(audio); off += chunk {
			end := off + chunk
			if end > len(audio) {
				end = len(audio)
			}
			if err := sink.Send(llm.AudioBytesFrame(audio[off:end])); err != nil {
				return err
			}
		}
	}
	return sink.Send(llm.DoneFrame())
}

func (s *Service) Transcribe(ctx context.Context, req *llm.TranscribeRequest, sink llm.AudioSink) error {
	if err := s.admit(ctx); err != nil {
		return err
	}
	defer s.admission.Release(1)
	bctx, cancel, route := s.buildAudioContext(ctx, audioRoute{
		BYOK: req.BYOK, APIKey: req.APIKey, UserJWT: req.UserJWT, BaseURL: req.BaseURL,
		Timeout: req.Timeout, CorrelationID: req.CorrelationID,
		AppID: req.AppID, SessionID: req.SessionID, UserID: req.UserID, AgentID: req.AgentID,
	})
	defer cancel()
	defer releaseRouteInfo(route)

	params := &schemas.TranscriptionParameters{}
	if req.Language != "" {
		l := req.Language
		params.Language = &l
	}
	if req.Format != "" {
		f := req.Format
		params.Format = &f
	}
	tr := &schemas.BifrostTranscriptionRequest{
		Provider: ResolveProvider(&llm.ChatRequest{BYOK: req.BYOK, Provider: req.Provider}),
		Model:    req.Model,
		Input:    &schemas.TranscriptionInput{File: req.Audio, Filename: "utterance." + audioExt(req.Format)},
		Params:   params,
	}
	ec := errCallContext{Provider: req.Provider, Model: req.Model, BYOK: req.BYOK,
		CorrelationID: req.CorrelationID, SessionID: req.SessionID, UserID: req.UserID, AgentID: req.AgentID}

	resp, berr := s.client.TranscriptionRequest(bctx, tr)
	if berr != nil {
		s.logBifrostError(berr, ec, "transcribe")
		return translateError(berr, ec)
	}
	if resp != nil && resp.Text != "" {
		if err := sink.Send(llm.FinalFrame(resp.Text)); err != nil {
			return err
		}
	}
	return sink.Send(llm.DoneFrame())
}

func audioExt(format string) string {
	switch format {
	case "", "pcm", "pcm16", "l16", "wav":
		return "wav"
	case "mp3", "ogg", "flac", "opus", "webm", "m4a":
		return format
	case "mulaw", "ulaw", "g711":
		return "wav"
	default:
		return "wav"
	}
}

type audioRoute struct {
	BYOK    bool
	APIKey  string
	UserJWT string
	BaseURL string
	Timeout time.Duration

	CorrelationID string
	AppID         string
	SessionID     string
	UserID        string
	AgentID       string
	AgentRole     string
}

func (s *Service) buildAudioContext(parent context.Context, r audioRoute) (*schemas.BifrostContext, context.CancelFunc, *routeInfo) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	bc, cancel := schemas.NewBifrostContextWithTimeout(parent, timeout)
	route := acquireRouteInfo(r.BYOK, r.APIKey, r.UserJWT, r.BaseURL)
	bc.SetValue(ctxKeyRoute, route)
	if !r.BYOK {
		bc.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
	}
	if r.CorrelationID != "" {
		bc.SetTraceAttribute("correlation_id", r.CorrelationID)
	}
	if r.SessionID != "" {
		bc.SetTraceAttribute("session_id", r.SessionID)
	}
	if r.UserID != "" {
		bc.SetTraceAttribute("user_id", r.UserID)
		bc.SetValue(cbCallerCtxKey, r.UserID)
	}
	if r.AgentID != "" {
		bc.SetTraceAttribute("agent_id", r.AgentID)
	}
	if r.AgentRole != "" {
		bc.SetTraceAttribute("agent_role", r.AgentRole)
	}
	if !r.BYOK {
		setAttributionHeaders(bc, s.gatewayAppID(r.AppID), "", r.SessionID, r.AgentID, r.AgentRole, r.CorrelationID)
		s.setRunHeaders(bc)
	}
	return bc, cancel, route
}

func (s *Service) buildContext(parent context.Context, req *llm.ChatRequest, defaultTimeout time.Duration) (*schemas.BifrostContext, context.CancelFunc, *routeInfo) {
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	bc, cancel := schemas.NewBifrostContextWithTimeout(parent, timeout)
	route := acquireRouteInfo(req.BYOK, req.APIKey, req.UserJWT, req.BaseURL)
	bc.SetValue(ctxKeyRoute, route)
	applyProviderProtocol(bc, req.Provider, req.Backend, req.BYOK)
	if !req.BYOK || len(req.ExtraBody) > 0 {
		bc.SetValue(schemas.BifrostContextKeyPassthroughExtraParams, true)
	}
	if req.CorrelationID != "" {
		bc.SetTraceAttribute("correlation_id", req.CorrelationID)
	}
	if req.SessionID != "" {
		bc.SetTraceAttribute("session_id", req.SessionID)
	}
	if req.UserID != "" {
		bc.SetTraceAttribute("user_id", req.UserID)
		bc.SetValue(cbCallerCtxKey, req.UserID)
	}
	if req.AgentID != "" {
		bc.SetTraceAttribute("agent_id", req.AgentID)
	}
	if req.AgentRole != "" {
		bc.SetTraceAttribute("agent_role", req.AgentRole)
	}
	if !req.BYOK || req.Attribution {
		setAttributionHeaders(bc, s.gatewayAppID(req.AppID), req.AppOrigin, req.SessionID, req.AgentID, req.AgentRole, req.CorrelationID)
		s.setRunHeaders(bc)
		setTraceParent(bc, req.TraceParent)
		if req.OneShot {
			setPromptCacheOff(bc)
		}
		if req.Attribution {
			putEndUserHeader(bc, req.UserID)
		} else {
			setEndUserHeader(bc, req.UserID)
		}
	}
	return bc, cancel, route
}

// setEndUserHeader tells the gateway which end user of a published project
// spent this call (it only records it on a project's own account).
func setEndUserHeader(bc *schemas.BifrostContext, userID string) {
	if !strings.HasPrefix(userID, "eu_") {
		return
	}
	putEndUserHeader(bc, userID)
}

func putEndUserHeader(bc *schemas.BifrostContext, userID string) {
	if userID == "" {
		return
	}
	hdrs, _ := bc.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	if hdrs == nil {
		hdrs = make(map[string][]string, 1)
	}
	hdrs["X-Runtime-End-User"] = []string{userID}
	bc.SetValue(schemas.BifrostContextKeyExtraHeaders, hdrs)
}

func (s *Service) gatewayAppID(appID string) string {
	if appID == "" || s.cfg.AppNamespace == "" {
		return appID
	}
	return s.cfg.AppNamespace + "/" + appID
}

func setAttributionHeaders(bc *schemas.BifrostContext, appID, appOrigin, sessionID, agentID, agentRole, runID string) {
	hdrs := make(map[string][]string, 6)
	if appID != "" {
		hdrs["X-Runtime-App-Id"] = []string{appID}
	}
	if appOrigin != "" {
		hdrs["X-Runtime-App-Origin"] = []string{appOrigin}
	}
	if sessionID != "" {
		hdrs["X-Runtime-Session-Id"] = []string{sessionID}
	}
	if agentID != "" {
		hdrs["X-Runtime-Agent-Id"] = []string{agentID}
	}
	if agentRole != "" {
		hdrs["X-Runtime-Agent-Role"] = []string{agentRole}
	}
	if runID != "" {
		hdrs["X-Runtime-Run-Id"] = []string{runID}
	}
	if len(hdrs) == 0 {
		return
	}
	bc.SetValue(schemas.BifrostContextKeyExtraHeaders, hdrs)
}

// setPromptCacheOff tells the gateway not to add cache markers: a one-shot request is never read back, so writing
// it to the cache would only cost more.
func setPromptCacheOff(bc *schemas.BifrostContext) {
	hdrs, _ := bc.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	if hdrs == nil {
		hdrs = make(map[string][]string, 1)
	}
	hdrs["X-Runtime-Prompt-Cache"] = []string{"off"}
	bc.SetValue(schemas.BifrostContextKeyExtraHeaders, hdrs)
}

func setTraceParent(bc *schemas.BifrostContext, tp string) {
	if _, _, ok := traceid.Parse(tp); !ok {
		return
	}
	hdrs, _ := bc.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	if hdrs == nil {
		hdrs = make(map[string][]string, 1)
	}
	hdrs["traceparent"] = []string{tp}
	bc.SetValue(schemas.BifrostContextKeyExtraHeaders, hdrs)
}

const missingReasoningPlaceholder = "(no reasoning trace recorded for this step)"

var runtimeDecides = map[string]bool{
	"model": true, "messages": true, "tools": true, "tool_choice": true, "stream": true, "stream_options": true,
	"functions": true, "function_call": true, "n": true, "user": true,
}

func (s *Service) buildChatRequest(req *llm.ChatRequest) *schemas.BifrostChatRequest {
	if req.OneShot || cachesPrefixesByItself(req.Model) {
		clearCacheMarks(req)
	} else {
		tail := -1
		if s.cfg.CacheLastMessage {
			tail = 0
		}
		markStablePrefixCacheable(req, tail)
	}

	out := &schemas.BifrostChatRequest{
		Provider: ResolveProvider(req),
		Model:    req.Model,
		Input:    make([]schemas.ChatMessage, 0, len(req.Messages)),
	}
	sendReasoning := !rejectsAssistantReasoning(req)
	for i := range req.Messages {
		m := &req.Messages[i]
		bm := schemas.ChatMessage{
			Role: schemas.ChatMessageRole(m.Role),
		}
		if needsContentBlocks(m) {
			bm.Content = &schemas.ChatMessageContent{ContentBlocks: buildContentBlocks(m)}
		} else {
			c := m.Content
			bm.Content = &schemas.ChatMessageContent{ContentStr: &c}
		}
		if m.Name != "" {
			name := m.Name
			bm.Name = &name
		}
		if m.Role == "tool" && m.ToolCallID != "" {
			id := m.ToolCallID
			bm.ChatToolMessage = &schemas.ChatToolMessage{ToolCallID: &id}
		}
		if m.Role == "assistant" && (len(m.ToolCalls) > 0 || (sendReasoning && m.ReasoningContent != "")) {
			am := &schemas.ChatAssistantMessage{}
			if len(m.ToolCalls) > 0 {
				am.ToolCalls = buildAssistantToolCalls(m.ToolCalls)
			}
			switch {
			case !sendReasoning:
			case m.ReasoningContent != "":
				rc := m.ReasoningContent
				am.Reasoning = &rc
			case len(m.ToolCalls) > 0:
				rc := missingReasoningPlaceholder
				am.Reasoning = &rc
			}
			bm.ChatAssistantMessage = am
		}
		out.Input = append(out.Input, bm)
	}

	var params *schemas.ChatParameters
	if tools := buildBifrostTools(req.Tools, encodedSchemasFit(out.Provider, out.Model)); len(tools) > 0 {
		params = &schemas.ChatParameters{
			Tools:      tools,
			ToolChoice: toolChoiceAuto(),
		}
	}
	if req.Temperature != nil || req.MaxTokens != nil || req.TopP != nil {
		if params == nil {
			params = &schemas.ChatParameters{}
		}
		params.Temperature = req.Temperature
		params.TopP = req.TopP
		if req.MaxTokens != nil {
			if req.BYOK {
				params.MaxCompletionTokens = req.MaxTokens
			} else {
				if params.ExtraParams == nil {
					params.ExtraParams = map[string]interface{}{}
				}
				params.ExtraParams["max_tokens"] = *req.MaxTokens
			}
		}
	}
	if req.BYOK {
		for key, value := range req.ExtraBody {
			if runtimeDecides[key] {
				continue
			}
			if params == nil {
				params = &schemas.ChatParameters{}
			}
			if params.ExtraParams == nil {
				params.ExtraParams = map[string]interface{}{}
			}
			params.ExtraParams[key] = value
		}
	}
	if req.ReasoningEffort != "" {
		if params == nil {
			params = &schemas.ChatParameters{}
		}
		if params.ExtraParams == nil {
			params.ExtraParams = map[string]interface{}{}
		}
		params.ExtraParams["reasoning_effort"] = req.ReasoningEffort
	} else if isCloudflareGLM(req.Provider, req.Model) {
		// GLM on Cloudflare reasons verbosely by default (long <thinking>), and
		// there's no "low" — only none or high. Nothing tells it otherwise
		// because the gateway marks these models supports_reasoning=false, so it
		// runs at its verbose default. Default it to "none" for direct, fast
		// answers; an app that wants deep reasoning sets reasoning_effort=high on
		// its brain, which takes the branch above. Zero runtime cost.
		if params == nil {
			params = &schemas.ChatParameters{}
		}
		if params.ExtraParams == nil {
			params.ExtraParams = map[string]interface{}{}
		}
		params.ExtraParams["reasoning_effort"] = "none"
	}
	// Global anti-repetition default. Small "flash" models (glm-5.3-flash
	// especially) fall into token/thinking loops ("...in circles in circles...")
	// without a repetition penalty. A gentle frequency+presence penalty breaks
	// those loops at the source. It's applied to every provider that accepts the
	// OpenAI-style params (skipped for native Anthropic/Gemini/Vertex/Bedrock,
	// which don't) and is ZERO runtime cost — just two request fields the
	// provider applies during sampling. Not set when penalties are disabled or
	// already provided upstream.
	if defaultRepetitionPenalty > 0 && providerSupportsPenalties(req.Provider) {
		if params == nil {
			params = &schemas.ChatParameters{}
		}
		if params.ExtraParams == nil {
			params.ExtraParams = map[string]interface{}{}
		}
		if _, ok := params.ExtraParams["frequency_penalty"]; !ok {
			params.ExtraParams["frequency_penalty"] = defaultRepetitionPenalty
		}
		if _, ok := params.ExtraParams["presence_penalty"]; !ok {
			params.ExtraParams["presence_penalty"] = defaultRepetitionPenalty
		}
	}
	if params != nil {
		out.Params = params
	}
	return out
}

func mapChatResponse(r *schemas.BifrostChatResponse) *llm.ChatResponse {
	if r == nil {
		return &llm.ChatResponse{}
	}
	out := &llm.ChatResponse{Model: r.Model}
	if len(r.Choices) > 0 {
		ch := r.Choices[0]
		if ch.ChatNonStreamResponseChoice != nil &&
			ch.ChatNonStreamResponseChoice.Message != nil {
			msg := ch.ChatNonStreamResponseChoice.Message
			if msg.Content != nil && msg.Content.ContentStr != nil {
				out.Content = *msg.Content.ContentStr
			}
			if calls := extractAssistantToolCalls(msg.ChatAssistantMessage); len(calls) > 0 {
				out.ToolCalls = calls
			}
			if msg.ChatAssistantMessage != nil && msg.ChatAssistantMessage.Reasoning != nil {
				out.ReasoningContent = *msg.ChatAssistantMessage.Reasoning
			}
			if msg.Content != nil {
				for i := range msg.Content.ContentBlocks {
					if mp, ok := imageBlockToMedia(&msg.Content.ContentBlocks[i]); ok {
						out.OutputMedia = append(out.OutputMedia, mp)
					}
				}
			}
		}
		if ch.FinishReason != nil {
			out.FinishReason = *ch.FinishReason
		}
	}
	for i := range r.Videos {
		v := r.Videos[i]
		if v.URL == "" {
			continue
		}
		mp := llm.ContentPart{Type: llm.ContentTypeVideo, URL: v.URL}
		if v.ThumbnailURL != nil {
			mp.Thumbnail = *v.ThumbnailURL
		}
		out.OutputMedia = append(out.OutputMedia, mp)
	}
	if r.Usage != nil {
		out.Usage = llm.Usage{
			PromptTokens:     r.Usage.PromptTokens,
			CompletionTokens: r.Usage.CompletionTokens,
			TotalTokens:      r.Usage.TotalTokens,
		}
		if d := r.Usage.PromptTokensDetails; d != nil {
			out.Usage.CacheReadTokens = d.CachedReadTokens
			out.Usage.CacheWriteTokens = d.CachedWriteTokens
		}
		if d := r.Usage.CompletionTokensDetails; d != nil {
			out.Usage.ReasoningTokens = d.ReasoningTokens
		}
	}
	return out
}

func imageBlockToMedia(b *schemas.ChatContentBlock) (llm.ContentPart, bool) {
	if b == nil || b.Type != schemas.ChatContentBlockTypeImage || b.ImageURLStruct == nil {
		return llm.ContentPart{}, false
	}
	url := b.ImageURLStruct.URL
	if url == "" {
		return llm.ContentPart{}, false
	}
	if strings.HasPrefix(url, "data:") {
		comma := strings.IndexByte(url, ',')
		if comma < 0 {
			return llm.ContentPart{}, false
		}
		meta, payload := url[len("data:"):comma], url[comma+1:]
		mime := meta
		if semi := strings.IndexByte(meta, ';'); semi >= 0 {
			mime = meta[:semi]
		}
		data, err := base64.StdEncoding.DecodeString(payload)
		if err != nil || len(data) == 0 {
			return llm.ContentPart{}, false
		}
		if mime == "" {
			mime = "image/png"
		}
		return llm.ContentPart{Type: llm.ContentTypeImage, Mime: mime, Data: data}, true
	}
	return llm.ContentPart{Type: llm.ContentTypeImage, URL: url}, true
}

func mapChatChunk(c *schemas.BifrostStreamChunk) *llm.ChatChunk {
	if c == nil {
		return nil
	}
	if c.BifrostError != nil {
		return &llm.ChatChunk{Error: errMsg(c.BifrostError)}
	}
	cr := c.BifrostChatResponse
	if cr == nil {
		return nil
	}
	out := &llm.ChatChunk{}
	if len(cr.Choices) > 0 {
		ch := cr.Choices[0]
		if ch.ChatStreamResponseChoice != nil {
			delta := ch.ChatStreamResponseChoice.Delta
			if delta != nil && delta.Content != nil {
				out.Delta = *delta.Content
			}
			if delta != nil && delta.Reasoning != nil {
				out.ReasoningDelta = *delta.Reasoning
			}
		}
		if ch.FinishReason != nil {
			out.FinishReason = *ch.FinishReason
		}
	}
	out.ToolCallDeltas = toolCallDeltaInfos(c)
	if cr.Usage != nil {
		out.Usage = &llm.Usage{
			PromptTokens:     cr.Usage.PromptTokens,
			CompletionTokens: cr.Usage.CompletionTokens,
			TotalTokens:      cr.Usage.TotalTokens,
		}
		if d := cr.Usage.PromptTokensDetails; d != nil {
			out.Usage.CacheReadTokens = d.CachedReadTokens
			out.Usage.CacheWriteTokens = d.CachedWriteTokens
		}
		if d := cr.Usage.CompletionTokensDetails; d != nil {
			out.Usage.ReasoningTokens = d.ReasoningTokens
		}
	}
	return out
}

func errMsg(b *schemas.BifrostError) string {
	if b == nil {
		return ""
	}
	if b.Error != nil && b.Error.Message != "" {
		return b.Error.Message
	}
	if b.Type != nil {
		return *b.Type
	}
	return "unknown bifrost error"
}

func errUpstreamCode(b *schemas.BifrostError) string {
	if b == nil || b.Error == nil {
		return ""
	}
	if b.Error.Code != nil {
		return *b.Error.Code
	}
	if b.Error.Type != nil {
		return *b.Error.Type
	}
	return ""
}

func errStatusCode(b *schemas.BifrostError) int {
	if b == nil || b.StatusCode == nil {
		return 0
	}
	return *b.StatusCode
}

func httpStatusToGRPCCode(status int) codes.Code {
	switch status {
	case 400, 422:
		return codes.InvalidArgument
	case 401:
		return codes.Unauthenticated
	case 402:
		return codes.FailedPrecondition
	case 403:
		return codes.PermissionDenied
	case 404:
		return codes.NotFound
	case 408:
		return codes.DeadlineExceeded
	case 409:
		return codes.Aborted
	case 429:
		return codes.ResourceExhausted
	case 499:
		return codes.Canceled
	case 500, 502, 503, 504:
		return codes.Unavailable
	case 501:
		return codes.Unimplemented
	}
	if status >= 500 && status < 600 {
		return codes.Unavailable
	}
	return codes.Unknown
}

type errCallContext struct {
	Provider      string
	Model         string
	BYOK          bool
	CorrelationID string
	SessionID     string
	UserID        string
	AgentID       string
	NMessages     int
	NTools        int
}

func errCtxForChat(req *llm.ChatRequest) errCallContext {
	return errCallContext{
		Provider:      req.Provider,
		Model:         req.Model,
		BYOK:          req.BYOK,
		CorrelationID: req.CorrelationID,
		SessionID:     req.SessionID,
		UserID:        req.UserID,
		AgentID:       req.AgentID,
		NMessages:     len(req.Messages),
		NTools:        len(req.Tools),
	}
}

func errCtxForEmbed(req *llm.EmbedRequest) errCallContext {
	return errCallContext{
		Provider: req.Provider,
		Model:    req.Model,
		BYOK:     req.BYOK,
	}
}

func translateError(berr *schemas.BifrostError, ec errCallContext) error {
	statusCode := errStatusCode(berr)
	grpcCode := httpStatusToGRPCCode(statusCode)
	msg := errMsg(berr)
	if msg == "" {
		msg = "unknown bifrost error"
	}

	upstreamCode := errUpstreamCode(berr)
	st := status.New(grpcCode, fmt.Sprintf("bifrost: %s", msg))
	info := &errdetails.ErrorInfo{
		Reason: fmt.Sprintf("%s_%d", ec.Provider, statusCode),
		Domain: "bifrost",
		Metadata: map[string]string{
			"provider":       ec.Provider,
			"model":          ec.Model,
			"status_code":    fmt.Sprintf("%d", statusCode),
			"upstream_code":  upstreamCode,
			"message":        msg,
			"correlation_id": ec.CorrelationID,
			"session_id":     ec.SessionID,
			"user_id":        ec.UserID,
			"agent_id":       ec.AgentID,
		},
	}
	if dst, derr := st.WithDetails(info); derr == nil {
		return dst.Err()
	}
	return st.Err()
}

func (s *Service) logBifrostError(berr *schemas.BifrostError, ec errCallContext, path string) {
	logger := s.cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	statusCode := errStatusCode(berr)
	logger.Error("bifrost.error",
		slog.String("path", path),
		slog.String("provider", ec.Provider),
		slog.String("model", ec.Model),
		slog.Bool("byok", ec.BYOK),
		slog.Int("status_code", statusCode),
		slog.String("grpc_code", httpStatusToGRPCCode(statusCode).String()),
		slog.String("correlation_id", ec.CorrelationID),
		slog.String("session_id", ec.SessionID),
		slog.String("user_id", ec.UserID),
		slog.String("agent_id", ec.AgentID),
		slog.Int("n_messages", ec.NMessages),
		slog.Int("n_tools", ec.NTools),
		slog.String("err", errMsg(berr)),
	)
}

func textEmbeddingInput(texts []string) []schemas.EmbeddingInputItem {
	items := make([]schemas.EmbeddingInputItem, len(texts))
	for i := range texts {
		items[i] = schemas.EmbeddingInputItem{Content: schemas.EmbeddingContent{{Type: schemas.EmbeddingContentPartTypeText, Text: &texts[i]}}}
	}
	return items
}

type runHeader struct {
	name  string
	value []string
}

func runHeaders(cfg Config) []runHeader {
	out := []runHeader{{"X-Runtime-Version", []string{version.Version}}}
	if cfg.Experiment != "" {
		out = append(out, runHeader{"X-Runtime-Experiment", []string{cfg.Experiment}})
		if cfg.ExperimentVariant != "" {
			out = append(out, runHeader{"X-Runtime-Variant", []string{cfg.ExperimentVariant}})
		}
	}
	return out
}

func (s *Service) setRunHeaders(bc *schemas.BifrostContext) {
	hdrs, _ := bc.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	if hdrs == nil {
		return
	}
	for _, h := range s.runHeaders {
		hdrs[h.name] = h.value
	}
}
