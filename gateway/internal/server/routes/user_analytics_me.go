package routes

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/rs/zerolog/log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/auth"
)

func requireUserPrincipal(w http.ResponseWriter, r *http.Request) (string, bool) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil || p.UserID == "" {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "no principal"))
		return "", false
	}
	return p.UserID, true
}

var allowedUserPivotDims = map[string]string{
	"app_id":   "app_id",
	"agent_id": "agent_id",
	"model":    "model",
	"day":      "date_trunc('day', created_at)::text",
	"hour":     "date_trunc('hour', created_at)::text",
	"week":     "date_trunc('week', created_at)::text",
	"month":    "date_trunc('month', created_at)::text",
}

var allowedUserPivotValues = map[string]string{
	"requests":       "COUNT(*)",
	"tokens_total":   "COALESCE(SUM(prompt_tokens+completion_tokens), 0)",
	"tokens_input":   "COALESCE(SUM(prompt_tokens), 0)",
	"tokens_output":  "COALESCE(SUM(completion_tokens), 0)",
	"cost_usd":       "COALESCE(SUM(total_cost_usd), 0)",
	"avg_latency_ms": "COALESCE(AVG(COALESCE(CAST(latency_ns AS DOUBLE PRECISION) / 1000000, latency_ms)), 0)",
	"errors":         "COUNT(*) FILTER (WHERE error_class IS NOT NULL AND error_class != 'cache_hit')",
	"cache_hits":     "COUNT(*) FILTER (WHERE cache_hit)",
}

func scrubUsageDetailEventForUser(e usageDetailEvent) map[string]any {
	return map[string]any{
		"id":                 strconv.FormatInt(e.id, 10),
		"ts":                 e.ts.Format(time.RFC3339Nano),
		"user_id":            e.userID,
		"app_id":             ptrStr(e.appID),
		"agent_id":           ptrStr(e.agentID),
		"run_id":             ptrStr(e.runID),
		"session_id":         ptrStr(e.sessionID),
		"provider":           nil,
		"model":              e.model,
		"served_by":          "",
		"kind":               e.kind,
		"prompt_tokens":      e.promptTok,
		"completion_tokens":  e.complTok,
		"cost_usd":           round6(e.cost),
		"latency_ms":         e.latency,
		"error_class":        ptrStr(e.errCls),
		"error_code":         ptrStr(e.errCode),
		"upstream_status":    nil,
		"error_detail":       nil,
		"attempts":           1,
		"failover_trail":     nil,
		"truncated_dropped":  e.truncatedDropped,
		"cache_hit":          e.cacheHit,
		"cache_read_tokens":  e.cacheRead,
		"cache_write_tokens": e.cacheWrite,
		"agent_role":         ptrStr(e.agentRole),
		"trace_id":           ptrStr(e.traceID),
		"usage_source":       e.usageSource,
	}
}

func (h *UserHandler) modelWindowForEvents(ctx context.Context, events []usageDetailEvent) int64 {
	counts := map[string]int{}
	main := ""
	for _, e := range events {
		if backgroundRoles[roleOf(e)] {
			continue
		}
		counts[e.model]++
		if counts[e.model] > counts[main] {
			main = e.model
		}
	}
	if main == "" || h.DB == nil {
		return 0
	}
	var w *int64
	if err := h.DB.QueryRow(ctx, `SELECT max_context_tokens FROM gateway_models WHERE alias = $1 AND archived_at IS NULL LIMIT 1`, main).Scan(&w); err != nil || w == nil {
		return 0
	}
	return *w
}

func (h *UserHandler) sessionRuntimeEventsForUser(ctx context.Context, uid, sid string, limit int) []runtimeEvent {
	out := []runtimeEvent{}
	rows, err := h.DB.Query(ctx, `
		SELECT trace_id, events
		FROM gateway_trace_spans
		WHERE owner_id = $1 AND (session_id = $2 OR session_id LIKE $3 ESCAPE '\') AND events IS NOT NULL
		ORDER BY start_ns ASC
		LIMIT $4
	`, uid, sid, subSessionPattern(sid), limit)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var traceID string
		var raw *string
		if rows.Scan(&traceID, &raw) != nil || raw == nil {
			continue
		}
		var evs []struct {
			Name       string         `json:"name"`
			TimeNs     int64          `json:"time_ns"`
			Attributes map[string]any `json:"attributes"`
		}
		if json.Unmarshal([]byte(*raw), &evs) != nil {
			continue
		}
		for _, e := range evs {
			if !sessionRuntimeEventNames[e.Name] {
				continue
			}
			values := map[string]float64{}
			for k, v := range e.Attributes {
				f, ok := v.(float64)
				if !ok {
					if b, isBool := v.(bool); isBool && b {
						f, ok = 1, true
					}
				}
				if ok {
					values[k[strings.Index(k, ".")+1:]] = f
				}
			}
			t := time.Unix(0, e.TimeNs).UTC()
			out = append(out, runtimeEvent{Name: e.Name, At: t.Format(time.RFC3339Nano), TraceID: traceID, Values: values, at: t})
		}
	}
	return out
}

func (h *UserHandler) UsageMeSummary(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	now := time.Now().UTC()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	win, label := window{From: monthStart, To: now, Open: true}, "month_to_date"
	if q := r.URL.Query(); q.Get("from") != "" || q.Get("to") != "" || q.Get("days") != "" || q.Get("hours") != "" {
		var okW bool
		if win, okW = mustWindow(w, r, 30, h.MaxDays); !okW {
			return
		}
		label = "period"
	}
	var requests, tokens, cacheRead, cacheWrite, promptTotal, completionTotal, transcriptions, estimated, cacheable int64
	var audioSecs, audioCost, billed float64
	if err := h.DB.QueryRow(r.Context(), `
		SELECT
			COUNT(*),
			COALESCE(SUM(prompt_tokens + completion_tokens), 0),
			COALESCE(SUM(cache_read_tokens), 0),
			COALESCE(SUM(cache_write_tokens), 0),
			COALESCE(SUM(prompt_tokens), 0),
			COALESCE(SUM(completion_tokens), 0),
			COALESCE(SUM(audio_seconds), 0)::float8,
			COUNT(*) FILTER (WHERE kind='transcription'),
			COALESCE(SUM(total_cost_usd) FILTER (WHERE kind='transcription'), 0)::float8,
			COALESCE(SUM(total_cost_usd), 0)::float8,
			COUNT(*) FILTER (WHERE usage_source = 'estimate'),
			COALESCE(SUM(prompt_tokens) FILTER (WHERE kind IS DISTINCT FROM 'decision'), 0)
		FROM gateway_usage_events
		WHERE user_id = $1 AND created_at >= $2 AND created_at < $3
	`, uid, win.From, win.Until()).Scan(&requests, &tokens, &cacheRead, &cacheWrite, &promptTotal, &completionTotal, &audioSecs, &transcriptions, &audioCost, &billed, &estimated, &cacheable); err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not load usage summary")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not load usage summary"))
		return
	}
	hit := 0.0
	if cacheable > 0 {
		hit = float64(cacheRead) / float64(cacheable)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"window": map[string]any{
			"from":  win.From.Format(time.RFC3339),
			"to":    win.To.Format(time.RFC3339),
			"label": label,
		},
		"active_users": 1,
		"totals": map[string]any{
			"requests":           float64(requests),
			"tokens_total":       float64(tokens),
			"tokens_input":       float64(promptTotal),
			"tokens_output":      float64(completionTotal),
			"estimated_requests": float64(estimated),
			"cost_usd":           billed,
			"billed_usd":         billed,
			"cache_read_tokens":  float64(cacheRead),
			"cache_write_tokens": float64(cacheWrite),
			"cache_hit_rate":     round4(hit),
			"audio_seconds":      round2(audioSecs),
			"audio_minutes":      round4(audioSecs / 60.0),
			"transcriptions":     float64(transcriptions),
			"audio_cost_usd":     round6(audioCost),
		},
	})
}

func (h *UserHandler) UsageMeTimeline(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	metric := r.URL.Query().Get("metric")
	if metric == "" {
		metric = "cost_usd"
	}
	win, okW := mustWindow(w, r, 30, h.MaxDays)
	if !okW {
		return
	}
	colExpr := metricColumn(metric)
	if colExpr == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_metric", "unknown_metric: "+metric))
		return
	}
	start := win.From.Truncate(24 * time.Hour)
	if !win.Custom {
		start = win.To.Truncate(24*time.Hour).AddDate(0, 0, -(win.Days() - 1))
	}
	days := max(1, int(win.To.Sub(start).Hours()/24+0.999))
	rows, err := h.DB.Query(r.Context(), `
		SELECT date_trunc('day', created_at AT TIME ZONE 'UTC')::date AS day, `+colExpr+` AS value
		FROM gateway_usage_events
		WHERE user_id = $1 AND created_at >= $2 AND created_at < $3
		GROUP BY 1 ORDER BY 1
	`, uid, start, win.Until())
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not load usage timeline")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not load usage timeline"))
		return
	}
	defer rows.Close()
	byDay := map[string]float64{}
	for rows.Next() {
		var day time.Time
		var v float64
		if err := rows.Scan(&day, &v); err == nil {
			byDay[day.Format("2006-01-02")] = v
		}
	}
	series := make([]map[string]any, 0, days)
	for i := 0; i < days; i++ {
		d := start.AddDate(0, 0, i).Format("2006-01-02")
		series = append(series, map[string]any{"date": d, "value": round6(byDay[d])})
	}
	writeJSON(w, http.StatusOK, map[string]any{"metric": metric, "days": days, "series": series})
}

func (h *UserHandler) UsageMeTimelineStacked(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	win, okW := mustWindow(w, r, 14, h.MaxDays)
	if !okW {
		return
	}
	days := win.Days()
	dim := r.URL.Query().Get("dimension")
	if dim == "" {
		dim = r.URL.Query().Get("dim")
	}
	if dim == "" || dim == "provider" || dim == "served_by" {
		dim = "model"
	}
	if dim != "model" && dim != "app_id" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_dim", "dim must be model|app_id"))
		return
	}
	metric := r.URL.Query().Get("metric")
	if metric == "" {
		metric = "tokens_total"
	}
	colExpr := metricColumn(metric)
	if colExpr == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_metric", "unknown_metric: "+metric))
		return
	}
	start := win.From.Truncate(24 * time.Hour)
	if !win.Custom {
		start = win.To.Truncate(24*time.Hour).AddDate(0, 0, -(days - 1))
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT date_trunc('day', created_at AT TIME ZONE 'UTC')::date AS day,
		       COALESCE(`+dim+`, 'unknown') AS dim,
		       `+colExpr+` AS value
		FROM gateway_usage_events
		WHERE user_id = $1 AND created_at >= $2 AND created_at < $3
		GROUP BY 1, 2 ORDER BY 1, 2
	`, uid, start, win.Until())
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not load stacked timeline")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not load stacked timeline"))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	dims := map[string]bool{}
	for rows.Next() {
		var day time.Time
		var dimVal string
		var v float64
		if err := rows.Scan(&day, &dimVal, &v); err == nil {
			out = append(out, map[string]any{"date": day.Format("2006-01-02"), "dimension": dimVal, "value": round6(v)})
			dims[dimVal] = true
		}
	}
	topDims := make([]string, 0, len(dims))
	for d := range dims {
		topDims = append(topDims, d)
	}
	sort.Strings(topDims)
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "dimension": dim, "metric": metric, "series": out, "top_dimensions": topDims})
}

func (h *UserHandler) UsageMeTopModels(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	win, okW := mustWindow(w, r, 30, h.MaxDays)
	if !okW {
		return
	}
	limit, okL := mustLimit(w, r, 20, 100)
	if !okL {
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT model,
		       COUNT(*) AS requests,
		       COUNT(*) FILTER (WHERE kind='transcription') AS transcriptions,
		       COALESCE(SUM(prompt_tokens+completion_tokens), 0) AS tokens_total,
		       COALESCE(SUM(prompt_tokens), 0) AS tokens_input,
		       COALESCE(SUM(completion_tokens), 0) AS tokens_output,
		       COALESCE(SUM(cache_read_tokens), 0) AS cache_read,
		       COALESCE(SUM(cache_write_tokens), 0) AS cache_write,
		       COALESCE(SUM(audio_seconds), 0)::float8 AS audio_seconds,
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost_usd
		FROM gateway_usage_events
		WHERE user_id = $1 AND created_at >= $2 AND created_at < $3
		GROUP BY model
		ORDER BY tokens_total DESC, audio_seconds DESC
		LIMIT $4
	`, uid, win.From, win.Until(), limit)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not load top models")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not load top models"))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var modelN *string
		var requests, trans, tt, ti, to, cr, cw int64
		var audio, cost float64
		if err := rows.Scan(&modelN, &requests, &trans, &tt, &ti, &to, &cr, &cw, &audio, &cost); err != nil {
			continue
		}
		m := "unknown"
		if modelN != nil {
			m = *modelN
		}
		hit := 0.0
		if ti > 0 {
			hit = float64(cr) / float64(ti)
		}
		out = append(out, map[string]any{
			"model":              m,
			"provider":           "",
			"requests":           requests,
			"transcriptions":     trans,
			"tokens_total":       tt,
			"tokens_input":       ti,
			"tokens_output":      to,
			"cache_read_tokens":  cr,
			"cache_write_tokens": cw,
			"cache_hit_rate":     round4(hit),
			"audio_seconds":      round2(audio),
			"audio_minutes":      round4(audio / 60),
			"cost_usd":           round6(cost),
			"users":              1,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": win.Days(), "models": out})
}

func (h *UserHandler) UsageMeByMonth(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	months, _ := strconv.Atoi(r.URL.Query().Get("months"))
	if months <= 0 || months > 24 {
		months = 6
	}
	now := time.Now().UTC()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -(months - 1), 0)
	rows, err := h.DB.Query(r.Context(), `
		SELECT date_trunc('month', created_at)::date AS m,
		       COUNT(*) AS requests,
		       COALESCE(SUM(prompt_tokens+completion_tokens), 0) AS tokens,
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost
		FROM gateway_usage_events
		WHERE user_id = $1 AND created_at >= $2
		GROUP BY m ORDER BY m
	`, uid, start)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not load monthly usage")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not load monthly usage"))
		return
	}
	defer rows.Close()
	byMonth := map[string]map[string]any{}
	for rows.Next() {
		var m time.Time
		var req, tk int64
		var cost float64
		if err := rows.Scan(&m, &req, &tk, &cost); err == nil {
			key := m.Format("2006-01-02")
			byMonth[key] = map[string]any{"month": key, "requests": req, "tokens_total": tk, "cost_usd": round6(cost), "active_users": 1}
		}
	}
	series := []map[string]any{}
	for cursor := start; !cursor.After(now); cursor = cursor.AddDate(0, 1, 0) {
		key := cursor.Format("2006-01-02")
		if v, ok := byMonth[key]; ok {
			series = append(series, v)
		} else {
			series = append(series, map[string]any{"month": key, "requests": 0, "tokens_total": 0, "cost_usd": 0.0, "active_users": 0})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"months": months, "series": series})
}

func (h *UserHandler) UsageMeLatencyStats(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	win, okW := mustWindow(w, r, 7, h.MaxDays)
	if !okW {
		return
	}
	rows, err := h.DB.Query(r.Context(), latencyStatsSQL("model", "user_id = $1 AND created_at >= $2 AND created_at < $3"), uid, win.From, win.Until())
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not load latency stats")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not load latency stats"))
		return
	}
	out := scanLatencyStats(rows, "model", "provider")
	writeJSON(w, http.StatusOK, map[string]any{"days": win.Days(), "providers": out})
}

func (h *UserHandler) UsageMeErrorBreakdown(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	win, okW := mustWindow(w, r, 7, h.MaxDays)
	if !okW {
		return
	}
	var total int64
	_ = h.DB.QueryRow(r.Context(), `SELECT COUNT(*) FROM gateway_usage_events WHERE user_id = $1 AND created_at >= $2 AND created_at < $3`, uid, win.From, win.Until()).Scan(&total)
	rows, err := h.DB.Query(r.Context(), `
		SELECT model, error_class, COUNT(*) AS errors
		FROM gateway_usage_events
		WHERE user_id = $1 AND created_at >= $2 AND created_at < $3 AND error_class IS NOT NULL AND error_class <> ''
		GROUP BY model, error_class ORDER BY errors DESC LIMIT 100
	`, uid, win.From, win.Until())
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not load error breakdown")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not load error breakdown"))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var modelN, ec *string
		var count int64
		if err := rows.Scan(&modelN, &ec, &count); err == nil {
			mname, ename := "unknown", ""
			if modelN != nil {
				mname = *modelN
			}
			if ec != nil {
				ename = *ec
			}
			out = append(out, map[string]any{"provider": mname, "model": mname, "error_class": ename, "count": count})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": win.Days(), "total_requests": total, "errors": out})
}

func (h *UserHandler) UsageMeHourlyHeatmap(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	win, okW := mustWindow(w, r, 30, h.MaxDays)
	if !okW {
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT EXTRACT(DOW FROM created_at AT TIME ZONE 'UTC')::int AS dow,
		       EXTRACT(HOUR FROM created_at AT TIME ZONE 'UTC')::int AS hour,
		       COUNT(*) AS n,
		       COALESCE(SUM(prompt_tokens+completion_tokens), 0)::int8 AS tokens
		FROM gateway_usage_events
		WHERE user_id = $1 AND created_at >= $2 AND created_at < $3
		GROUP BY 1, 2 ORDER BY 1, 2
	`, uid, win.From, win.Until())
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not load heatmap")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not load heatmap"))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var dow, hour int
		var n, tk int64
		if err := rows.Scan(&dow, &hour, &n, &tk); err == nil {
			out = append(out, map[string]any{"dow": dow, "hour": hour, "requests": n, "tokens": tk})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": win.Days(), "cells": out})
}

func (h *UserHandler) UsageMeCacheStats(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	win, okW := mustWindow(w, r, 7, h.MaxDays)
	if !okW {
		return
	}
	var total, hits int64
	_ = h.DB.QueryRow(r.Context(), `
		SELECT COUNT(*), COUNT(*) FILTER (WHERE cache_hit)
		FROM gateway_usage_events WHERE user_id = $1 AND created_at >= $2 AND created_at < $3
	`, uid, win.From, win.Until()).Scan(&total, &hits)
	rate := 0.0
	if total > 0 {
		rate = float64(hits) / float64(total)
	}
	rows, _ := h.DB.Query(r.Context(), `
		SELECT date_trunc('day', created_at)::date AS day,
		       COUNT(*) AS total,
		       COUNT(*) FILTER (WHERE cache_hit) AS hits
		FROM gateway_usage_events
		WHERE user_id = $1 AND created_at >= $2 AND created_at < $3
		GROUP BY day ORDER BY day
	`, uid, win.From, win.Until())
	timeline := []map[string]any{}
	if rows != nil {
		defer rows.Close()
		for rows.Next() {
			var day time.Time
			var t, hh int64
			if err := rows.Scan(&day, &t, &hh); err == nil {
				rr := 0.0
				if t > 0 {
					rr = float64(hh) / float64(t)
				}
				timeline = append(timeline, map[string]any{"day": day.Format("2006-01-02"), "total": t, "hits": hh, "hit_rate": round4(rr)})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"days":           win.Days(),
		"total_requests": total,
		"cache_hits":     hits,
		"hit_rate":       round4(rate),
		"timeline":       timeline,
	})
}

func (h *UserHandler) UsageMeByApp(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	win, okW := mustWindow(w, r, 30, h.MaxDays)
	if !okW {
		return
	}
	limit, okL := mustLimit(w, r, 50, 200)
	if !okL {
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT app_id, COUNT(*) AS requests,
		       COALESCE(SUM(prompt_tokens+completion_tokens), 0) AS tokens_total,
		       COALESCE(SUM(prompt_tokens), 0) AS tokens_input,
		       COALESCE(SUM(completion_tokens), 0) AS tokens_output,
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost,
		       COUNT(DISTINCT agent_id) FILTER (WHERE agent_id IS NOT NULL) AS agents,
		       COUNT(DISTINCT external_sid) FILTER (WHERE external_sid IS NOT NULL) AS sessions,
		       AVG(COALESCE(CAST(latency_ns AS DOUBLE PRECISION) / 1000000, latency_ms)) AS avg_lat,
		       MIN(created_at) AS first_seen,
		       MAX(created_at) AS last_seen
		FROM gateway_usage_events
		WHERE user_id = $1 AND created_at >= $2 AND created_at < $3 AND app_id IS NOT NULL
		GROUP BY app_id ORDER BY tokens_total DESC LIMIT $4
	`, uid, win.From, win.Until(), limit)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not load apps")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not load apps"))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var appID *string
		var requests, tt, ti, to, agents, sessions int64
		var cost float64
		var latPtr *float64
		var firstSeen, lastSeen *time.Time
		if err := rows.Scan(&appID, &requests, &tt, &ti, &to, &cost, &agents, &sessions, &latPtr, &firstSeen, &lastSeen); err != nil {
			continue
		}
		aid := ""
		if appID != nil {
			aid = *appID
		}
		var avgLat any
		if latPtr != nil {
			avgLat = int64(*latPtr)
		}
		out = append(out, map[string]any{
			"app_id":         aid,
			"requests":       requests,
			"tokens_total":   tt,
			"tokens_input":   ti,
			"tokens_output":  to,
			"cost_usd":       round6(cost),
			"users":          1,
			"agents":         agents,
			"sessions":       sessions,
			"avg_latency_ms": avgLat,
			"first_seen_at":  ptrTime(firstSeen),
			"last_seen_at":   ptrTime(lastSeen),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": win.Days(), "user_id": uid, "apps": out})
}

func (h *UserHandler) UsageMeByAppAgents(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	appID := pathParam(r, "app_id")
	win, okW := mustWindow(w, r, 30, h.MaxDays)
	if !okW {
		return
	}
	limit, okL := mustLimit(w, r, 50, 200)
	if !okL {
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT agent_id, COUNT(*) AS requests,
		       COALESCE(SUM(prompt_tokens+completion_tokens), 0) AS tokens,
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost,
		       COUNT(DISTINCT external_sid) FILTER (WHERE external_sid IS NOT NULL) AS sessions,
		       COALESCE(AVG(COALESCE(CAST(latency_ns AS DOUBLE PRECISION) / 1000000, latency_ms)), 0)::float8 AS avg_latency_ms,
		       MAX(created_at) AS last_seen_at
		FROM gateway_usage_events
		WHERE user_id = $1 AND created_at >= $2 AND created_at < $3 AND app_id = $4 AND agent_id IS NOT NULL
		GROUP BY agent_id ORDER BY requests DESC LIMIT $5
	`, uid, win.From, win.To, appID, limit)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not load app agents")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not load app agents"))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var aid *string
		var req, tk, sessions int64
		var cost, avgLatency float64
		var lastSeen time.Time
		if err := rows.Scan(&aid, &req, &tk, &cost, &sessions, &avgLatency, &lastSeen); err == nil {
			v := ""
			if aid != nil {
				v = *aid
			}
			out = append(out, map[string]any{
				"agent_id": v, "requests": req, "tokens_total": tk, "cost_usd": round6(cost),
				"users": 1, "sessions": sessions, "avg_latency_ms": round2(avgLatency),
				"last_seen_at": lastSeen.Format(time.RFC3339),
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"app_id": appID, "days": win.Days(), "user_id": uid, "agents": out})
}

func (h *UserHandler) UsageMeSessionsPage(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	win, okW := mustWindow(w, r, 7, h.MaxDays)
	if !okW {
		return
	}
	limit, okL := mustLimit(w, r, 50, 200)
	if !okL {
		return
	}
	offset := 0
	if v := q.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "offset must be a whole number of at least 0"})
			return
		}
		offset = n
	}
	order, okO := sessionOrder(q.Get("sort"), q.Get("order"), false)
	if !okO {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid sort or order"})
		return
	}
	root := `CASE WHEN position('::' IN external_sid) > 0 THEN substring(external_sid FROM 1 FOR position('::' IN external_sid) - 1) ELSE external_sid END`
	conditions := []string{"user_id = $1", "created_at >= $2", "created_at < $3", "external_sid IS NOT NULL"}
	args := []any{uid, win.From, win.To}
	if appID := q.Get("app_id"); appID != "" {
		args = append(args, appID)
		conditions = append(conditions, "app_id = $"+strconv.Itoa(len(args)))
	}
	if text := strings.TrimSpace(strings.ToLower(q.Get("q"))); text != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(text) + "%"
		args = append(args, like)
		n := strconv.Itoa(len(args))
		conditions = append(conditions, "(LOWER(external_sid) LIKE $"+n+" ESCAPE '\\' OR LOWER(COALESCE(app_id, '')) LIKE $"+n+" ESCAPE '\\')")
	}
	having := ""
	if q.Get("errors") == "true" {
		having = "HAVING COUNT(*) FILTER (WHERE error_class IS NOT NULL AND error_class <> '') > 0"
	}
	args = append(args, limit+1, offset)
	sql := `
		SELECT
			` + root + ` AS k,
			MAX(app_id) AS app_id,
			MIN(created_at) AS first_seen_at,
			MAX(created_at) AS last_seen_at,
			COUNT(*) AS events,
			COALESCE(SUM(prompt_tokens), 0)::bigint AS prompt_tokens,
			COALESCE(SUM(completion_tokens), 0)::bigint AS completion_tokens,
			COALESCE(SUM(total_cost_usd), 0)::float8 AS cost_usd,
			COUNT(DISTINCT external_sid) AS distinct_agents,
			COUNT(*) FILTER (WHERE error_class IS NOT NULL AND error_class <> '') AS errors,
			COUNT(*) FILTER (WHERE cache_hit) AS cache_hits
		FROM gateway_usage_events
		WHERE ` + strings.Join(conditions, " AND ") + `
		GROUP BY ` + root + `
		` + having + `
		ORDER BY ` + order + `
		LIMIT $` + strconv.Itoa(len(args)-1) + ` OFFSET $` + strconv.Itoa(len(args))
	rows, err := h.DB.Query(r.Context(), sql, args...)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not load sessions")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not load sessions"))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var k string
		var aid *string
		var firstSeen, lastSeen *time.Time
		var events, promptTok, complTok, distinctAgents, errCount, cacheHits int64
		var costUSD float64
		if err := rows.Scan(&k, &aid, &firstSeen, &lastSeen, &events, &promptTok, &complTok, &costUSD, &distinctAgents, &errCount, &cacheHits); err != nil {
			continue
		}
		out = append(out, map[string]any{
			"session_id":        k,
			"user_id":           uid,
			"app_id":            ptrStr(aid),
			"first_seen_at":     ptrTime(firstSeen),
			"last_seen_at":      ptrTime(lastSeen),
			"events":            events,
			"prompt_tokens":     promptTok,
			"completion_tokens": complTok,
			"cost_usd":          round6(costUSD),
			"distinct_agents":   distinctAgents,
			"errors":            errCount,
			"cache_hits":        cacheHits,
			"failovers":         0,
		})
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"days":     win.Days(),
		"user_id":  uid,
		"app_id":   nilIfEmpty(q.Get("app_id")),
		"has_more": more,
		"offset":   offset,
		"sessions": out,
	})
}

func (h *UserHandler) UsageMeSessionByID(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	sid := pathParam(r, "session_id")
	limit, okL := mustLimit(w, r, 1000, 10000)
	if !okL {
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT `+usageDetailEventColumns+`
		FROM gateway_usage_events
		WHERE user_id = $1 AND (external_sid = $2 OR external_sid LIKE $4 ESCAPE '\')
		ORDER BY created_at ASC
		LIMIT $3
	`, uid, sid, limit+1, subSessionPattern(sid))
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not load session")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not load session"))
		return
	}
	defer rows.Close()
	events := scanUsageDetailEvents(rows)
	rows.Close()
	truncated := len(events) > limit
	if truncated {
		events = events[:limit]
	}
	out := make([]map[string]any, 0, len(events))
	for _, e := range events {
		out = append(out, scrubUsageDetailEventForUser(e))
	}
	analysis := analyzeSession(events, h.modelWindowForEvents(r.Context(), events))
	analysis.RuntimeEvents = h.sessionRuntimeEventsForUser(r.Context(), uid, sid, limit)
	analysis.Signals = append(analysis.Signals, runtimeSignals(analysis.RuntimeEvents, len(analysis.Turns))...)
	summary := summarizeUsageDetailEvents(events)
	summary["failovers"] = 0
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id": sid,
		"events":     out,
		"truncated":  truncated,
		"summary":    summary,
		"analysis":   analysis,
	})
}

func (h *UserHandler) UsageMeRunByID(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	rid := pathParam(r, "run_id")
	limit, okL := mustLimit(w, r, 1000, 10000)
	if !okL {
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT `+usageDetailEventColumns+`
		FROM gateway_usage_events
		WHERE user_id = $1 AND run_id = $2
		ORDER BY created_at ASC
		LIMIT $3
	`, uid, rid, limit)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not load run")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not load run"))
		return
	}
	defer rows.Close()
	events := scanUsageDetailEvents(rows)
	out := make([]map[string]any, 0, len(events))
	for _, e := range events {
		out = append(out, scrubUsageDetailEventForUser(e))
	}
	summary := summarizeUsageDetailEvents(events)
	summary["failovers"] = 0
	writeJSON(w, http.StatusOK, map[string]any{
		"run_id":  rid,
		"events":  out,
		"summary": summary,
	})
}

func (h *UserHandler) UsageMeRequestsPage(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	if h.DB == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("unavailable", "usage store offline"))
		return
	}
	limit, okL := mustLimit(w, r, 50, 200)
	if !okL {
		return
	}
	win, okW := mustWindow(w, r, 7, h.MaxDays)
	if !okW {
		return
	}
	q := r.URL.Query()
	model := strings.TrimSpace(q.Get("model"))
	appID := strings.TrimSpace(q.Get("app_id"))
	sessionID := strings.TrimSpace(q.Get("session_id"))
	traceID := strings.TrimSpace(q.Get("trace_id"))

	filterArgs := []any{uid, win.From, win.To}
	filterWhere := "user_id = $1 AND created_at >= $2 AND created_at < $3"
	if model != "" {
		filterArgs = append(filterArgs, model)
		filterWhere += fmt.Sprintf(" AND model = $%d", len(filterArgs))
	}
	if appID != "" {
		filterArgs = append(filterArgs, appID)
		filterWhere += fmt.Sprintf(" AND app_id = $%d", len(filterArgs))
	}
	if sessionID != "" {
		filterArgs = append(filterArgs, sessionID)
		filterWhere += fmt.Sprintf(" AND external_sid = $%d", len(filterArgs))
	}
	if traceID != "" {
		filterArgs = append(filterArgs, traceID)
		filterWhere += fmt.Sprintf(" AND trace_id = $%d", len(filterArgs))
	}

	summary := map[string]any{
		"requests": 0, "prompt_tokens": 0, "completion_tokens": 0,
		"cache_read_tokens": 0, "cache_write_tokens": 0, "cost_usd": 0.0,
		"avg_latency_ms": 0.0, "errors": 0, "distinct_users": 0, "distinct_models": 0,
	}
	{
		var reqCount, promptTok, complTok, cacheRead, cacheWrite, errCount, distModels int64
		var cost, avgLat float64
		err := h.DB.QueryRow(r.Context(), `
			SELECT COUNT(*),
			       COALESCE(SUM(prompt_tokens), 0), COALESCE(SUM(completion_tokens), 0),
			       COALESCE(SUM(cache_read_tokens), 0), COALESCE(SUM(cache_write_tokens), 0),
			       COALESCE(SUM(total_cost_usd), 0)::float8,
			       COALESCE(AVG(COALESCE(CAST(latency_ns AS DOUBLE PRECISION) / 1000000, latency_ms)), 0)::float8,
			       COUNT(*) FILTER (WHERE error_class IS NOT NULL AND error_class != ''),
			       COUNT(DISTINCT model)
			FROM gateway_usage_events
			WHERE `+filterWhere+`
		`, filterArgs...).Scan(&reqCount, &promptTok, &complTok, &cacheRead, &cacheWrite, &cost, &avgLat, &errCount, &distModels)
		if err == nil {
			du := int64(0)
			if reqCount > 0 {
				du = 1
			}
			summary = map[string]any{
				"requests":           reqCount,
				"prompt_tokens":      promptTok,
				"completion_tokens":  complTok,
				"cache_read_tokens":  cacheRead,
				"cache_write_tokens": cacheWrite,
				"cost_usd":           round6(cost),
				"avg_latency_ms":     round2(avgLat),
				"errors":             errCount,
				"distinct_users":     du,
				"distinct_models":    distModels,
			}
		}
	}

	args := append([]any{}, filterArgs...)
	where := filterWhere
	if cursor := strings.TrimSpace(q.Get("before")); cursor != "" {
		cAt, cID, okC := decodeUsageCursor(cursor)
		if !okC {
			writeJSON(w, http.StatusBadRequest, errPayload("bad_cursor", "invalid before cursor"))
			return
		}
		args = append(args, cAt, cID)
		where += fmt.Sprintf(" AND (created_at, id) < ($%d, $%d)", len(args)-1, len(args))
	}
	args = append(args, limit+1)
	rows, err := h.DB.Query(r.Context(), `
		SELECT id, created_at, model, agent_id, agent_role, app_id, external_sid,
		       prompt_tokens, completion_tokens, cache_read_tokens, cache_write_tokens,
		       COALESCE(latency_ms, 0), total_cost_usd,
		       COALESCE(error_class, ''), kind,
		       COALESCE(error_code, ''), trace_id, parent_span_id, usage_source
		FROM gateway_usage_events
		WHERE `+where+`
		ORDER BY created_at DESC, id DESC
		LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not load usage events"))
		return
	}
	defer rows.Close()

	type row struct {
		id                                             int64
		createdAt                                      time.Time
		model, kind, errClass, errCode, usageSource    string
		agentID, agentRole, appID, sessionID           *string
		promptTok, complTok, cacheRead, cacheWrite, ms int64
		cost                                           float64
		traceID, parentSpanID                          *string
	}
	raw := make([]row, 0, limit+1)
	for rows.Next() {
		var e row
		if err := rows.Scan(
			&e.id, &e.createdAt, &e.model, &e.agentID, &e.agentRole, &e.appID, &e.sessionID,
			&e.promptTok, &e.complTok, &e.cacheRead, &e.cacheWrite,
			&e.ms, &e.cost, &e.errClass, &e.kind,
			&e.errCode, &e.traceID, &e.parentSpanID, &e.usageSource,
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
			"user_id":            uid,
			"provider":           "",
			"model":              e.model,
			"agent_id":           e.agentID,
			"agent_role":         e.agentRole,
			"app_id":             e.appID,
			"session_id":         e.sessionID,
			"prompt_tokens":      e.promptTok,
			"completion_tokens":  e.complTok,
			"cache_read_tokens":  e.cacheRead,
			"cache_write_tokens": e.cacheWrite,
			"latency_ms":         e.ms,
			"cost_usd":           round6(e.cost),
			"served_by":          "",
			"error_class":        e.errClass,
			"error_code":         e.errCode,
			"upstream_status":    nil,
			"error_detail":       "",
			"kind":               e.kind,
			"attempts":           1,
			"trace_id":           e.traceID,
			"parent_span_id":     e.parentSpanID,
			"usage_source":       e.usageSource,
		})
	}
	resp := map[string]any{"days": win.Days(), "summary": summary, "items": items, "has_more": hasMore}
	if hasMore && len(raw) > 0 {
		last := raw[len(raw)-1]
		resp["next_cursor"] = encodeUsageCursor(last.createdAt, last.id)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *UserHandler) UsageMePivot(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	rowDim := r.URL.Query().Get("row")
	if rowDim == "" {
		rowDim = r.URL.Query().Get("rows")
	}
	colDim := r.URL.Query().Get("col")
	if colDim == "" {
		colDim = r.URL.Query().Get("cols")
	}
	if rowDim == "" {
		rowDim = "model"
	}
	if colDim == "" {
		colDim = "day"
	}
	rowExpr, ok1 := allowedUserPivotDims[rowDim]
	colExpr, ok2 := allowedUserPivotDims[colDim]
	if !ok1 || !ok2 {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_dim", "row/col not valid"))
		return
	}
	if rowDim == colDim {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_dim", "row and col must differ"))
		return
	}
	value := r.URL.Query().Get("value")
	if value == "" {
		value = "requests"
	}
	valExpr, ok3 := allowedUserPivotValues[value]
	if !ok3 {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_value", "value not valid"))
		return
	}
	win, okW := mustWindow(w, r, 7, h.MaxDays)
	if !okW {
		return
	}
	maxRows := parseCap(r, "max_rows", 30, 200)
	maxCols := parseCap(r, "max_cols", 30, 200)

	where := []string{"user_id = $1", "created_at >= $2", "created_at < $3"}
	args := []any{uid, win.From, win.To}
	if aid := strings.TrimSpace(r.URL.Query().Get("app_id")); aid != "" {
		args = append(args, aid)
		where = append(where, fmt.Sprintf("app_id = $%d", len(args)))
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT COALESCE(`+rowExpr+`::text, 'unknown') AS r,
		       COALESCE(`+colExpr+`::text, 'unknown') AS c,
		       `+valExpr+`::float8 AS v
		FROM gateway_usage_events
		WHERE `+strings.Join(where, " AND ")+`
		GROUP BY 1, 2 ORDER BY 1, 2
	`, args...)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not compute pivot")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not compute pivot"))
		return
	}
	defer rows.Close()
	type cellRaw struct {
		row, col string
		value    float64
	}
	raw := []cellRaw{}
	rowKeys := map[string]float64{}
	colKeys := map[string]float64{}
	grand := 0.0
	for rows.Next() {
		var rv, cv string
		var v float64
		if err := rows.Scan(&rv, &cv, &v); err == nil {
			rounded := round6(v)
			raw = append(raw, cellRaw{row: rv, col: cv, value: rounded})
			rowKeys[rv] += rounded
			colKeys[cv] += rounded
			grand += rounded
		}
	}
	truncatedRows := len(rowKeys) > maxRows
	truncatedCols := len(colKeys) > maxCols
	topRowKeys := topNKeys(rowKeys, maxRows)
	topColKeys := topNKeys(colKeys, maxCols)
	out := []map[string]any{}
	for _, c := range raw {
		if _, ok := topRowKeys[c.row]; !ok {
			continue
		}
		if _, ok := topColKeys[c.col]; !ok {
			continue
		}
		out = append(out, map[string]any{"row": c.row, "col": c.col, "value": c.value})
	}
	rowOut := map[string]float64{}
	rkeysList := make([]string, 0, len(topRowKeys))
	for k := range topRowKeys {
		rowOut[k] = round6(rowKeys[k])
		rkeysList = append(rkeysList, k)
	}
	colOut := map[string]float64{}
	ckeysList := make([]string, 0, len(topColKeys))
	for k := range topColKeys {
		colOut[k] = round6(colKeys[k])
		ckeysList = append(ckeysList, k)
	}
	sort.Strings(rkeysList)
	sort.Strings(ckeysList)
	writeJSON(w, http.StatusOK, map[string]any{
		"days":             win.Days(),
		"row":              rowDim,
		"col":              colDim,
		"value":            value,
		"cells":            out,
		"row_totals":       rowOut,
		"col_totals":       colOut,
		"row_keys":         rkeysList,
		"col_keys":         ckeysList,
		"grand_total":      round6(grand),
		"truncated":        truncatedRows || truncatedCols,
		"available_dims":   []string{"app_id", "agent_id", "model", "day", "hour", "week", "month"},
		"available_values": []string{"requests", "tokens_total", "tokens_input", "tokens_output", "cost_usd", "avg_latency_ms", "errors", "cache_hits"},
	})
}

func (h *UserHandler) UsageMeCompareAliases(w http.ResponseWriter, r *http.Request) {
	uid, ok := requireUserPrincipal(w, r)
	if !ok {
		return
	}
	source := strings.TrimSpace(r.URL.Query().Get("source"))
	candidatesRaw := strings.TrimSpace(r.URL.Query().Get("candidates"))
	if source == "" || candidatesRaw == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "source and candidates are required"))
		return
	}
	candidates := splitCSV(candidatesRaw)
	if len(candidates) > 20 {
		candidates = candidates[:20]
	}
	win, okW := mustWindow(w, r, 30, h.MaxDays)
	if !okW {
		return
	}
	var reqs, trans, promptTok, complTok, cacheRead, cacheWrite int64
	var audioSecs, actualCost float64
	err := h.DB.QueryRow(r.Context(), `
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE kind='transcription'),
		       COALESCE(SUM(prompt_tokens), 0),
		       COALESCE(SUM(completion_tokens), 0),
		       COALESCE(SUM(cache_read_tokens), 0),
		       COALESCE(SUM(cache_write_tokens), 0),
		       COALESCE(SUM(audio_seconds), 0)::float8,
		       COALESCE(SUM(total_cost_usd), 0)::float8
		FROM gateway_usage_events
		WHERE user_id = $1 AND model = $2 AND created_at >= $3 AND created_at < $4
	`, uid, source, win.From, win.Until()).Scan(&reqs, &trans, &promptTok, &complTok, &cacheRead, &cacheWrite, &audioSecs, &actualCost)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("could not aggregate source traffic")
		writeJSON(w, http.StatusInternalServerError, errPayload("db", "could not aggregate source traffic"))
		return
	}
	nonCached := promptTok - cacheRead - cacheWrite
	if nonCached < 0 {
		nonCached = 0
	}
	audioMinutes := audioSecs / 60.0

	catalog := map[string]struct {
		in, out, cr, cw, audio float64
	}{}
	if h.Models != nil {
		if list, _, err := h.Models.ListAvailableWithGen(r.Context()); err == nil {
			for _, m := range list {
				catalog[m.Alias] = struct {
					in, out, cr, cw, audio float64
				}{
					in:    m.CostPer1KInput,
					out:   m.CostPer1KOutput,
					cr:    m.CostPer1KCacheRead,
					cw:    m.CostPer1KCacheWrite,
					audio: m.CostPerMinuteAudio,
				}
			}
		}
	}

	out := make([]map[string]any, 0, len(candidates))
	for _, alias := range candidates {
		p, found := catalog[alias]
		if !found {
			out = append(out, map[string]any{
				"alias": alias, "provider": nil, "found": false,
				"cost_usd": nil, "delta_usd": nil, "delta_pct": nil,
			})
			continue
		}
		chatCost := (float64(nonCached)/1000.0)*p.in +
			(float64(complTok)/1000.0)*p.out +
			(float64(cacheRead)/1000.0)*p.cr +
			(float64(cacheWrite)/1000.0)*p.cw
		audioCost := audioMinutes * p.audio
		total := chatCost + audioCost
		delta := total - actualCost
		var deltaPct any
		if actualCost > 0 {
			deltaPct = round2((delta / actualCost) * 100.0)
		}
		out = append(out, map[string]any{
			"alias":          alias,
			"provider":       nil,
			"found":          true,
			"cost_usd":       round6(total),
			"chat_cost_usd":  round6(chatCost),
			"audio_cost_usd": round6(audioCost),
			"delta_usd":      round6(delta),
			"delta_pct":      deltaPct,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"source": source,
		"days":   win.Days(),
		"volume": map[string]any{
			"requests":                reqs,
			"transcriptions":          trans,
			"prompt_tokens":           promptTok,
			"completion_tokens":       complTok,
			"non_cached_input_tokens": nonCached,
			"cache_read_tokens":       cacheRead,
			"cache_write_tokens":      cacheWrite,
			"audio_seconds":           round2(audioSecs),
			"audio_minutes":           round4(audioMinutes),
		},
		"actual_cost_usd": round6(actualCost),
		"candidates":      out,
	})
}
