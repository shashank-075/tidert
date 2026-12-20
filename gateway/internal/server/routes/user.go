package routes

import (
	"github.com/tidert/tidert/gateway/internal/extension"
	"github.com/tidert/tidert/gateway/internal/server/apiutil"

	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
)

type UserHandler struct {
	Models    *models.Repo
	DB        *db.Pool
	Plans     *quota.Registry
	Quota     *quota.Engine
	MaxDays   int
	PeriodEnd extension.PeriodEnd
}

func (h *UserHandler) ListModels(w http.ResponseWriter, r *http.Request) {
	if h.Models == nil {
		writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": []any{}})
		return
	}
	list, err := h.Models.ListAvailable(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("internal_error", err.Error()))
		return
	}
	// `?view=internal` toggles the enriched shape used by TideRT-native
	// clients (web dashboard, Flutter, internal apps). Adds:
	//   - provider_slug, real_model_id     (which upstream actually serves)
	//   - capabilities {streaming, tools,  derived from kind + metadata
	//     vision, audio_input}
	//   - token_multiplier                 (Copilot-style premium request
	//                                       multiplier; 1.0 = neutral)
	// External SDKs hitting /v1/models without the param keep the
	// OpenRouter-style anonymized shape.
	internalView := r.URL.Query().Get("view") == "internal"
	out := make([]map[string]any, 0, len(list))
	for _, m := range list {
		// SQL guarantees Categories is non-nil (COALESCE → empty array),
		// but pgx may still hand us a Go-side nil on edge cases. Default
		// to []string{} so the JSON renders as `[]`, not `null`.
		cats := m.Categories
		if cats == nil {
			cats = []string{}
		}
		kind := m.Kind
		if kind == "" {
			kind = "chat"
		}
		// Pricing block. Per-1K-token rates surfaced publicly so SDKs
		// can show "this will cost ~$X" before sending. Zero values
		// (unknown) are still emitted: clients shouldn't have to
		// branch on missing fields.
		pricing := map[string]any{
			"input_per_1k":       m.CostPer1KInput,
			"output_per_1k":      m.CostPer1KOutput,
			"cache_read_per_1k":  m.CostPer1KCacheRead,
			"cache_write_per_1k": m.CostPer1KCacheWrite,
			"audio_per_minute":   m.CostPerMinuteAudio,
			"currency":           "USD",
		}
		row := map[string]any{
			"id":      m.Alias,
			"object":  "model",
			"created": 0,
			// All models surface as `owned_by: "tide"` to external
			// clients — the internal provider routing (claude_code,
			// opencode, featherless, openai, …) is gateway-private by
			// default. Matches the OpenRouter / Helicone pattern: the
			// aggregator hides its backend choices unless explicitly
			// asked via ?view=internal. The /admin/models endpoint
			// always exposes the real provider_slug for operator tools.
			"owned_by":           "tide",
			"max_context_tokens": m.MaxContextTokens,
			// max_output_tokens is the per-request output ceiling.
			// 0 = unknown / no cap surfaced. Clients should treat it
			// as advisory; the upstream is still the source of truth.
			"max_output_tokens": m.MaxOutputTokens,
			// TideRT extensions — non-OpenAI clients ignore unknown
			// fields. `kind` is the modality bucket (chat | audio |
			// image | video | realtime | embedding); `categories` is
			// the tier set (free / pro / enterprise) covered by an
			// active credential.
			"kind":       kind,
			"categories": cats,
			"pricing":    pricing,
			// TideRT is itself a provider now: publish the description
			// and the reasoning contract so any client (SDK, daemon, third
			// party) can render + drive the model without hard-coding
			// per-model quirks. All advisory, non-secret.
			"description":        m.Description,
			"supports_reasoning": m.SupportsReasoning,
			"reasoning_type":     reasoningTypeOrNone(m),
			"reasoning_levels":   reasoningLevelsOrEmpty(m),
		}
		if internalView {
			p, hasP := auth.FromContext(r.Context())
			if !hasP || p.IsAdmin() {
				row["provider_slug"] = m.ProviderSlug
				row["real_model_id"] = m.RealModelID
				row["token_multiplier"] = m.TokenMultiplier
			}
			row["capabilities"] = deriveCapabilities(m, kind)
			if repo, ok := m.Metadata["tokenizer_hf_repo"].(string); ok && repo != "" {
				row["tokenizer_hf_repo"] = repo
			}
		}
		out = append(out, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": out})
}

// deriveCapabilities derives client-facing capability flags from a
// model row. `kind` plus the metadata map (admin-editable JSON) drive
// the booleans. Defaults are sensible for the modality: chat models
// support streaming + tools by default; audio aliases support
// audio_input; vision flag is opt-in through metadata.supports_vision
// (no reliable name heuristic across providers).
//
// The flags are advisory — the gateway does NOT enforce them on
// dispatch; they let TideRT-native UIs render appropriate icons
// and feature toggles without round-tripping a separate capability
// endpoint.
// reasoningTypeOrNone normalises the reasoning control style for clients:
// a model that doesn't reason reports "none" regardless of a stale column.
func reasoningTypeOrNone(m models.Model) string {
	if !m.SupportsReasoning {
		return "none"
	}
	if m.ReasoningType == "" {
		return "builtin" // reasons but no declared knob → always-on
	}
	return m.ReasoningType
}

// reasoningLevelsOrEmpty always renders a JSON array (never null) so clients
// can iterate without a nil check.
func reasoningLevelsOrEmpty(m models.Model) []string {
	if m.ReasoningLevels == nil {
		return []string{}
	}
	return m.ReasoningLevels
}

func deriveCapabilities(m models.Model, kind string) map[string]bool {
	supportsStreaming := kind == "chat" || kind == "realtime"
	supportsTools := false
	supportsVision := false
	supportsAudioInput := kind == "audio" || kind == "realtime"
	supportsImageGen := kind == "image"
	supportsVideoGen := kind == "video"

	// Admin overrides via metadata: `{supports_tools: true, supports_vision: true, ...}`.
	if m.Metadata != nil {
		if v, ok := m.Metadata["supports_tools"].(bool); ok {
			supportsTools = v
		} else if kind == "chat" {
			// Chat models default-on for tools - the overwhelming
			// majority of modern providers handle function calling.
			// Admin can opt-out per row via metadata.
			supportsTools = true
		}
		if v, ok := m.Metadata["supports_vision"].(bool); ok {
			supportsVision = v
		}
		if v, ok := m.Metadata["supports_streaming"].(bool); ok {
			supportsStreaming = v
		}
		if v, ok := m.Metadata["supports_audio_input"].(bool); ok {
			supportsAudioInput = v
		}
	} else if kind == "chat" {
		supportsTools = true
	}
	return map[string]bool{
		"streaming":   supportsStreaming,
		"tools":       supportsTools,
		"vision":      supportsVision,
		"audio_input": supportsAudioInput,
		"image_gen":   supportsImageGen,
		"video_gen":   supportsVideoGen,
	}
}

func (h *UserHandler) QuotaMe(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}
	uid := p.UserID
	// Pull plan + override + extra_usage from the in-memory registry
	// snapshot (zero DB IO on the hot path). The registry already cached
	// these in ResolveForUser earlier in the request lifecycle.
	def, planID, _, _, extraRaw := h.Plans.UserPlanSnapshot(r.Context(), uid)

	// Read counters + sticky block from the in-memory engine (zero DB IO).
	// Falls back to the DB-backed loader when the engine isn't wired (tests).
	var counters []map[string]any
	var blocked bool
	var blockInfoOut any
	if h.Quota != nil {
		bs, block := h.Quota.Snapshot(uid)

		metricNames := []string{
			"requests", "tokens_total", "tokens_input", "tokens_output",
			"cost_usd", "messages", "audio_seconds", "transcriptions",
		}

		// `per_cycle` is the subscription budget — its real reset is the
		// billing renewal date (current_period_end), not a calendar boundary
		// (its raw bucket_end is a year-2999 sentinel). Fetch it once if the
		// plan defines any per_cycle limit (or a counter already exists), so we
		// can stamp the right reset even at zero usage. DB hit only when needed.
		needCycle := false
		for _, b := range bs {
			if b.Window == "per_cycle" {
				needCycle = true
				break
			}
		}
		if !needCycle && def != nil {
			for _, mn := range metricNames {
				if m := def.MetricByName(mn); m != nil && m.RuleByWindow("per_cycle") != nil {
					needCycle = true
					break
				}
			}
		}
		var cycleEnd *time.Time
		if needCycle && h.PeriodEnd != nil {
			if end, ok := h.PeriodEnd(r.Context(), uid); ok {
				cycleEnd = &end
			}
		}
		resetFor := func(window string, fallback time.Time) string {
			if window == "per_cycle" && cycleEnd != nil {
				return cycleEnd.UTC().Format(time.RFC3339)
			}
			return fallback.UTC().Format(time.RFC3339)
		}

		counters = make([]map[string]any, 0, len(bs))
		seen := make(map[string]bool, len(bs))
		for _, b := range bs {
			seen[b.Metric+"|"+b.Window] = true
			counters = append(counters, map[string]any{
				"metric":       b.Metric,
				"window":       b.Window,
				"value":        b.Value,
				"bucket_start": b.BucketStart.UTC().Format(time.RFC3339),
				"bucket_end":   resetFor(b.Window, b.BucketEnd),
			})
		}

		// Synthesize a zero-usage entry for every defined limit that has no
		// counter yet, so the client can show a quota's reset date before the
		// first request lands (otherwise a freshly-configured cap shows no date).
		if def != nil {
			now := time.Now().UTC()
			for _, mn := range metricNames {
				m := def.MetricByName(mn)
				if m == nil {
					continue
				}
				for _, win := range quota.Windows {
					rule := m.RuleByWindow(win.Key)
					if rule == nil || rule.Limit <= 0 {
						continue
					}
					if seen[mn+"|"+win.Key] {
						continue
					}
					counters = append(counters, map[string]any{
						"metric":       mn,
						"window":       win.Key,
						"value":        0.0,
						"bucket_start": now.Format(time.RFC3339),
						"bucket_end":   resetFor(win.Key, quota.WindowResetAt(now, win.Key)),
					})
				}
			}
		}
		if block != nil {
			blocked = true
			blockInfoOut = map[string]any{
				"until":  block.BlockedUntil.UTC().Format(time.RFC3339),
				"reason": block.Reason,
				"metric": block.Metric,
				"window": block.Window,
				"limit":  block.Limit,
				"actual": block.Actual,
			}
		}
	} else {
		counters = loadCountersForUser(r.Context(), h.DB, uid)
	}

	var extraUsage any = nil
	if len(extraRaw) > 0 && string(extraRaw) != "{}" {
		var parsed any
		if err := json.Unmarshal(extraRaw, &parsed); err == nil {
			extraUsage = parsed
		}
	}

	// Remaining USD overage wallet — what extra credit the user has left, for
	// their Settings → Usage view. Pure RAM read (zero DB).
	var overageBalance float64
	if h.Quota != nil {
		overageBalance = h.Quota.OverageBalance(uid)
	}

	canRun := true
	if h.Quota != nil {
		blk, _ := h.Quota.CheckWithOverage(r.Context(), uid)
		canRun = blk == nil
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user_id": uid,
		// The plan that actually governs this user. Clients used to read a
		// `plan_tier` attribute carried on the token instead, which is a
		// separate copy: assigning someone a different quota plan left every
		// screen still naming the old one, and the model pickers still gating
		// as if nothing had changed. This is the authority.
		"plan_id":             planID,
		"limits":              def,
		"extra_usage":         extraUsage,
		"overage_balance_usd": overageBalance,
		"can_run":             canRun,
		"usage": map[string]any{
			"user_id":    uid,
			"blocked":    blocked,
			"block_info": blockInfoOut,
			"counters":   counters,
		},
	})
}

func (h *UserHandler) UsageMe(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}
	uid := p.UserID
	days := parseDays(r, 30, h.MaxDays)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit < 1 {
		limit = 5
	}
	if limit > 50 {
		limit = 50
	}
	now := time.Now().UTC()
	start := now.Add(-time.Duration(days) * 24 * time.Hour)

	// Optional app scope: with ?app_id=, every aggregation below is filtered
	// to that app — the reusable primitive that lets any client render
	// per-app usage (timeline, models) instead of the whole account.
	appID := strings.TrimSpace(r.URL.Query().Get("app_id"))

	timeline := []map[string]any{}
	tlArgs := []any{start, uid}
	tlApp := ""
	if appID != "" {
		tlArgs = append(tlArgs, appID)
		tlApp = " AND app_id = $3"
	}
	if rows, err := h.DB.Query(r.Context(), `
		SELECT date_trunc('day', created_at AT TIME ZONE 'UTC')::date AS day,
		       COUNT(*) AS requests,
		       COALESCE(SUM(effective_tokens_total), 0) AS tokens_total,
		       COALESCE(SUM(prompt_tokens), 0) AS tokens_input,
		       COALESCE(SUM(completion_tokens), 0) AS tokens_output,
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost
		FROM gateway_usage_events
		WHERE created_at >= $1 AND user_id = $2`+tlApp+`
		GROUP BY 1 ORDER BY 1
	`, tlArgs...); err == nil {
		defer rows.Close()
		for rows.Next() {
			var d time.Time
			var req, tt, ti, to int64
			var cost float64
			if err := rows.Scan(&d, &req, &tt, &ti, &to, &cost); err == nil {
				timeline = append(timeline, map[string]any{
					"date":          d.Format("2006-01-02"),
					"tokens_total":  tt,
					"tokens_input":  ti,
					"tokens_output": to,
					"requests":      req,
					"cost_usd":      round6(cost),
				})
			}
		}
	}

	byApp := []map[string]any{}
	baArgs := []any{start, uid, limit}
	baApp := ""
	if appID != "" {
		baArgs = append(baArgs, appID)
		baApp = " AND app_id = $4"
	}
	if rows, err := h.DB.Query(r.Context(), `
		SELECT app_id, COUNT(*) AS requests,
		       COALESCE(SUM(effective_tokens_total), 0) AS tokens_total,
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost
		FROM gateway_usage_events
		WHERE created_at >= $1 AND user_id = $2 AND app_id IS NOT NULL`+baApp+`
		GROUP BY app_id ORDER BY cost DESC LIMIT $3
	`, baArgs...); err == nil {
		defer rows.Close()
		for rows.Next() {
			var aid *string
			var req, tt int64
			var cost float64
			if err := rows.Scan(&aid, &req, &tt, &cost); err == nil {
				v := ""
				if aid != nil {
					v = *aid
				}
				byApp = append(byApp, map[string]any{
					"app_id": v, "tokens_total": tt, "requests": req, "cost_usd": round6(cost),
				})
			}
		}
	}

	byModel := []map[string]any{}
	bmArgs := []any{start, uid, limit}
	bmApp := ""
	if appID != "" {
		bmArgs = append(bmArgs, appID)
		bmApp = " AND app_id = $4"
	}
	if rows, err := h.DB.Query(r.Context(), `
		SELECT model, COUNT(*) AS requests,
		       COALESCE(SUM(effective_tokens_total), 0) AS tokens_total,
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost
		FROM gateway_usage_events
		WHERE created_at >= $1 AND user_id = $2`+bmApp+`
		GROUP BY model ORDER BY cost DESC LIMIT $3
	`, bmArgs...); err == nil {
		defer rows.Close()
		for rows.Next() {
			var m *string
			var req, tt int64
			var cost float64
			if err := rows.Scan(&m, &req, &tt, &cost); err == nil {
				v := ""
				if m != nil {
					v = *m
				}
				byModel = append(byModel, map[string]any{
					"model": v, "tokens_total": tt, "requests": req, "cost_usd": round6(cost),
				})
			}
		}
	}

	// Headline totals (same app scope): user-facing counters only — credits,
	// requests, distinct sessions, last activity. No token/latency internals.
	summary := map[string]any{}
	sumArgs := []any{start, uid}
	sumApp := ""
	if appID != "" {
		sumArgs = append(sumArgs, appID)
		sumApp = " AND app_id = $3"
	}
	{
		var requests, sessions int64
		var cost float64
		var lastActive *time.Time
		if err := h.DB.QueryRow(r.Context(), `
			SELECT COUNT(*),
			       COUNT(DISTINCT external_sid) FILTER (WHERE external_sid IS NOT NULL),
			       COALESCE(SUM(total_cost_usd), 0)::float8,
			       MAX(created_at)
			FROM gateway_usage_events
			WHERE created_at >= $1 AND user_id = $2`+sumApp+`
		`, sumArgs...).Scan(&requests, &sessions, &cost, &lastActive); err == nil {
			summary["requests"] = requests
			summary["sessions"] = sessions
			summary["cost_usd"] = round6(cost)
			if lastActive != nil {
				summary["last_active"] = lastActive.Format(time.RFC3339)
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"user_id": uid,
		"window": map[string]any{
			"from": start.Format(time.RFC3339),
			"to":   now.Format(time.RFC3339),
			"days": days,
		},
		"timeline": timeline,
		"by_app":   byApp,
		"by_model": byModel,
		"summary":  summary,
	})
}

func (h *UserHandler) UsageMeApps(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}
	days := parseDays(r, 30, h.MaxDays)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit < 1 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	start := time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour)
	apps := []map[string]any{}
	if rows, err := h.DB.Query(r.Context(), `
		SELECT app_id, COUNT(*) AS requests,
		       COALESCE(SUM(prompt_tokens+completion_tokens), 0) AS tokens_total,
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost,
		       COUNT(DISTINCT external_sid) FILTER (WHERE external_sid IS NOT NULL) AS sessions,
		       COUNT(DISTINCT agent_id) FILTER (WHERE agent_id IS NOT NULL) AS agents,
		       MAX(created_at) AS last_seen
		FROM gateway_usage_events
		WHERE created_at >= $1 AND user_id = $2 AND app_id IS NOT NULL
		GROUP BY app_id ORDER BY cost DESC LIMIT $3
	`, start, p.UserID, limit); err == nil {
		defer rows.Close()
		for rows.Next() {
			var aid *string
			var req, tt, sessions, agents int64
			var cost float64
			var lastSeen *time.Time
			if err := rows.Scan(&aid, &req, &tt, &cost, &sessions, &agents, &lastSeen); err == nil {
				v := ""
				if aid != nil {
					v = *aid
				}
				var lastStr any
				if lastSeen != nil {
					lastStr = lastSeen.Format(time.RFC3339)
				}
				apps = append(apps, map[string]any{
					"app_id":       v,
					"requests":     req,
					"tokens_total": tt,
					"cost_usd":     round6(cost),
					"sessions":     sessions,
					"agents":       agents,
					"last_seen_at": lastStr,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"days":    days,
		"user_id": p.UserID,
		"apps":    apps,
	})
}

func (h *UserHandler) UsageMeForecast(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}
	daysLookback, _ := strconv.Atoi(r.URL.Query().Get("days_lookback"))
	if daysLookback < 1 {
		daysLookback = 7
	}
	if daysLookback > 90 {
		daysLookback = 90
	}
	uid := p.UserID
	now := time.Now().UTC()
	start := now.Add(-time.Duration(daysLookback) * 24 * time.Hour)

	rows, err := h.DB.Query(r.Context(), `
		SELECT date_trunc('day', created_at)::date AS day,
		       COUNT(*) AS requests,
		       COALESCE(SUM(prompt_tokens+completion_tokens), 0) AS tokens,
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost
		FROM gateway_usage_events
		WHERE user_id=$1 AND created_at >= $2
		GROUP BY day ORDER BY day
	`, uid, start)
	series := []map[string]any{}
	totalCost := 0.0
	totalTokens := int64(0)
	totalReqs := int64(0)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var d time.Time
			var req, tk int64
			var c float64
			if err := rows.Scan(&d, &req, &tk, &c); err == nil {
				series = append(series, map[string]any{
					"day": d.Format("2006-01-02"), "requests": req, "tokens": tk, "cost_usd": round6(c),
				})
				totalCost += c
				totalTokens += tk
				totalReqs += req
			}
		}
	}
	daysRemaining := daysRemainingInMonth(now)
	if len(series) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"user_id":                 uid,
			"days_lookback":           daysLookback,
			"daily_avg_cost_usd":      0.0,
			"daily_avg_tokens":        0,
			"daily_avg_requests":      0,
			"month_to_date_cost_usd":  0.0,
			"days_remaining_in_month": daysRemaining,
			"projected_eom_cost_usd":  0.0,
			"series":                  []map[string]any{},
		})
		return
	}
	n := float64(len(series))
	avgCost := totalCost / n
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	var mtd float64
	_ = h.DB.QueryRow(r.Context(), `SELECT COALESCE(SUM(total_cost_usd), 0)::float8 FROM gateway_usage_events WHERE user_id=$1 AND created_at >= $2`, uid, monthStart).Scan(&mtd)
	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":                 uid,
		"days_lookback":           daysLookback,
		"daily_avg_cost_usd":      round6(avgCost),
		"daily_avg_tokens":        int64(float64(totalTokens) / n),
		"daily_avg_requests":      int64(float64(totalReqs) / n),
		"month_to_date_cost_usd":  round6(mtd),
		"days_remaining_in_month": daysRemaining,
		"projected_eom_cost_usd":  round6(mtd + avgCost*float64(daysRemaining)),
		"series":                  series,
	})
}

func (h *UserHandler) UsageMeSessions(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}
	days := parseDays(r, 30, h.MaxDays)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit < 1 {
		limit = 200
	}
	start := time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour)
	sessions := []map[string]any{}
	if rows, err := h.DB.Query(r.Context(), `
		SELECT external_sid,
		       MAX(created_at) AS last_seen_at,
		       MIN(created_at) AS first_seen_at,
		       COUNT(*) AS events,
		       COALESCE(SUM(prompt_tokens), 0) AS prompt_tokens,
		       COALESCE(SUM(completion_tokens), 0) AS completion_tokens,
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost,
		       MAX(app_id) AS app_id,
		       COUNT(DISTINCT agent_id) FILTER (WHERE agent_id IS NOT NULL) AS distinct_agents
		FROM gateway_usage_events
		WHERE user_id=$1 AND external_sid IS NOT NULL AND created_at >= $2
		GROUP BY external_sid
		ORDER BY last_seen_at DESC
		LIMIT $3
	`, p.UserID, start, limit); err == nil {
		defer rows.Close()
		for rows.Next() {
			var sid string
			var events, promptTok, complTok, agents int64
			var firstAt, lastAt time.Time
			var cost float64
			var appID *string
			if err := rows.Scan(&sid, &lastAt, &firstAt, &events, &promptTok, &complTok, &cost, &appID, &agents); err == nil {
				var aid any
				if appID != nil {
					aid = *appID
				}
				sessions = append(sessions, map[string]any{
					"session_id":        sid,
					"last_seen_at":      lastAt.Format(time.RFC3339),
					"first_seen_at":     firstAt.Format(time.RFC3339),
					"events":            events,
					"prompt_tokens":     promptTok,
					"completion_tokens": complTok,
					"cost_usd":          round6(cost),
					"app_id":            aid,
					"distinct_agents":   agents,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":  p.UserID,
		"days":     days,
		"sessions": sessions,
	})
}

// encodeUsageCursor / decodeUsageCursor: opaque keyset cursor over
// (created_at, id) - the same pair the ORDER BY / index use, so paging
// stays index-backed no matter how far back the caller goes. Never
// offset-paginate this table: it keeps every event forever, and OFFSET
// gets slower the deeper you page through years of history.
func encodeUsageCursor(createdAt time.Time, id int64) string {
	raw := fmt.Sprintf("%s|%d", createdAt.UTC().Format(time.RFC3339Nano), id)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeUsageCursor(cursor string) (time.Time, int64, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, 0, false
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 {
		return time.Time{}, 0, false
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, 0, false
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return time.Time{}, 0, false
	}
	return at, id, true
}

// UsageMeRequests returns the caller's individual usage events - every
// request, not aggregated - newest first. Same auth/scope as the rest of
// /v1/usage/*, so it works identically for a JWT session (the web
// dashboard) and an API-key principal (an external client auditing its
// own spend, e.g. from /embed - TideRT itself is an LLM provider now).
//
// Keyset-paginated on (created_at, id), backed by
// idx_gue_user_created(user_id, created_at DESC, id DESC): stays
// index-backed at any page depth, unlike OFFSET which degrades as this
// table's history grows (it is never pruned).
func (h *UserHandler) UsageMeRequests(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}
	if h.DB == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("unavailable", "usage store offline"))
		return
	}

	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit < 1 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	q := r.URL.Query()
	model := strings.TrimSpace(q.Get("model"))
	appID := strings.TrimSpace(q.Get("app_id"))
	sessionID := strings.TrimSpace(q.Get("session_id"))

	args := []any{p.UserID}
	where := "user_id = $1"
	if model != "" {
		args = append(args, model)
		where += fmt.Sprintf(" AND model = $%d", len(args))
	}
	if appID != "" {
		args = append(args, appID)
		where += fmt.Sprintf(" AND app_id = $%d", len(args))
	}
	if sessionID != "" {
		args = append(args, sessionID)
		where += fmt.Sprintf(" AND external_sid = $%d", len(args))
	}
	if cursor := strings.TrimSpace(q.Get("before")); cursor != "" {
		cAt, cID, ok := decodeUsageCursor(cursor)
		if !ok {
			writeJSON(w, http.StatusBadRequest, errPayload("bad_cursor", "invalid before cursor"))
			return
		}
		args = append(args, cAt, cID)
		where += fmt.Sprintf(" AND (created_at, id) < ($%d, $%d)", len(args)-1, len(args))
	}
	// Fetch one extra row purely to know whether a next page exists -
	// never a second query, never OFFSET.
	args = append(args, limit+1)
	limitArg := len(args)

	rows, err := h.DB.Query(r.Context(), `
		SELECT id, created_at, provider, model, agent_id, agent_role, app_id, external_sid,
		       prompt_tokens, completion_tokens, cache_read_tokens, cache_write_tokens,
		       COALESCE(latency_ms, 0), total_cost_usd, COALESCE(served_by, ''),
		       COALESCE(error_class, ''), kind, attempts,
		       COALESCE(error_code, ''), upstream_status, COALESCE(error_detail, '')
		FROM gateway_usage_events
		WHERE `+where+`
		ORDER BY created_at DESC, id DESC
		LIMIT $`+strconv.Itoa(limitArg)+`
	`, args...)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not load usage events"))
		return
	}
	defer rows.Close()

	type rawEvent struct {
		id                                                       int64
		createdAt                                                time.Time
		provider, model, kind, servedBy, errClass                string
		agentID, agentRole, appID, sessionID                     *string
		promptTok, complTok, cacheRead, cacheWrite, latency, att int64
		cost                                                     float64
		errCode, errDetail                                       string
		upstreamStatus                                           *int
	}
	raw := make([]rawEvent, 0, limit+1)
	for rows.Next() {
		var e rawEvent
		if err := rows.Scan(
			&e.id, &e.createdAt, &e.provider, &e.model, &e.agentID, &e.agentRole, &e.appID, &e.sessionID,
			&e.promptTok, &e.complTok, &e.cacheRead, &e.cacheWrite,
			&e.latency, &e.cost, &e.servedBy, &e.errClass, &e.kind, &e.att,
			&e.errCode, &e.upstreamStatus, &e.errDetail,
		); err != nil {
			continue
		}
		raw = append(raw, e)
	}

	hasMore := len(raw) > limit
	if hasMore {
		raw = raw[:limit]
	}

	items := make([]map[string]any, 0, len(raw))
	for _, e := range raw {
		items = append(items, map[string]any{
			"id":                 strconv.FormatInt(e.id, 10),
			"created_at":         e.createdAt.Format(time.RFC3339Nano),
			"provider":           e.provider,
			"model":              e.model,
			"agent_id":           e.agentID,
			"agent_role":         e.agentRole,
			"app_id":             e.appID,
			"session_id":         e.sessionID,
			"prompt_tokens":      e.promptTok,
			"completion_tokens":  e.complTok,
			"cache_read_tokens":  e.cacheRead,
			"cache_write_tokens": e.cacheWrite,
			"latency_ms":         e.latency,
			"cost_usd":           round6(e.cost),
			"served_by":          e.servedBy,
			"error_class":        e.errClass,
			"error_code":         e.errCode,
			"upstream_status":    e.upstreamStatus,
			"error_detail":       e.errDetail,
			"kind":               e.kind,
			"attempts":           e.att,
		})
	}

	resp := map[string]any{
		"user_id":  p.UserID,
		"items":    items,
		"has_more": hasMore,
	}
	if hasMore && len(raw) > 0 {
		last := raw[len(raw)-1]
		resp["next_cursor"] = encodeUsageCursor(last.createdAt, last.id)
	}
	writeJSON(w, http.StatusOK, resp)
}

func loadCountersForUser(ctx context.Context, pool *db.Pool, userID string) []map[string]any {
	out := []map[string]any{}
	if pool == nil {
		return out
	}
	rows, err := pool.Query(ctx, `
		SELECT metric, window_key, value, reset_at
		FROM gateway_quota_counters
		WHERE user_id=$1 AND reset_at > NOW()
		ORDER BY metric, window_key
	`, userID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var metric, windowKey string
		var v float64
		var resetAt time.Time
		if err := rows.Scan(&metric, &windowKey, &v, &resetAt); err == nil {
			window := windowKey
			bucketStart := ""
			parts := strings.SplitN(windowKey, "|", 3)
			if len(parts) == 3 {
				window = parts[1]
				bucketStart = parts[2]
			}
			out = append(out, map[string]any{
				"metric":       metric,
				"window":       window,
				"value":        v,
				"bucket_start": bucketStart,
				"bucket_end":   resetAt.Format(time.RFC3339),
			})
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, code int, payload any) { apiutil.WriteJSON(w, code, payload) }

// pickCostLimit returns the headline cap for the cost_usd metric:
// monthly preferred, falling back to weekly / daily / hourly / minutely
// in that order. Returns 0 if no window has a cap set.
func pickCostLimit(m *quota.Metric) float64 {
	if m == nil {
		return 0
	}
	for _, r := range []*quota.Rule{m.PerMonth, m.PerWeek, m.PerDay, m.PerHour, m.PerMinute} {
		if r != nil && r.Limit > 0 {
			return r.Limit
		}
	}
	return 0
}

// AuthKey reports the auth principal that's currently making requests:
// user_id, email, token type (jwt/api_key), scopes, jti and expiry.
// Mirrors OpenRouter's GET /api/v1/auth/key — clients use it to verify
// "what am I authenticated as?" without round-tripping through the
// auth service.
func (h *UserHandler) AuthKey(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}
	out := map[string]any{
		"user_id":    p.UserID,
		"email":      p.Email,
		"token_type": p.TokenType,
		"scopes":     p.Roles,
	}
	if p.JTI != "" {
		out["jti"] = p.JTI
	}
	if p.ExpiresAt > 0 {
		out["expires_at"] = time.Unix(p.ExpiresAt, 0).UTC().Format(time.RFC3339)
	}
	// Optional admin flag mirrors what /v1/quota/me consumers
	// already check via principal.IsAdmin server-side.
	if p.IsAdmin() {
		out["is_admin"] = true
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

// Credits exposes the caller's remaining cost_usd budget for the
// active billing window. Mirrors OpenRouter's GET /api/v1/credits;
// clients use it for in-app balance widgets ("$X remaining this
// month") without polling the full /v1/quota/me payload.
func (h *UserHandler) Credits(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}
	uid := p.UserID
	resp := map[string]any{
		"total_credits":     nil,
		"total_usage":       0.0,
		"remaining_credits": nil,
	}
	if h.Plans != nil {
		def, planID, _, _, _ := h.Plans.UserPlanSnapshot(r.Context(), uid)
		resp["plan_id"] = planID
		if def != nil && def.CostUSD != nil {
			// Prefer monthly cap as the "total credits" headline; fall
			// back to whichever window is configured.
			lim := pickCostLimit(def.CostUSD)
			if lim > 0 {
				resp["total_credits"] = lim
			}
		}
	}
	if h.Quota != nil {
		bs, _ := h.Quota.Snapshot(uid)
		for _, b := range bs {
			if b.Metric == "cost_usd" {
				resp["total_usage"] = b.Value
				if cred, ok := resp["total_credits"].(float64); ok {
					rem := cred - b.Value
					if rem < 0 {
						rem = 0
					}
					resp["remaining_credits"] = rem
				}
				break
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": resp})
}

// Generation returns metadata for a past chat completion by usage_event
// id. Mirrors OpenRouter's GET /api/v1/generation?id=X: cost, tokens,
// latency, finish_reason, served_by provider. Lets clients audit "what
// did that request cost?" without admin scope.
//
// Privacy: only events owned by the caller are returned. Mismatch =
// 404 (no leak of foreign event IDs).
func (h *UserHandler) Generation(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "id required"))
		return
	}
	if h.DB == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("unavailable", "usage store offline"))
		return
	}
	var (
		evID, provider, model, modelAlias, kind, errClass, servedBy     string
		promptTok, complTok, cacheRead, cacheWrite, latencyMS, attempts int
		cost                                                            float64
		cacheHit                                                        bool
		createdAt                                                       time.Time
		errCode, errDetail                                              string
		upstreamStatus                                                  *int
	)
	err := h.DB.QueryRow(r.Context(), `
		SELECT id::text, user_id,
		       COALESCE(provider, ''),
		       COALESCE(model, ''),
		       COALESCE(model, ''),
		       COALESCE(kind, ''),
		       COALESCE(prompt_tokens, 0),
		       COALESCE(completion_tokens, 0),
		       COALESCE(cache_read_tokens, 0),
		       COALESCE(cache_write_tokens, 0),
		       COALESCE(total_cost_usd, 0),
		       COALESCE(latency_ms, 0),
		       COALESCE(attempts, 1),
		       COALESCE(error_class, ''),
		       COALESCE(served_by, ''),
		       COALESCE(cache_hit, false),
		       created_at,
		       COALESCE(error_code, ''),
		       upstream_status,
		       COALESCE(error_detail, '')
		FROM gateway_usage_events
		WHERE id::text = $1 AND user_id = $2
	`, id, p.UserID).Scan(
		&evID, new(string),
		&provider, &model, &modelAlias, &kind,
		&promptTok, &complTok, &cacheRead, &cacheWrite,
		&cost, &latencyMS, &attempts, &errClass, &servedBy, &cacheHit,
		&createdAt,
		&errCode, &upstreamStatus, &errDetail,
	)
	if err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "generation not found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data": map[string]any{
			"id":                 evID,
			"created_at":         createdAt.UTC().Format(time.RFC3339),
			"provider":           provider,
			"served_by":          servedBy,
			"model":              modelAlias,
			"kind":               kind,
			"prompt_tokens":      promptTok,
			"completion_tokens":  complTok,
			"total_tokens":       promptTok + complTok,
			"cache_read_tokens":  cacheRead,
			"cache_write_tokens": cacheWrite,
			"total_cost":         cost,
			"latency_ms":         latencyMS,
			"attempts":           attempts,
			"cache_hit":          cacheHit,
			"error_class":        errClass,
			"error_code":         errCode,
			"upstream_status":    upstreamStatus,
			"error_detail":       errDetail,
		},
	})
}
