// Package transcribe hosts the OpenAI-compat /v1/audio/transcriptions
// handler in a form reusable across binaries.
//
// History: this logic originally lived only inside gateway-go's
// internal/server/routes/audio.go. When gateway-modal-go was added
// (port :8003, dedicated to audio/image/video), we needed the same
// route there so SDKs pointed at :8003 see a coherent OpenAI surface
// (chat lives elsewhere but every audio modality is unified).
//
// To keep the migration risk-free for the prod gateway-go binary, we
// COPY the handler shape into this package instead of refactoring the
// original in place — gateway-go stays bit-for-bit identical, modal-go
// gets its own mount point that exercises the exact same DB tables
// (gateway_models, gateway_credentials, gateway_usage_events) and the
// exact same quota.Engine instance. A future cleanup phase can fold
// gateway-go's handler into this package once we're certain nothing
// regresses.
package transcribe

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/wire"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/globalcost"
	"github.com/tidert/tidert/gateway/internal/metrics"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/server/apiutil"
	"github.com/tidert/tidert/gateway/internal/usage"
)

const (
	audioSoftLimit          = 25 * 1024 * 1024
	audioHardLimit          = 100 * 1024 * 1024
	bytesPerSecondHeuristic = 16000
)

// Handler is a self-contained POST /v1/audio/transcriptions handler.
// Every field is required for full feature parity with gateway-go's
// original implementation; passing nil for Recorder/Quota/GlobalCost
// is supported (the handler degrades gracefully) for tests and dev
// modes without DB.
type Handler struct {
	Models      *models.Repo
	Credentials *credentials.Repo
	Recorder    *usage.Recorder
	Quota       *quota.Engine
	GlobalCost  *globalcost.Tracker
	HTTPClient  *http.Client
	// ServedBy tags every usage event so observability can tell apart
	// transcriptions handled by gateway-go vs gateway-modal-go. Default
	// "gateway-modal-go" when zero-valued.
	ServedBy string
}

// mode tells the shared handler whether we're transcribing (same-language
// captions, with language hint) or translating to English (no language
// hint, different upstream endpoint, different kind in usage events).
type mode struct {
	upstreamPath string
	kind         string // "transcription" | "translation" — written to gateway_usage_events
	allowLang    bool   // false on translate (OpenAI rejects the field)
}

var (
	modeTranscribe = mode{
		upstreamPath: "/v1/audio/transcriptions",
		kind:         "transcription",
		allowLang:    true,
	}
	modeTranslate = mode{
		upstreamPath: "/v1/audio/translations",
		kind:         "translation",
		allowLang:    false,
	}
)

// Transcribe handles POST /v1/audio/transcriptions. OpenAI-compat
// multipart input: file + model + (optional) language/prompt/
// response_format/temperature. Output shape matches OpenAI verbatim
// (json | text | srt | vtt | verbose_json).
func (h *Handler) Transcribe(w http.ResponseWriter, r *http.Request) {
	h.handleAudio(w, r, modeTranscribe)
}

// Translate handles POST /v1/audio/translations. Same payload as
// Transcribe MINUS the `language` field — Whisper translation always
// outputs English. The handler forwards to OpenAI's
// /v1/audio/translations endpoint and tags the usage event as
// kind="translation" so observability can split the two.
func (h *Handler) Translate(w http.ResponseWriter, r *http.Request) {
	h.handleAudio(w, r, modeTranslate)
}

func (h *Handler) handleAudio(w http.ResponseWriter, r *http.Request, m mode) {
	if err := r.ParseMultipartForm(int64(audioHardLimit + 1024)); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_multipart", err.Error()))
		return
	}
	model := strings.TrimSpace(r.FormValue("model"))
	if model == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "model is required"))
		return
	}
	languages, terms := Hints(r)
	if !m.allowLang {
		languages = nil
	}
	prompt := r.FormValue("prompt")
	responseFormat := r.FormValue("response_format")
	if responseFormat == "" {
		responseFormat = "json"
	}
	tempStr := r.FormValue("temperature")
	var temperature *float64
	if tempStr != "" {
		if f, err := strconv.ParseFloat(tempStr, 64); err == nil {
			temperature = &f
		}
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_file", "form field 'file' required"))
		return
	}
	defer file.Close()

	audioBytes, err := io.ReadAll(file)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("read_error", err.Error()))
		return
	}
	size := len(audioBytes)
	if size == 0 {
		writeJSON(w, http.StatusBadRequest, errPayload("empty_audio_file", "audio file is empty"))
		return
	}
	if size > audioHardLimit {
		writeJSON(w, http.StatusRequestEntityTooLarge, errPayload("audio_too_large",
			fmt.Sprintf("audio_too_large: %dB > %dB", size, audioHardLimit)))
		return
	}

	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}

	if h.Quota != nil {
		if block := h.Quota.CheckBlock(p.UserID); block != nil {
			metrics.QuotaBlocks.WithLabelValues(block.Metric, block.Window).Inc()
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"detail": map[string]any{
					"code":        "quota_exceeded",
					"reason":      block.Reason,
					"metric":      block.Metric,
					"window":      block.Window,
					"limit":       block.Limit,
					"actual":      block.Actual,
					"retry_after": block.BlockedUntil.UTC().Format(time.RFC3339),
				},
			})
			return
		}
	}

	resolved, modelEntry, dispatchErr := h.resolveAudio(r, model)
	if apiutil.WriteIfUnavailable(w, dispatchErr) {
		return
	}
	if dispatchErr != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"detail": map[string]any{
				"code":     "audio_model_not_configured",
				"category": "configuration",
				"model":    model,
				"message":  dispatchErr.Error(),
			},
		})
		return
	}

	filename := "audio.webm"
	if header != nil && header.Filename != "" {
		filename = header.Filename
	}

	if hold := quota.WalletHoldFrom(r.Context()); hold != nil && modelEntry != nil {
		longest := float64(size) / 1000
		if _, outcome := hold.Reserve(r.Context(), longest/60*modelEntry.CostPerMinuteAudio, 0, 0, true); outcome != quota.Reserved {
			quota.WriteWalletRefusal(w, r.Context(), outcome)
			return
		}
	}

	respBody, latencyNS, status, ferr := h.forward(quota.BilledToTheEnd(r.Context()), resolved, audioBytes, filename, model, languages, terms, prompt, "verbose_json", temperature, m)
	if ferr != nil {
		h.record(p.UserID, modelEntry, 0, 0, latencyNS, "upstream_error", attribution(r), m.kind)
		// Forward 4xx verbatim (client bug — bad model, wrong audio
		// format, prompt too long — they need the upstream detail to
		// fix their request). Mask 5xx behind a generic 502 so a leaky
		// upstream error body never reaches the client, matching the
		// behaviour of the speech / image / video / realtime handlers.
		clientStatus := status
		clientBody := errPayload("upstream_error", ferr.Error())
		if status >= 500 {
			clientStatus = http.StatusBadGateway
			clientBody = errPayload("upstream_unavailable", "provider returned an error")
		}
		writeJSON(w, clientStatus, clientBody)
		return
	}

	var parsed map[string]any
	_ = json.Unmarshal(respBody, &parsed)
	duration := extractDuration(parsed)
	if duration <= 0 {
		duration = float64(size) / float64(bytesPerSecondHeuristic)
	}

	cost := 0.0
	if modelEntry != nil && modelEntry.CostPerMinuteAudio > 0 {
		cost = (duration / 60.0) * modelEntry.CostPerMinuteAudio
	}

	h.record(p.UserID, modelEntry, duration, cost, latencyNS, "", attribution(r), m.kind)
	if h.GlobalCost != nil && cost > 0 {
		h.GlobalCost.Record(cost)
	}
	if h.Quota != nil {
		// Both transcriptions and translations contribute to the same
		// audio_seconds budget. We keep them on separate counters too
		// so an admin who wants to cap "translations per day" but not
		// "transcriptions per day" can.
		counterName := "transcriptions"
		if m.kind == "translation" {
			counterName = "translations"
		}
		incs := []quota.Increment{
			{Metric: "requests", Delta: 1},
			{Metric: counterName, Delta: 1},
			{Metric: "audio_seconds", Delta: duration},
		}
		if cost > 0 {
			incs = append(incs, quota.Increment{Metric: "cost_usd", Delta: cost})
		}
		quota.Settle(r.Context(), h.Quota, p.UserID, incs)
	}

	switch responseFormat {
	case "text":
		text, _ := parsed["text"].(string)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(strings.TrimSpace(text)))
	case "srt":
		w.Header().Set("Content-Type", "text/srt")
		_, _ = w.Write([]byte(toSRT(parsed)))
	case "vtt":
		w.Header().Set("Content-Type", "text/vtt")
		_, _ = w.Write([]byte(toVTT(parsed)))
	case "verbose_json":
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(respBody)
	default:
		text, _ := parsed["text"].(string)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"text": strings.TrimSpace(text)})
	}
}

func (h *Handler) resolveAudio(r *http.Request, alias string) (*credentials.Resolved, *models.Model, error) {
	if h.Models == nil {
		return nil, nil, fmt.Errorf("models repo not configured")
	}
	m, err := h.Models.Get(r.Context(), alias)
	if err != nil {
		return nil, nil, fmt.Errorf("audio_model_not_configured: %w", err)
	}
	if h.Credentials == nil {
		return nil, &m, fmt.Errorf("credentials repo not configured")
	}
	resolved, err := h.Credentials.ResolveForProvider(r.Context(), alias, m.ProviderSlug)
	if err != nil {
		return nil, &m, fmt.Errorf("credential not resolved: %w", err)
	}
	return &resolved, &m, nil
}

func (h *Handler) forward(ctx context.Context, resolved *credentials.Resolved, audio []byte, filename, model string, languages, terms []string, prompt, responseFormat string, temperature *float64, m mode) ([]byte, int64, int, error) {
	if resolved != nil && resolved.Compat == SonioxDialect {
		if m.kind != modeTranscribe.kind {
			return nil, 0, http.StatusBadRequest, fmt.Errorf("soniox models transcribe; they do not translate here")
		}
		started := time.Now()
		body, status, err := Soniox(ctx, h.HTTPClient, resolved, SonioxRequest{
			Audio: audio, Filename: filename, Model: cmp.Or(resolved.RealModelID, model), Languages: languages, Prompt: prompt, Terms: terms,
		})
		return body, time.Since(started).Nanoseconds(), status, err
	}
	language, prompt := OpenAIHints(languages, terms, prompt)
	var buf bytes.Buffer
	mp := multipart.NewWriter(&buf)
	part, err := mp.CreateFormFile("file", filename)
	if err != nil {
		return nil, 0, 0, err
	}
	if _, err := part.Write(audio); err != nil {
		return nil, 0, 0, err
	}
	realModel := model
	if resolved != nil && resolved.RealModelID != "" {
		realModel = resolved.RealModelID
	}
	_ = mp.WriteField("model", realModel)
	if language != "" {
		_ = mp.WriteField("language", language)
	}
	if prompt != "" {
		_ = mp.WriteField("prompt", prompt)
	}
	_ = mp.WriteField("response_format", responseFormat)
	if temperature != nil {
		_ = mp.WriteField("temperature", strconv.FormatFloat(*temperature, 'f', -1, 64))
	}
	_ = mp.Close()

	baseURL := "https://api.openai.com"
	if resolved != nil && resolved.BaseURL != "" {
		baseURL = strings.TrimRight(resolved.BaseURL, "/")
	}
	url := baseURL + m.upstreamPath

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &buf)
	if err != nil {
		return nil, 0, 0, err
	}
	req.Header.Set("Content-Type", mp.FormDataContentType())
	if resolved != nil && resolved.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+resolved.APIKey)
	}
	if resolved != nil {
		for k, v := range resolved.DispatchHeader {
			req.Header.Set(k, v)
		}
	}

	client := h.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 120 * time.Second}
	}
	started := time.Now()
	resp, err := client.Do(req)
	latency := time.Since(started).Nanoseconds()
	if err != nil {
		return nil, latency, http.StatusBadGateway, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, latency, http.StatusBadGateway, err
	}
	if resp.StatusCode >= 400 {
		return nil, latency, resp.StatusCode, fmt.Errorf("upstream %d: %s", resp.StatusCode, truncate(string(body), 500))
	}
	return body, latency, resp.StatusCode, nil
}

func (h *Handler) record(userID string, m *models.Model, duration, cost float64, latencyNS int64, errClass string, attr map[string]string, kind string) {
	if h.Recorder == nil {
		return
	}
	provider := ""
	model := ""
	if m != nil {
		provider = m.ProviderSlug
		model = m.Alias
	}
	servedBy := h.ServedBy
	if servedBy == "" {
		servedBy = "gateway-modal-go"
	}
	if kind == "" {
		kind = "transcription"
	}
	e := db.UsageEvent{
		UserID:       userID,
		Provider:     provider,
		Model:        model,
		Kind:         kind,
		AudioSeconds: duration,
		LatencyMS:    latencyNS / int64(time.Millisecond),
		LatencyNS:    latencyNS,
		TotalCostUSD: cost,
		ServedBy:     servedBy,
		Attempts:     1,
	}
	if attr["run_id"] != "" {
		rid := attr["run_id"]
		e.RunID = &rid
	}
	if attr["agent_id"] != "" {
		aid := attr["agent_id"]
		e.AgentID = &aid
	}
	if attr["app_id"] != "" {
		aid := attr["app_id"]
		e.AppID = &aid
	}
	if attr["external_sid"] != "" {
		sid := attr["external_sid"]
		e.ExternalSID = &sid
	}
	if attr["api_key_id"] != "" {
		kid := attr["api_key_id"]
		e.APIKeyID = &kid
	}
	if errClass != "" {
		e.ErrorClass = &errClass
	}
	if cost > 0 {
		e.CostBreakdown = map[string]any{
			provider: map[string]any{"total_usd": cost},
		}
	}
	h.Recorder.Record(e)
	if errClass == "" {
		metrics.ChatRequestsTotal.WithLabelValues(provider, model, kind+"_ok").Inc()
	} else {
		metrics.ChatRequestsTotal.WithLabelValues(provider, model, errClass).Inc()
	}
}

// ── Helpers ────────────────────────────────────────────────────────

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func errPayload(code, reason string) map[string]any {
	return map[string]any{
		"detail": map[string]any{"code": code, "reason": reason},
	}
}

func attribution(r *http.Request) map[string]string {
	m := map[string]string{
		"run_id":       wire.Header(r.Header, "Run-Id"),
		"agent_id":     wire.Header(r.Header, "Agent-Id"),
		"app_id":       wire.Header(r.Header, "App-Id"),
		"external_sid": wire.Header(r.Header, "Session-Id"),
	}
	if p, ok := auth.FromContext(r.Context()); ok && p != nil && p.TokenType == "api_key" && p.JTI != "" {
		m["api_key_id"] = p.JTI
	}
	return m
}

func extractDuration(resp map[string]any) float64 {
	if resp == nil {
		return 0
	}
	if v, ok := resp["duration"]; ok {
		switch n := v.(type) {
		case float64:
			return n
		case int:
			return float64(n)
		case string:
			if f, err := strconv.ParseFloat(n, 64); err == nil {
				return f
			}
		}
	}
	if segs, ok := resp["segments"].([]any); ok && len(segs) > 0 {
		if last, ok := segs[len(segs)-1].(map[string]any); ok {
			if e, ok := last["end"].(float64); ok {
				return e
			}
		}
	}
	return 0
}

func toSRT(resp map[string]any) string {
	segs, ok := resp["segments"].([]any)
	if !ok || len(segs) == 0 {
		return ""
	}
	var out strings.Builder
	for i, raw := range segs {
		seg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		start := asFloat(seg["start"])
		end := asFloat(seg["end"])
		if end <= start {
			end = start + 1
		}
		text := strings.TrimSpace(asString(seg["text"]))
		fmt.Fprintf(&out, "%d\n%s --> %s\n%s\n\n", i+1, srtTS(start), srtTS(end), text)
	}
	return out.String()
}

func toVTT(resp map[string]any) string {
	segs, ok := resp["segments"].([]any)
	if !ok || len(segs) == 0 {
		return "WEBVTT\n\n"
	}
	var out strings.Builder
	out.WriteString("WEBVTT\n\n")
	for _, raw := range segs {
		seg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		start := asFloat(seg["start"])
		end := asFloat(seg["end"])
		if end <= start {
			end = start + 1
		}
		text := strings.TrimSpace(asString(seg["text"]))
		fmt.Fprintf(&out, "%s --> %s\n%s\n\n", vttTS(start), vttTS(end), text)
	}
	return out.String()
}

func srtTS(t float64) string {
	h := int(t / 3600)
	m := int((t - float64(h*3600)) / 60)
	s := int(t - float64(h*3600) - float64(m*60))
	ms := int((t - float64(int(t))) * 1000)
	return fmt.Sprintf("%02d:%02d:%02d,%03d", h, m, s, ms)
}

func vttTS(t float64) string {
	h := int(t / 3600)
	m := int((t - float64(h*3600)) / 60)
	s := int(t - float64(h*3600) - float64(m*60))
	ms := int((t - float64(int(t))) * 1000)
	return fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, ms)
}

func asFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	}
	return 0
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
