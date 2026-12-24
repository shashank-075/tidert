package routes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type ImagesHandler struct {
	Registry        *modal.Registry
	RequestTimeoutS int
	Models          *models.Repo
	Recorder        *usage.Recorder
	Quota           *quota.Engine
	GlobalCost      *globalcost.Tracker
}

type generateRequestPayload struct {
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	N              int    `json:"n,omitempty"`
	Size           string `json:"size,omitempty"`
	Quality        string `json:"quality,omitempty"`
	Style          string `json:"style,omitempty"`
	ResponseFormat string `json:"response_format,omitempty"`
	User           string `json:"user,omitempty"`
}

// Generate handles POST /v1/images/generations. Unlike audio the
// response is small JSON ({data:[{url|b64_json,revised_prompt}]}) but
// the upstream call can be slow (10-30s for DALL-E HD). The handler
// streams progress events via SSE when the client asks for it via
// Accept: text/event-stream; otherwise returns one JSON object.
func (h *ImagesHandler) Generate(w http.ResponseWriter, r *http.Request) {
	var req generateRequestPayload
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_body", err.Error()))
		return
	}
	if strings.TrimSpace(req.Model) == "" || strings.TrimSpace(req.Prompt) == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "model and prompt are required"))
		return
	}

	upstreamCtx, cancel := context.WithTimeout(quota.BilledToTheEnd(r.Context()), time.Duration(h.RequestTimeoutS)*time.Second)
	defer cancel()

	resolved, err := h.Registry.ResolveImage(upstreamCtx, req.Model)
	if err != nil {
		if modal.IsUnsupported(err) {
			writeJSON(w, http.StatusBadRequest, errPayload("model_unsupported", err.Error()))
			return
		}
		writeJSON(w, http.StatusBadRequest, errPayload("model_resolve_failed", err.Error()))
		return
	}

	// SSE branch: stream a single "progress" heartbeat every 5s while
	// we wait on the upstream, then ONE "done" event with the data.
	// Clients that don't ask for SSE get the plain JSON body. The
	// progress heartbeat is keep-alive: it tells the client (and any
	// intermediate proxies) the connection is still live during 30s
	// upstream call.
	if !reserveMedia(w, r, modelsOf(h.Models), req.Model, imageUsage(max(req.N, 1))) {
		return
	}
	accept := r.Header.Get("Accept")
	if strings.Contains(accept, "text/event-stream") {
		h.generateSSE(upstreamCtx, w, r, resolved, req)
		return
	}

	startedAt := time.Now()
	out, err := resolved.Provider.Generate(upstreamCtx, resolved.RealModelID, resolved.APIKey, modal.ImageGenerateRequest{
		Model:          req.Model,
		Prompt:         req.Prompt,
		N:              req.N,
		Size:           req.Size,
		Quality:        req.Quality,
		Style:          req.Style,
		ResponseFormat: req.ResponseFormat,
		User:           req.User,
		BaseURL:        resolved.BaseURL,
	})
	if err != nil {
		writeUpstreamImageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"created": time.Now().Unix(),
		"data":    out.Images,
	})
	h.recordUsage(r.Context(), r, &req, len(out.Images), time.Since(startedAt))
}

// ── Image edits ─────────────────────────────────────────────────

// Edit handles POST /v1/images/edits. OpenAI-compat multipart input:
// `image` (file), optional `mask` (file), `prompt`, `model`, `n`,
// `size`, `response_format`, `user`. Returns JSON with the same
// shape as /v1/images/generations: `{created, data:[{url|b64_json}]}`.
//
// The handler caps the upload at 25 MiB total (OpenAI's own ceiling
// is 4 MiB per file but we let the multipart parser fail with a
// clear error if the upstream rejects).
func (h *ImagesHandler) Edit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(int64(25 * 1024 * 1024)); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_multipart", err.Error()))
		return
	}
	model := strings.TrimSpace(r.FormValue("model"))
	prompt := strings.TrimSpace(r.FormValue("prompt"))
	if model == "" || prompt == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "model and prompt are required"))
		return
	}

	imageFile, imageHeader, err := r.FormFile("image")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_image", "form field 'image' (PNG) required"))
		return
	}
	defer imageFile.Close()
	imageBytes, err := io.ReadAll(imageFile)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("read_error", err.Error()))
		return
	}
	imageName := "image.png"
	if imageHeader != nil && imageHeader.Filename != "" {
		imageName = imageHeader.Filename
	}

	// Mask is optional. When absent, the upstream uses the prompt to
	// auto-detect regions (DALL-E 2 variations-style).
	var maskBytes []byte
	maskName := ""
	if maskFile, maskHeader, merr := r.FormFile("mask"); merr == nil {
		defer maskFile.Close()
		maskBytes, _ = io.ReadAll(maskFile)
		if maskHeader != nil && maskHeader.Filename != "" {
			maskName = maskHeader.Filename
		}
	}

	nVal := 1
	if v := strings.TrimSpace(r.FormValue("n")); v != "" {
		// Best-effort parse; bad ints fall back to 1 instead of 400.
		// The upstream will reject silly values like n=99 with its
		// own clearer error.
		var parsed int
		_, _ = fmt.Sscanf(v, "%d", &parsed)
		if parsed > 0 {
			nVal = parsed
		}
	}

	upstreamCtx, cancel := context.WithTimeout(quota.BilledToTheEnd(r.Context()), time.Duration(h.RequestTimeoutS)*time.Second)
	defer cancel()

	resolved, err := h.Registry.ResolveImageEditor(upstreamCtx, model)
	if err != nil {
		if modal.IsUnsupported(err) {
			writeJSON(w, http.StatusBadRequest, errPayload("model_unsupported", err.Error()))
			return
		}
		writeJSON(w, http.StatusBadRequest, errPayload("model_resolve_failed", err.Error()))
		return
	}

	if !reserveMedia(w, r, modelsOf(h.Models), model, imageUsage(nVal)) {
		return
	}
	startedAt := time.Now()
	out, err := resolved.Editor.Edit(upstreamCtx, resolved.RealModelID, resolved.APIKey, modal.ImageEditRequest{
		Model:          model,
		Prompt:         prompt,
		Image:          imageBytes,
		ImageName:      imageName,
		Mask:           maskBytes,
		MaskName:       maskName,
		N:              nVal,
		Size:           strings.TrimSpace(r.FormValue("size")),
		ResponseFormat: strings.TrimSpace(r.FormValue("response_format")),
		User:           strings.TrimSpace(r.FormValue("user")),
	})
	if err != nil {
		writeUpstreamImageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"created": time.Now().Unix(),
		"data":    out.Images,
	})

	// Edits are billed identically to generations (per-image) — record
	// with kind="image.edit" so observability can split the two.
	h.recordEditUsage(r.Context(), r, model, prompt, len(out.Images), time.Since(startedAt))
}

func (h *ImagesHandler) recordEditUsage(ctx context.Context, r *http.Request, modelAlias, prompt string, nImages int, dur time.Duration) {
	if h.Recorder == nil {
		return
	}
	p, _ := auth.FromContext(r.Context())
	userID := ""
	if p != nil {
		userID = p.UserID
	}
	c := chargeMedia(ctx, modelsOf(h.Models), modelAlias, imageUsage(nImages))
	costUSD := c.charge.Billed
	e := db.UsageEvent{
		UserID:               userID,
		Kind:                 "image.edit",
		PromptTokens:         len(prompt),
		CompletionTokens:     nImages,
		TotalTokens:          nImages,
		EffectiveTokensTotal: nImages,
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
			{Metric: "image_edits", Delta: 1},
			{Metric: "cost_usd", Delta: costUSD},
		})
	}
}

// recordUsage logs one image-generation event to gateway_usage_events,
// updates the org-wide cost tracker, and bumps the per-user quota
// counters. Identical pattern to AudioHandler.recordUsage; we accept
// the duplication so each modality's record shape stays explicit.
func (h *ImagesHandler) recordUsage(ctx context.Context, r *http.Request, req *generateRequestPayload, nImages int, dur time.Duration) {
	if h.Recorder == nil {
		return
	}
	p, _ := auth.FromContext(r.Context())
	userID := ""
	if p != nil {
		userID = p.UserID
	}

	c := chargeMedia(ctx, modelsOf(h.Models), req.Model, imageUsage(nImages))
	costUSD := c.charge.Billed
	e := db.UsageEvent{
		UserID:               userID,
		Kind:                 "image.generate",
		PromptTokens:         len(req.Prompt),
		CompletionTokens:     nImages,
		TotalTokens:          nImages,
		EffectiveTokensTotal: nImages,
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
			{Metric: "cost_usd", Delta: costUSD},
		})
	}
}

func (h *ImagesHandler) generateSSE(ctx context.Context, w http.ResponseWriter, r *http.Request, resolved *modal.ResolvedImage, req generateRequestPayload) {
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	startedAt := time.Now()

	// Heartbeat side-channel — fired off as its own goroutine so we
	// don't poll-and-block while waiting for the upstream call. The
	// channels close cleanly when the upstream returns OR the client
	// disconnects.
	doneC := make(chan struct{})
	resultC := make(chan *modal.ImageGenerateResponse, 1)
	errC := make(chan error, 1)
	go func() {
		out, err := resolved.Provider.Generate(ctx, resolved.RealModelID, resolved.APIKey, modal.ImageGenerateRequest{
			Model:          req.Model,
			Prompt:         req.Prompt,
			N:              req.N,
			Size:           req.Size,
			Quality:        req.Quality,
			Style:          req.Style,
			ResponseFormat: req.ResponseFormat,
			User:           req.User,
		})
		if err != nil {
			errC <- err
		} else {
			resultC <- out
		}
		close(doneC)
	}()

	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := writeSSE(w, "progress", map[string]any{"status": "running"}); err != nil && quota.WalletHoldFrom(r.Context()) == nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		case <-doneC:
			select {
			case out := <-resultC:
				_ = writeSSE(w, "done", map[string]any{
					"created": time.Now().Unix(),
					"data":    out.Images,
				})
				h.recordUsage(r.Context(), r, &req, len(out.Images), time.Since(startedAt))
			case err := <-errC:
				_ = writeSSE(w, "error", map[string]any{
					"detail": err.Error(),
				})
				log.Debug().Err(err).Msg("image gen sse error")
			}
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
	}
}

func writeUpstreamImageError(w http.ResponseWriter, err error) {
	if upErr, ok := modal.AsUpstream(err); ok {
		status := upErr.UpstreamStatus()
		if status >= 400 && status < 500 {
			writeJSON(w, status, errPayload("upstream_error", upErr.UpstreamBody()))
			return
		}
		log.Warn().Int("status", status).Str("body", upErr.UpstreamBody()).Msg("upstream 5xx (image)")
		writeJSON(w, http.StatusBadGateway, errPayload("upstream_unavailable", "provider returned an error"))
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		writeJSON(w, http.StatusGatewayTimeout, errPayload("upstream_timeout", "provider did not respond in time"))
		return
	}
	writeJSON(w, http.StatusBadGateway, errPayload("upstream_failure", err.Error()))
}

// writeSSE writes one SSE message to w. Pooled buffer kept out of the
// hot path for now — image SSE fires ~6 events per request max.
func writeSSE(w io.Writer, event string, payload any) error {
	buf, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	out := "event: " + event + "\ndata: " + string(buf) + "\n\n"
	_, err = w.Write([]byte(out))
	return err
}
