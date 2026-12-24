// Package routes wires HTTP handlers for the modal binary. One file
// per modality keeps the per-request flow easy to follow.
package routes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/globalcost"
	"github.com/tidert/tidert/gateway/internal/modal"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/usage"
)

type AudioHandler struct {
	Registry        *modal.Registry
	RequestTimeoutS int
	Models          *models.Repo
	Recorder        *usage.Recorder
	Quota           *quota.Engine
	GlobalCost      *globalcost.Tracker
}

type speechRequestPayload struct {
	Model          string  `json:"model"`
	Input          string  `json:"input"`
	Voice          string  `json:"voice,omitempty"`
	ResponseFormat string  `json:"response_format,omitempty"`
	Speed          float64 `json:"speed,omitempty"`
}

// Speech handles POST /v1/audio/speech. OpenAI-compat input + output:
// the response body is the raw audio bytes streamed back as fast as
// the upstream produces them — io.Copy keeps the per-request memory
// constant regardless of the audio length.
//
// Every successful call is recorded against gateway_usage_events,
// global cost, and per-user quota counters — same machinery as chat.
func (h *AudioHandler) Speech(w http.ResponseWriter, r *http.Request) {
	startedAt := time.Now()
	var req speechRequestPayload
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_body", err.Error()))
		return
	}
	if strings.TrimSpace(req.Model) == "" || strings.TrimSpace(req.Input) == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "model and input are required"))
		return
	}

	upstreamCtx, cancel := context.WithTimeout(quota.BilledToTheEnd(r.Context()), time.Duration(h.RequestTimeoutS)*time.Second)
	defer cancel()

	resolved, err := h.Registry.ResolveAudio(upstreamCtx, req.Model)
	if err != nil {
		if modal.IsUnsupported(err) {
			writeJSON(w, http.StatusBadRequest, errPayload("model_unsupported", err.Error()))
			return
		}
		writeJSON(w, http.StatusBadRequest, errPayload("model_resolve_failed", err.Error()))
		return
	}

	if !reserveMedia(w, r, modelsOf(h.Models), req.Model, func(models.Model) models.Usage { return models.Usage{PromptTokens: len(req.Input)} }) {
		return
	}
	speech, err := resolved.Provider.Speech(upstreamCtx, resolved.RealModelID, resolved.APIKey, modal.AudioSpeechRequest{
		Model:          req.Model,
		Input:          req.Input,
		Voice:          req.Voice,
		ResponseFormat: req.ResponseFormat,
		Speed:          req.Speed,
		BaseURL:        resolved.BaseURL,
	})
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	if speech.Stream != nil {
		defer speech.Stream.Close()
	}

	// Accounted once the provider has answered, even if the caller hangs up
	// while listening. TTS providers bill by character, kept in the "prompt
	// token" price of the model.
	defer func() { h.recordUsage(r.Context(), r, &req, len(req.Input), time.Since(startedAt)) }()

	w.Header().Set("Content-Type", speech.ContentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Modal-Provider", "openai")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		select {
		case <-upstreamCtx.Done():
			break
		default:
		}
		if speech.Stream == nil {
			if len(speech.Data) > 0 {
				_, _ = w.Write(speech.Data)
				if flusher != nil {
					flusher.Flush()
				}
			}
			break
		}
		n, readErr := speech.Stream.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			log.Debug().Err(readErr).Msg("audio stream copy stopped")
			return
		}
	}
}

func (h *AudioHandler) recordUsage(ctx context.Context, r *http.Request, req *speechRequestPayload, chars int, dur time.Duration) {
	if h.Recorder == nil {
		return
	}
	p, _ := auth.FromContext(r.Context())
	userID := ""
	if p != nil {
		userID = p.UserID
	}

	c := chargeMedia(ctx, modelsOf(h.Models), req.Model, func(models.Model) models.Usage { return models.Usage{PromptTokens: chars} })
	costUSD := c.charge.Billed
	e := db.UsageEvent{
		UserID:               userID,
		Kind:                 "audio.speech",
		PromptTokens:         chars,
		CompletionTokens:     0,
		TotalTokens:          chars,
		EffectiveTokensTotal: chars,
		LatencyMS:            dur.Milliseconds(),
		ServedBy:             "gateway-modal-go",
		Attempts:             1,
	}
	c.bill(&e)
	setCaller(&e, r)
	h.Recorder.Record(e)

	if h.GlobalCost != nil && c.charge.Upstream > 0 {
		h.GlobalCost.Record(c.charge.Upstream)
	}
	if h.Quota != nil && userID != "" {
		quota.Settle(r.Context(), h.Quota, userID, []quota.Increment{
			{Metric: "requests", Delta: 1},
			{Metric: "tokens_input", Delta: float64(chars)},
			{Metric: "tokens_total", Delta: float64(chars)},
			{Metric: "cost_usd", Delta: costUSD},
		})
	}
}

func writeUpstreamError(w http.ResponseWriter, err error) {
	if upErr, ok := modal.AsUpstream(err); ok {
		status := upErr.UpstreamStatus()
		// Forward 4xx verbatim (the upstream said "your prompt is bad");
		// mask 5xx behind a generic 502 so the client doesn't have to
		// distinguish "openai down" from "stability down" from
		// "elevenlabs throttled".
		if status >= 400 && status < 500 {
			writeJSON(w, status, errPayload("upstream_error", upErr.UpstreamBody()))
			return
		}
		log.Warn().Int("status", status).Str("body", upErr.UpstreamBody()).Msg("upstream 5xx")
		writeJSON(w, http.StatusBadGateway, errPayload("upstream_unavailable", "provider returned an error"))
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		writeJSON(w, http.StatusGatewayTimeout, errPayload("upstream_timeout", "provider did not respond in time"))
		return
	}
	writeJSON(w, http.StatusBadGateway, errPayload("upstream_failure", err.Error()))
}

// ── Shared utilities (also used by images.go) ─────────────────────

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

// Health is a tiny readiness probe — kept independent of the DB so
// systemd / k8s can distinguish "process up" from "DB up".
type HealthHandler struct{}

func (HealthHandler) Healthz(w http.ResponseWriter, r *http.Request) {
	_ = r
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
