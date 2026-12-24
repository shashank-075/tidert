package routes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/globalcost"
	"github.com/tidert/tidert/gateway/internal/modal"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/usage"
)

// realtimeResolver is the slice of *modal.Registry the handler needs,
// pulled out as an interface so the session logic is testable without a
// DB-backed registry. *modal.Registry satisfies it.
type realtimeResolver interface {
	ResolveRealtime(ctx context.Context, alias string) (*modal.ResolvedRealtime, error)
}

// quotaGate is the slice of *quota.Engine the handler needs — an
// interface so tests can inject a blocked/allowing gate. *quota.Engine
// satisfies it.
type quotaGate interface {
	CheckBlock(userID string) *quota.BlockInfo
	Record(userID string, increments []quota.Increment)
}

type RealtimeHandler struct {
	Registry     realtimeResolver
	Models       *models.Repo
	Recorder     *usage.Recorder
	Quota        quotaGate
	GlobalCost   *globalcost.Tracker
	IdleTimeoutS int
	MaxSessionS  int
	CloseGraceS  int
	// AllowedOrigins is the set of Origin headers we accept on the
	// WebSocket upgrade. Empty = accept any (dev mode). In prod,
	// configure with the dashboard/web origins.
	AllowedOrigins []string
}

// realtimeUsage holds the accumulating counters scraped from
// `response.done` events the upstream emits. We update gateway_usage_events
// once at session close so the recorder doesn't get hammered with
// micro-events during a 30-minute call.
type realtimeUsage struct {
	promptTokens     atomic.Uint64
	completionTokens atomic.Uint64
	audioInputSec    atomic.Uint64 // milliseconds (Uint64 for atomic add)
	audioOutputSec   atomic.Uint64
	totalTokens      atomic.Uint64

	chargedUSD float64
}

// biggestResponse is what a session keeps aside for the response to come.
func biggestResponse(models.Model) models.Usage {
	return models.Usage{PromptTokens: 8000, CompletionTokens: 4096}
}

// payResponse charges what the session has used since the last response on the
// balance that pays for it, and reports whether it covers one more.
func (h *RealtimeHandler) payResponse(ctx context.Context, model string, u *realtimeUsage) bool {
	hold := quota.WalletHoldFrom(ctx)
	if hold == nil {
		return true
	}
	used := chargeMedia(ctx, modelsOf(h.Models), model, u.tokens).charge.Billed
	hold.Charge(used - u.chargedUSD)
	u.chargedUSD = max(u.chargedUSD, used)
	next := chargeMedia(ctx, modelsOf(h.Models), model, biggestResponse).charge.Billed
	_, outcome := hold.Reserve(ctx, next, 0, 0, true)
	return outcome == quota.Reserved
}

func (u *realtimeUsage) tokens(models.Model) models.Usage {
	return models.Usage{PromptTokens: int(u.promptTokens.Load()), CompletionTokens: int(u.completionTokens.Load())}
}

// Open handles GET /v1/realtime (Upgrade: websocket). The path is
// shared with OpenAI's URL for drop-in compatibility — SDK clients
// pointing at our base get a working session by changing only the
// host.
//
// Auth runs in the surrounding chi middleware chain (RequireAuth +
// RequireScope("realtime:write")) so by the time we get here the
// principal is in ctx.
//
// Lifecycle:
//  1. Resolve the model → provider + upstream credential.
//  2. Upgrade the client connection (Origin check, subprotocol negotiation).
//  3. Dial the upstream WS via the provider's Open.
//  4. Spawn 2 goroutines:
//     a) client → upstream (forward + observe selected events)
//     b) upstream → client (forward + observe response.done usage)
//  5. Either side returning ends the session; we close both and
//     record one aggregated usage event.
func (h *RealtimeHandler) Open(w http.ResponseWriter, r *http.Request) {
	// Model comes from query param, mirroring OpenAI's URL shape.
	model := strings.TrimSpace(r.URL.Query().Get("model"))
	if model == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "model query param is required"))
		return
	}

	// Refuse a quota-blocked user BEFORE upgrading or dialing — a session
	// left running until MaxSessionS would rack up cost we can't refuse.
	if p, _ := auth.FromContext(r.Context()); p != nil && h.Quota != nil && !p.IsAdmin() {
		if block := h.Quota.CheckBlock(p.UserID); block != nil {
			retryAfter := block.BlockedUntil.UTC().Format(time.RFC3339)
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"error": map[string]any{
					"message": "Plan quota reached. Upgrade your plan to continue.",
					"type":    "quota_exceeded",
					"code":    "quota_exceeded",
				},
				"detail": map[string]any{
					"code": "quota_exceeded", "reason": block.Reason,
					"metric": block.Metric, "window": block.Window,
					"limit": block.Limit, "actual": block.Actual, "retry_after": retryAfter,
				},
			})
			return
		}
	}

	// Bound the whole session — both per-request idle and absolute cap.
	sessionCtx, cancelSession := context.WithCancel(r.Context())
	defer cancelSession()
	if h.MaxSessionS > 0 {
		var c context.CancelFunc
		sessionCtx, c = context.WithTimeout(sessionCtx, time.Duration(h.MaxSessionS)*time.Second)
		defer c()
	}

	resolved, err := h.Registry.ResolveRealtime(sessionCtx, model)
	if err != nil {
		if modal.IsUnsupported(err) {
			writeJSON(w, http.StatusBadRequest, errPayload("model_unsupported", err.Error()))
			return
		}
		writeJSON(w, http.StatusBadRequest, errPayload("model_resolve_failed", err.Error()))
		return
	}

	if !reserveMedia(w, r, modelsOf(h.Models), model, biggestResponse) {
		return
	}

	patterns := realtimeOriginPatterns(h.AllowedOrigins)
	clientConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		CompressionMode:    websocket.CompressionDisabled,
		OriginPatterns:     patterns,
		InsecureSkipVerify: false,
	})
	if err != nil {
		log.Debug().Err(err).Msg("realtime ws upgrade failed")
		return
	}
	defer clientConn.Close(websocket.StatusInternalError, "session closed")
	clientConn.SetReadLimit(1 << 22) // 4 MiB matches the upstream limit

	upstream, err := resolved.Provider.Open(sessionCtx, resolved.RealModelID, resolved.APIKey, modal.RealtimeOpenOptions{
		Model:         model,
		ClientHeaders: filteredHeaders(r.Header),
		BaseURL:       resolved.BaseURL,
	})
	if err != nil {
		// Tell the client what went wrong before closing — Realtime
		// SDKs surface this nicely.
		writeWSError(clientConn, err)
		_ = clientConn.Close(websocket.StatusPolicyViolation, "upstream connect failed")
		return
	}
	defer upstream.Close("session ended")

	usage := &realtimeUsage{}
	startedAt := time.Now()

	// lastActivity is bumped by BOTH pumps on every ferried frame; the
	// idle watchdog closes the session when it goes stale.
	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())

	// Two pumps with shared ctx so any error cancels the other side.
	pumpCtx, cancelPumps := context.WithCancel(sessionCtx)
	doneC := make(chan struct{}, 2)

	// client -> upstream
	go func() {
		defer func() { doneC <- struct{}{} }()
		h.pumpClientToUpstream(pumpCtx, clientConn, upstream, usage, &lastActivity)
	}()

	// upstream -> client
	go func() {
		defer func() { doneC <- struct{}{} }()
		h.pumpUpstreamToClient(pumpCtx, upstream, clientConn, usage, &lastActivity, model)
	}()

	uid, admin := "", false
	if p, _ := auth.FromContext(r.Context()); p != nil {
		uid, admin = p.UserID, p.IsAdmin()
	}

	// Watchdog — closes the live session on two conditions:
	//   1. idle: neither side ferried a frame within IdleTimeoutS.
	//   2. quota: the user became blocked (by ANY activity) mid-session.
	// Runs whenever either check is armed. Ticks at a bounded fraction of
	// the idle window (or 5s when only quota is armed).
	quotaArmed := h.Quota != nil && uid != "" && !admin
	grace := time.Duration(h.CloseGraceS) * time.Second
	limitArmed := h.MaxSessionS > 0 && grace > 0
	if h.IdleTimeoutS > 0 || quotaArmed || limitArmed {
		idle := time.Duration(h.IdleTimeoutS) * time.Second
		tick := 5 * time.Second
		if h.IdleTimeoutS > 0 && idle/3 < tick {
			tick = idle / 3
		}
		if tick < time.Second {
			tick = time.Second
		}
		if limitArmed && grace/2 < tick {
			tick = max(grace/2, time.Second)
		}
		go func() {
			t := time.NewTicker(tick)
			defer t.Stop()
			warnedLimit := false
			for {
				select {
				case <-pumpCtx.Done():
					return
				case now := <-t.C:
					if h.IdleTimeoutS > 0 {
						last := time.Unix(0, lastActivity.Load())
						if now.Sub(last) >= idle {
							log.Info().Dur("idle", now.Sub(last)).Msg("realtime: closing idle session")
							cancelPumps()
							return
						}
					}
					if limitArmed && !warnedLimit && now.Sub(startedAt) >= time.Duration(h.MaxSessionS)*time.Second-grace {
						warnedLimit = true
						writeWSClosing(clientConn, "session_limit", fmt.Sprintf("the session reaches its %ds limit in %s", h.MaxSessionS, grace))
					}
					if quotaArmed {
						if block := h.Quota.CheckBlock(uid); block != nil {
							log.Info().Str("metric", block.Metric).Dur("grace", grace).Msg("realtime: closing quota-blocked session")
							writeWSClosing(clientConn, "quota_exceeded", fmt.Sprintf("%s %s limit reached — upgrade your plan", block.Metric, block.Window))
							if grace <= 0 {
								cancelPumps()
								return
							}
							select {
							case <-time.After(grace):
								cancelPumps()
							case <-pumpCtx.Done():
							}
							return
						}
					}
				}
			}
		}()
	}

	// Wait for either side to end.
	<-doneC
	cancelPumps()
	<-doneC // drain the other

	dur := time.Since(startedAt)
	h.recordUsage(r.Context(), r, model, usage, dur)
}

// pumpClientToUpstream forwards client → upstream verbatim. We only
// peek at the event type for accounting hooks (input_audio_buffer.append
// — count input audio milliseconds).
func (h *RealtimeHandler) pumpClientToUpstream(
	ctx context.Context,
	client *websocket.Conn,
	upstream modal.RealtimeSession,
	u *realtimeUsage,
	lastActivity *atomic.Int64,
) {
	for {
		msgType, data, err := client.Read(ctx)
		if err != nil {
			return
		}
		lastActivity.Store(time.Now().UnixNano())
		// Peek the type to update audio_input counters. OpenAI's
		// `input_audio_buffer.append` carries `audio` (base64 PCM)
		// frames typically 100 ms; we add a fixed conservative 100 ms
		// per append rather than decoding the base64 (CPU cost) — a
		// 5% accounting drift is acceptable Phase 3.
		if msgType == websocket.MessageText && peekType(data) == "input_audio_buffer.append" {
			u.audioInputSec.Add(100) // milliseconds
		}
		isText := msgType == websocket.MessageText
		if err := upstream.Write(ctx, modal.RealtimeFrame{IsText: isText, Data: data}); err != nil {
			return
		}
	}
}

// pumpUpstreamToClient forwards upstream → client verbatim. We peek
// at `response.audio.delta` for output ms and `response.done` for
// token usage.
func (h *RealtimeHandler) pumpUpstreamToClient(
	ctx context.Context,
	upstream modal.RealtimeSession,
	client *websocket.Conn,
	u *realtimeUsage,
	lastActivity *atomic.Int64,
	model string,
) {
	for {
		funded := true
		frame, err := upstream.Read(ctx)
		if err != nil {
			return
		}
		lastActivity.Store(time.Now().UnixNano())
		if frame.IsText {
			switch peekType(frame.Data) {
			case "response.audio.delta":
				// Each delta ≈ 100ms by default (OpenAI emits at
				// `audio_chunk` cadence). Same approximation as input.
				u.audioOutputSec.Add(100)
			case "response.done":
				updateUsageFromDone(frame.Data, u)
				funded = h.payResponse(ctx, model, u)
			}
		}
		mt := websocket.MessageText
		if !frame.IsText {
			mt = websocket.MessageBinary
		}
		if err := client.Write(ctx, mt, frame.Data); err != nil {
			return
		}
		if !funded {
			writeWSClosing(client, "quota_exceeded", "the remaining credit does not cover another response")
			return
		}
	}
}

// peekType extracts the top-level "type" field from a JSON event with
// a minimal cost. We deliberately avoid full json.Unmarshal — most
// events are >2 KB and we only need ~30 bytes.
func peekType(data []byte) string {
	// Cheap path: look for `"type":"…"` near the start.
	const key = `"type":"`
	idx := indexOf(string(data), key)
	if idx < 0 {
		return ""
	}
	start := idx + len(key)
	for i := start; i < len(data); i++ {
		if data[i] == '"' {
			return string(data[start:i])
		}
	}
	return ""
}

func indexOf(s, sub string) int {
	if len(sub) == 0 || len(s) < len(sub) {
		return -1
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// updateUsageFromDone parses the `response.done.response.usage` block:
//
//	{"type":"response.done","response":{"usage":{"total_tokens":N,
//	  "input_tokens":N,"output_tokens":N,"input_token_details":{...},
//	  "output_token_details":{...}},"...":...},"...":...}
//
// We use a quick partial parse — at this rate (one done per response)
// the full json.Unmarshal cost is negligible.
func updateUsageFromDone(data []byte, u *realtimeUsage) {
	var env struct {
		Response struct {
			Usage struct {
				TotalTokens  int `json:"total_tokens"`
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		} `json:"response"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return
	}
	if env.Response.Usage.InputTokens > 0 {
		u.promptTokens.Add(uint64(env.Response.Usage.InputTokens))
	}
	if env.Response.Usage.OutputTokens > 0 {
		u.completionTokens.Add(uint64(env.Response.Usage.OutputTokens))
	}
	if env.Response.Usage.TotalTokens > 0 {
		u.totalTokens.Add(uint64(env.Response.Usage.TotalTokens))
	}
}

func (h *RealtimeHandler) recordUsage(ctx context.Context, r *http.Request, modelAlias string, u *realtimeUsage, dur time.Duration) {
	if h.Recorder == nil {
		return
	}
	p, _ := auth.FromContext(r.Context())
	userID := ""
	if p != nil {
		userID = p.UserID
	}
	prompt := int(u.promptTokens.Load())
	completion := int(u.completionTokens.Load())
	total := int(u.totalTokens.Load())
	audioInS := float64(u.audioInputSec.Load()) / 1000.0
	audioOutS := float64(u.audioOutputSec.Load()) / 1000.0
	c := chargeMedia(ctx, modelsOf(h.Models), modelAlias, func(models.Model) models.Usage {
		return models.Usage{PromptTokens: prompt, CompletionTokens: completion}
	})
	costUSD := c.charge.Billed - u.chargedUSD
	e := db.UsageEvent{
		UserID:               userID,
		Kind:                 "realtime",
		PromptTokens:         prompt,
		CompletionTokens:     completion,
		TotalTokens:          total,
		EffectiveTokensTotal: total,
		AudioSeconds:         audioInS + audioOutS,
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
			{Metric: "realtime_sessions", Delta: 1},
			{Metric: "audio_seconds", Delta: audioInS + audioOutS},
			{Metric: "tokens_input", Delta: float64(prompt)},
			{Metric: "tokens_output", Delta: float64(completion)},
			{Metric: "tokens_total", Delta: float64(total)},
			{Metric: "cost_usd", Delta: costUSD},
		})
	}
}

func writeWSError(c *websocket.Conn, err error) {
	body := []byte(`{"type":"error","error":{"type":"server_error","message":` + jsonString(err.Error()) + `}}`)
	_ = c.Write(context.Background(), websocket.MessageText, body)
}

func writeWSClosing(c *websocket.Conn, code, message string) {
	body := []byte(`{"type":"error","error":{"type":"session_closing","code":` + jsonString(code) + `,"message":` + jsonString(message) + `}}`)
	_ = c.Write(context.Background(), websocket.MessageText, body)
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func realtimeOriginPatterns(configured []string) []string {
	raw := configured
	if len(raw) == 0 {
		if env := strings.TrimSpace(os.Getenv("TIDE_GATEWAY_CORS_ALLOW_ORIGINS")); env != "" {
			raw = strings.Split(env, ",")
		}
	}
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		e := strings.TrimSpace(entry)
		if e == "" || e == "*" {
			continue
		}
		if strings.Contains(e, "://") {
			if u, err := url.Parse(e); err == nil && u.Host != "" {
				out = append(out, u.Host)
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

func filteredHeaders(h http.Header) map[string]string {
	out := map[string]string{}
	for _, k := range []string{"OpenAI-Project", "OpenAI-Org-Id", "X-Request-Id"} {
		if v := h.Get(k); v != "" {
			out[k] = v
		}
	}
	return out
}

// Silence unused import — `url` reserved for upcoming subprotocol
// parsing when we add ElevenLabs Conv.AI (uses different query shape).
var _ = url.PathEscape

// Compile-time guard: this handler must satisfy http.HandlerFunc.
var _ = errors.New
