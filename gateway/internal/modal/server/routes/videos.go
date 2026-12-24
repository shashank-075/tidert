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

type VideosHandler struct {
	Registry        *modal.Registry
	RequestTimeoutS int
	Models          *models.Repo
	Recorder        *usage.Recorder
	Quota           *quota.Engine
	GlobalCost      *globalcost.Tracker
}

type videoGenerateRequestPayload struct {
	Model       string         `json:"model"`
	Prompt      string         `json:"prompt"`
	Duration    int            `json:"duration,omitempty"`
	Resolution  string         `json:"resolution,omitempty"`
	AspectRatio string         `json:"aspect_ratio,omitempty"`
	Seed        int            `json:"seed,omitempty"`
	Extra       map[string]any `json:"extra,omitempty"`
}

// Generate handles POST /v1/videos/generations. Unlike images this is
// almost always SSE-flavoured — generation takes 60-180s and the HTTP
// connection has to stay live through the wait. The handler:
//
//  1. Returns JSON immediately if the client doesn't ask for SSE
//     (sync mode for short-form models, e.g. Fal-Veo short clips).
//  2. Otherwise streams `progress` heartbeats every 10s while the
//     upstream is generating, then emits ONE `done` event with the
//     video URL + metadata, then closes.
//
// Either path records the call to gateway_usage_events with
// kind="video.generate" so usage / cost / quota are accounted
// identically to chat + audio + image.
func (h *VideosHandler) Generate(w http.ResponseWriter, r *http.Request) {
	var req videoGenerateRequestPayload
	if err := json.NewDecoder(io.LimitReader(r.Body, 512*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_body", err.Error()))
		return
	}
	if strings.TrimSpace(req.Model) == "" || strings.TrimSpace(req.Prompt) == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "model and prompt are required"))
		return
	}

	upstreamCtx, cancel := context.WithTimeout(quota.BilledToTheEnd(r.Context()), time.Duration(h.RequestTimeoutS)*time.Second)
	defer cancel()

	resolved, err := h.Registry.ResolveVideo(upstreamCtx, req.Model)
	if err != nil {
		if modal.IsUnsupported(err) {
			writeJSON(w, http.StatusBadRequest, errPayload("model_unsupported", err.Error()))
			return
		}
		writeJSON(w, http.StatusBadRequest, errPayload("model_resolve_failed", err.Error()))
		return
	}

	modalReq := modal.VideoGenerateRequest{
		Model:      req.Model,
		Prompt:     req.Prompt,
		Duration:   req.Duration,
		Resolution: req.Resolution,
		AspectRat:  req.AspectRatio,
		Seed:       req.Seed,
		Extra:      req.Extra,
	}

	if !reserveMedia(w, r, modelsOf(h.Models), req.Model, func(models.Model) models.Usage {
		return models.Usage{AudioSeconds: longestVideo(req)}
	}) {
		return
	}

	startedAt := time.Now()
	accept := r.Header.Get("Accept")
	if strings.Contains(accept, "text/event-stream") {
		h.generateSSE(upstreamCtx, w, resolved, modalReq, req.Model, req.Prompt, startedAt, r)
		return
	}

	out, err := resolved.Provider.Generate(upstreamCtx, resolved.RealModelID, resolved.APIKey, modalReq)
	if err != nil {
		writeUpstreamVideoError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"created": time.Now().Unix(),
		"video": map[string]any{
			"url":          out.URL,
			"content_type": out.ContentType,
			"duration_s":   out.DurationS,
			"width":        out.Width,
			"height":       out.Height,
			"seed":         out.Seed,
		},
	})
	h.recordUsage(r.Context(), r, req.Model, req.Prompt, out.DurationS, time.Since(startedAt))
}

const defaultVideoSeconds = 10

// longestVideo is the length asked for, under either name a provider reads.
func longestVideo(req videoGenerateRequestPayload) float64 {
	longest := float64(req.Duration)
	for _, name := range [...]string{"duration", "duration_seconds", "seconds"} {
		var n float64
		if _, err := fmt.Sscanf(fmt.Sprint(req.Extra[name]), "%g", &n); err == nil {
			longest = max(longest, n)
		}
	}
	if longest <= 0 {
		return defaultVideoSeconds
	}
	return longest
}

func (h *VideosHandler) generateSSE(
	ctx context.Context,
	w http.ResponseWriter,
	resolved *modal.ResolvedVideo,
	modalReq modal.VideoGenerateRequest,
	modelAlias, prompt string,
	startedAt time.Time,
	r *http.Request,
) {
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	doneC := make(chan struct{})
	resultC := make(chan *modal.VideoGenerateResponse, 1)
	errC := make(chan error, 1)
	go func() {
		out, err := resolved.Provider.Generate(ctx, resolved.RealModelID, resolved.APIKey, modalReq)
		if err != nil {
			errC <- err
		} else {
			resultC <- out
		}
		close(doneC)
	}()

	// 10s heartbeat — video generation is slow enough that 5s heartbeats
	// would be noise. 10s also matches Cloudflare / typical CDN idle
	// timeouts so we stay below the bar.
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			elapsed := int(time.Since(startedAt).Seconds())
			if err := writeSSE(w, "progress", map[string]any{
				"status":    "running",
				"elapsed_s": elapsed,
			}); err != nil && quota.WalletHoldFrom(r.Context()) == nil {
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
					"video": map[string]any{
						"url":          out.URL,
						"content_type": out.ContentType,
						"duration_s":   out.DurationS,
						"width":        out.Width,
						"height":       out.Height,
						"seed":         out.Seed,
					},
				})
				h.recordUsage(r.Context(), r, modelAlias, prompt, out.DurationS, time.Since(startedAt))
			case err := <-errC:
				_ = writeSSE(w, "error", map[string]any{"detail": err.Error()})
				log.Debug().Err(err).Msg("video gen sse error")
			}
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
	}
}

func (h *VideosHandler) recordUsage(ctx context.Context, r *http.Request, modelAlias, prompt string, durationS float64, latency time.Duration) {
	if h.Recorder == nil {
		return
	}
	p, _ := auth.FromContext(r.Context())
	userID := ""
	if p != nil {
		userID = p.UserID
	}
	c := chargeMedia(ctx, modelsOf(h.Models), modelAlias, func(models.Model) models.Usage { return models.Usage{AudioSeconds: durationS} })
	costUSD := c.charge.Billed
	e := db.UsageEvent{
		UserID:       userID,
		Kind:         "video.generate",
		PromptTokens: len(prompt),
		AudioSeconds: durationS,
		LatencyMS:    latency.Milliseconds(),
		ServedBy:     "gateway-modal-go",
		Attempts:     1,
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
			{Metric: "videos", Delta: 1},
			{Metric: "video_seconds", Delta: durationS},
			{Metric: "cost_usd", Delta: costUSD},
		})
	}
}

func writeUpstreamVideoError(w http.ResponseWriter, err error) {
	if upErr, ok := modal.AsUpstream(err); ok {
		status := upErr.UpstreamStatus()
		if status >= 400 && status < 500 {
			writeJSON(w, status, errPayload("upstream_error", upErr.UpstreamBody()))
			return
		}
		log.Warn().Int("status", status).Str("body", upErr.UpstreamBody()).Msg("upstream 5xx (video)")
		writeJSON(w, http.StatusBadGateway, errPayload("upstream_unavailable", "provider returned an error"))
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		writeJSON(w, http.StatusGatewayTimeout, errPayload("upstream_timeout", "provider did not respond in time"))
		return
	}
	writeJSON(w, http.StatusBadGateway, errPayload("upstream_failure", err.Error()))
}
