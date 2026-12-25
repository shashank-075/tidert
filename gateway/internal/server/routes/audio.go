package routes

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/wire"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/metrics"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/server/apiutil"
	"github.com/tidert/tidert/gateway/internal/transcribe"
	"github.com/tidert/tidert/gateway/internal/usage"
)

const (
	audioSoftLimit          = 25 * 1024 * 1024
	audioHardLimit          = 100 * 1024 * 1024
	bytesPerSecondHeuristic = 16000
)

type AudioHandler struct {
	Models      *models.Repo
	Credentials *credentials.Repo
	Recorder    *usage.Recorder
	Quota       *quota.Engine
	HTTPClient  *http.Client
}

func (h *AudioHandler) Transcriptions(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(int64(audioHardLimit + 1024)); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_multipart", err.Error()))
		return
	}
	model := strings.TrimSpace(r.FormValue("model"))
	if model == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "model is required"))
		return
	}
	languages, terms := transcribe.Hints(r)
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

	if h.Quota != nil && !p.IsAdmin() {
		if block := h.Quota.CheckBlock(p.UserID); block != nil {
			metrics.QuotaBlocks.WithLabelValues(block.Metric, block.Window).Inc()
			retryAfter := block.BlockedUntil.UTC().Format(time.RFC3339)
			// Dual format — see the quota middleware. Structured fields also
			// ride in error.param (JSON string, bifrost-safe) for a future
			// client; nothing consumes it yet and the message stays
			// number-free.
			quotaParam, _ := json.Marshal(map[string]any{
				"metric": block.Metric, "window": block.Window,
				"limit": block.Limit, "actual": block.Actual, "retry_after": retryAfter,
			})
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"error": map[string]any{
					"message": "Plan quota reached. Upgrade your plan to continue.",
					"type":    "quota_exceeded",
					"code":    "quota_exceeded",
					"param":   string(quotaParam),
				},
				"detail": map[string]any{
					"code":        "quota_exceeded",
					"reason":      block.Reason,
					"metric":      block.Metric,
					"window":      block.Window,
					"limit":       block.Limit,
					"actual":      block.Actual,
					"retry_after": retryAfter,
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
		atMost := longest / 60 * modelEntry.CostPerMinuteAudio * max(modelEntry.TokenMultiplier, 1)
		if _, outcome := hold.Reserve(r.Context(), atMost, 0, 0, true); outcome != quota.Reserved {
			quota.WriteWalletRefusal(w, r.Context(), outcome)
			return
		}
	}

	respBody, latencyNS, status, ferr := h.forward(billedToTheEnd(r.Context(), false), resolved, audioBytes, filename, model, languages, terms, prompt, "verbose_json", temperature)
	if ferr != nil {
		h.record(p.UserID, modelEntry, 0, 0, latencyNS, "upstream_error", attribution(r))
		writeJSON(w, status, errPayload("upstream_error", ferr.Error()))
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
		// Apply the model's margin multiplier to audio the same way ComputeCost
		// applies it to tokens, so token_multiplier is the single margin knob
		// across every modality (1.0 = at cost).
		mult := modelEntry.TokenMultiplier
		if mult <= 0 {
			mult = 1
		}
		cost = (duration / 60.0) * modelEntry.CostPerMinuteAudio * mult
	}

	h.record(p.UserID, modelEntry, duration, cost, latencyNS, "", attribution(r))
	if h.Quota != nil && !p.IsAdmin() {
		incs := []quota.Increment{
			{Metric: "requests", Delta: 1},
			{Metric: "transcriptions", Delta: 1},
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

func (h *AudioHandler) resolveAudio(r *http.Request, alias string) (*credentials.Resolved, *models.Model, error) {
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

func (h *AudioHandler) forward(ctx context.Context, resolved *credentials.Resolved, audio []byte, filename, model string, languages, terms []string, prompt, responseFormat string, temperature *float64) ([]byte, int64, int, error) {
	if resolved != nil && resolved.Compat == transcribe.SonioxDialect {
		started := time.Now()
		body, status, err := transcribe.Soniox(ctx, h.HTTPClient, resolved, transcribe.SonioxRequest{
			Audio: audio, Filename: filename, Model: cmp.Or(resolved.RealModelID, model), Languages: languages, Prompt: prompt, Terms: terms,
		})
		return body, time.Since(started).Nanoseconds(), status, err
	}
	language, prompt := transcribe.OpenAIHints(languages, terms, prompt)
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

	// Cloudflare Workers AI does not expose /v1/audio/transcriptions on its
	// OpenAI-compat surface. Whisper lives on the native run endpoint
	// (.../ai/run/<model>) with a JSON body (base64 audio), so branch off to a
	// dedicated adapter that speaks that shape and normalises the response back
	// to the OpenAI verbose_json the caller expects.
	if isCloudflareAI(baseURL) {
		return h.forwardCloudflare(ctx, resolved, audio, realModel, language)
	}

	url := baseURL + "/v1/audio/transcriptions"

	req, err := http.NewRequest(http.MethodPost, url, &buf)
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

// isCloudflareAI reports whether the resolved base URL points at Cloudflare
// Workers AI (its transcription models need the native run endpoint, not the
// OpenAI multipart path).
func isCloudflareAI(baseURL string) bool {
	return strings.Contains(baseURL, "api.cloudflare.com") && strings.Contains(baseURL, "/ai")
}

// forwardCloudflare speaks Cloudflare Workers AI's native Whisper contract and
// returns a body shaped like OpenAI's verbose_json transcription, so the caller
// path (duration extraction, response_format switch, SRT/VTT) is unchanged.
//
// The provider base_url is .../ai/v1 (the OpenAI-compat surface); the native
// run path is .../ai/run/<model>. whisper-large-v3-turbo accepts a JSON body
// with base64 audio and returns { result: { text, words, vtt }, success, ... }.
func (h *AudioHandler) forwardCloudflare(_ interface{ Done() <-chan struct{} }, resolved *credentials.Resolved, audio []byte, realModel, language string) ([]byte, int64, int, error) {
	base := strings.TrimRight(resolved.BaseURL, "/")
	base = strings.TrimSuffix(base, "/v1") // .../ai/v1 -> .../ai
	runURL := base + "/run/" + realModel

	payload := map[string]any{
		"audio": base64.StdEncoding.EncodeToString(audio),
		"task":  "transcribe",
	}
	// Deliberately do NOT forward the caller's `language`: the web client sends
	// the browser UI locale (navigator.language, e.g. "en-US"), which is the
	// listener's locale, not the spoken language — forcing it makes Whisper
	// transcribe every language as English. whisper-large-v3-turbo auto-detects
	// the spoken language reliably, so we let it. (A real per-request language
	// picker could be honoured here later, but the browser locale is not one.)
	_ = language
	reqBody, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, 0, err
	}

	req, err := http.NewRequest(http.MethodPost, runURL, bytes.NewReader(reqBody))
	if err != nil {
		return nil, 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if resolved.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+resolved.APIKey)
	}
	for k, v := range resolved.DispatchHeader {
		req.Header.Set(k, v)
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
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, latency, http.StatusBadGateway, err
	}
	if resp.StatusCode >= 400 {
		return nil, latency, resp.StatusCode, fmt.Errorf("cloudflare %d: %s", resp.StatusCode, truncate(string(raw), 500))
	}

	var cf struct {
		Result struct {
			Text  string `json:"text"`
			Words []struct {
				Word  string  `json:"word"`
				Start float64 `json:"start"`
				End   float64 `json:"end"`
			} `json:"words"`
		} `json:"result"`
		Success bool `json:"success"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &cf); err != nil {
		return nil, latency, http.StatusBadGateway, fmt.Errorf("cloudflare: decode transcription: %w", err)
	}
	if !cf.Success {
		msg := "cloudflare transcription failed"
		if len(cf.Errors) > 0 && cf.Errors[0].Message != "" {
			msg = cf.Errors[0].Message
		}
		return nil, latency, http.StatusBadGateway, fmt.Errorf("%s", msg)
	}

	// Normalise to OpenAI verbose_json. Duration comes from the last word's end
	// timestamp when present (0 lets the caller fall back to its byte heuristic).
	duration := 0.0
	if n := len(cf.Result.Words); n > 0 {
		duration = cf.Result.Words[n-1].End
	}
	text := strings.TrimSpace(cf.Result.Text)
	out := map[string]any{"text": text, "duration": duration}
	if duration > 0 && text != "" {
		out["segments"] = []map[string]any{{"id": 0, "start": 0.0, "end": duration, "text": text}}
	} else {
		out["segments"] = []any{}
	}
	ob, err := json.Marshal(out)
	if err != nil {
		return nil, latency, http.StatusBadGateway, err
	}
	return ob, latency, resp.StatusCode, nil
}

func (h *AudioHandler) record(userID string, m *models.Model, duration, cost float64, latencyNS int64, errClass string, attr map[string]string) {
	if h.Recorder == nil {
		return
	}
	provider := ""
	model := ""
	if m != nil {
		provider = m.ProviderSlug
		model = m.Alias
	}
	e := db.UsageEvent{
		UserID:       userID,
		Provider:     provider,
		Model:        model,
		Kind:         "transcription",
		AudioSeconds: duration,
		LatencyMS:    latencyNS / int64(time.Millisecond),
		LatencyNS:    latencyNS,
		TotalCostUSD: cost,
		ServedBy:     provider,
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
		metrics.ChatRequestsTotal.WithLabelValues(provider, model, "transcription_ok").Inc()
	} else {
		metrics.ChatRequestsTotal.WithLabelValues(provider, model, errClass).Inc()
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

func init() {
	_ = log.Logger
}
