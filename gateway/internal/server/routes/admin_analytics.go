package routes

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func parseDays(r *http.Request, def, max int) int {
	raw := r.URL.Query().Get("days")
	if raw == "" {
		return def
	}
	v, _ := strconv.Atoi(raw)
	if v < 1 || (max > 0 && v > max) {
		return -1
	}
	return v
}

func parseLimit(r *http.Request, def, max int) int {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return def
	}
	v, _ := strconv.Atoi(raw)
	if v < 1 || v > max {
		return -1
	}
	return v
}

func reject400Days(w http.ResponseWriter, max int) {
	if max <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "days must be a whole number of at least 1"})
		return
	}
	writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "days must be between 1 and " + strconv.Itoa(max)})
}

func reject400Limit(w http.ResponseWriter, max int) {
	writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "limit must be between 1 and " + strconv.Itoa(max)})
}

func mustDays(w http.ResponseWriter, r *http.Request, def, max int) (int, bool) {
	v := parseDays(r, def, max)
	if v < 0 {
		reject400Days(w, max)
		return 0, false
	}
	return v, true
}

func mustLimit(w http.ResponseWriter, r *http.Request, def, max int) (int, bool) {
	v := parseLimit(r, def, max)
	if v < 0 {
		reject400Limit(w, max)
		return 0, false
	}
	return v, true
}

func (h *AdminHandler) UsageSummaryV2(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	now := time.Now().UTC()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	win, label := window{From: monthStart, To: now, Open: true}, "month_to_date"
	if q := r.URL.Query(); q.Get("from") != "" || q.Get("to") != "" || q.Get("days") != "" || q.Get("hours") != "" {
		var ok bool
		if win, ok = mustWindow(w, r, 30, h.MaxDays); !ok {
			return
		}
		label = "period"
	}

	totals := map[string]any{}
	var requests, tokens, activeUsers, cacheRead, cacheWrite, promptTotal, completionTotal, transcriptions, estimated, cacheable int64
	var audioSecs, audioCost, billed, upstream float64
	if err := h.DB.QueryRow(r.Context(), `
		SELECT
			COUNT(*),
			COALESCE(SUM(prompt_tokens + completion_tokens), 0),
			COUNT(DISTINCT user_id),
			COALESCE(SUM(cache_read_tokens), 0),
			COALESCE(SUM(cache_write_tokens), 0),
			COALESCE(SUM(prompt_tokens), 0),
			COALESCE(SUM(completion_tokens), 0),
			COALESCE(SUM(audio_seconds), 0)::float8,
			COUNT(*) FILTER (WHERE kind='transcription'),
			COALESCE(SUM(total_cost_usd) FILTER (WHERE kind='transcription'), 0)::float8,
			COALESCE(SUM(total_cost_usd), 0)::float8,
			COALESCE(SUM(upstream_cost_usd), 0)::float8,
			COUNT(*) FILTER (WHERE usage_source = 'estimate'),
			COALESCE(SUM(prompt_tokens) FILTER (WHERE kind IS DISTINCT FROM 'decision'), 0)
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $2
	`, win.From, win.Until()).Scan(&requests, &tokens, &activeUsers, &cacheRead, &cacheWrite, &promptTotal, &completionTotal, &audioSecs, &transcriptions, &audioCost, &billed, &upstream, &estimated, &cacheable); err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	totals["requests"] = float64(requests)
	totals["tokens_total"] = float64(tokens)
	totals["tokens_input"] = float64(promptTotal)
	totals["tokens_output"] = float64(completionTotal)
	totals["estimated_requests"] = float64(estimated)
	totals["cost_usd"] = billed
	// What the users were billed, what the providers charged, and the
	// developer's margin between the two, this month.
	totals["billed_usd"] = billed
	totals["upstream_cost_usd"] = upstream
	totals["margin_usd"] = billed - upstream

	totals["cache_read_tokens"] = float64(cacheRead)
	totals["cache_write_tokens"] = float64(cacheWrite)
	hit := 0.0
	// A decision model has no prompt cache: its tokens would lower the rate of the models that have one.
	if cacheable > 0 {
		hit = float64(cacheRead) / float64(cacheable)
	}
	totals["cache_hit_rate"] = round4(hit)
	totals["audio_seconds"] = round2(audioSecs)
	totals["audio_minutes"] = round4(audioSecs / 60.0)
	totals["transcriptions"] = float64(transcriptions)
	totals["audio_cost_usd"] = round6(audioCost)

	writeJSON(w, http.StatusOK, map[string]any{
		"window": map[string]any{
			"from":  win.From.Format(time.RFC3339),
			"to":    win.To.Format(time.RFC3339),
			"label": label,
		},
		"active_users": activeUsers,
		"totals":       totals,
	})
}

func (h *AdminHandler) UsageTimelineV2(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	metric := r.URL.Query().Get("metric")
	if metric == "" {
		metric = "cost_usd"
	}
	win, ok := mustWindow(w, r, 30, h.MaxDays)
	if !ok {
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
		WHERE created_at >= $1 AND created_at < $2
		GROUP BY 1
		ORDER BY 1
	`, start, win.Until())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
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

func metricColumn(m string) string {
	switch m {
	case "requests", "messages":
		return "COUNT(*)"
	case "tokens_input":
		return "COALESCE(SUM(prompt_tokens), 0)"
	case "tokens_output":
		return "COALESCE(SUM(completion_tokens), 0)"
	case "tokens_total":
		return "COALESCE(SUM(prompt_tokens + completion_tokens), 0)"
	case "cost_usd":
		return "COALESCE(SUM(total_cost_usd), 0)::float8"
	case "cache_read_tokens":
		return "COALESCE(SUM(cache_read_tokens), 0)"
	case "cache_write_tokens":
		return "COALESCE(SUM(cache_write_tokens), 0)"
	case "audio_seconds":
		return "COALESCE(SUM(audio_seconds), 0)::float8"
	case "audio_minutes":
		return "(COALESCE(SUM(audio_seconds), 0) / 60.0)::float8"
	case "transcriptions":
		return "COUNT(*) FILTER (WHERE kind='transcription')"
	}
	return ""
}

func (h *AdminHandler) UsageTopUsersV2(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	metric := r.URL.Query().Get("metric")
	if metric == "" {
		metric = "cost_usd"
	}
	win, ok := mustWindow(w, r, 30, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	limit, okL := mustLimit(w, r, 20, 100)
	if !okL {
		return
	}
	start, end := win.From, win.To

	rows, err := h.DB.Query(r.Context(), `
		SELECT user_id, COALESCE(SUM(value),0)::float8 AS total
		FROM gateway_quota_counters
		WHERE metric=$1 AND reset_at >= $2 AND reset_at < $5 AND window_key LIKE $3
		GROUP BY user_id
		ORDER BY total DESC
		LIMIT $4
	`, metric, start, metric+"|per_day|%", limit, end.Add(24*time.Hour))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type u struct {
		UserID string  `json:"user_id"`
		Value  float64 `json:"value"`
	}
	out := []u{}
	for rows.Next() {
		var uu u
		if err := rows.Scan(&uu.UserID, &uu.Value); err == nil {
			uu.Value = round6(uu.Value)
			out = append(out, uu)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"metric": metric, "days": days, "users": out})
}

func (h *AdminHandler) UsageTopProviders(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 30, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	limit, okL := mustLimit(w, r, 20, 100)
	if !okL {
		return
	}
	start, end := win.From, win.Until()
	rows, err := h.DB.Query(r.Context(), `
		SELECT
			provider,
			COUNT(*) AS requests,
			COUNT(*) FILTER (WHERE kind='transcription') AS transcriptions,
			COALESCE(SUM(prompt_tokens+completion_tokens), 0) AS tokens_total,
			COALESCE(SUM(prompt_tokens), 0) AS tokens_input,
			COALESCE(SUM(completion_tokens), 0) AS tokens_output,
			COALESCE(SUM(cache_read_tokens), 0) AS cache_read,
			COALESCE(SUM(cache_write_tokens), 0) AS cache_write,
			COALESCE(SUM(audio_seconds), 0)::float8 AS audio_seconds,
			COALESCE(SUM(total_cost_usd), 0)::float8 AS cost_usd,
			COUNT(DISTINCT user_id) AS users
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $3
		GROUP BY provider
		ORDER BY tokens_total DESC, audio_seconds DESC
		LIMIT $2
	`, start, limit, end)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type prov map[string]any
	out := []prov{}
	for rows.Next() {
		var providerN *string
		var requests, trans, tt, ti, to, cr, cw, users int64
		var audio, cost float64
		if err := rows.Scan(&providerN, &requests, &trans, &tt, &ti, &to, &cr, &cw, &audio, &cost, &users); err != nil {
			continue
		}
		name := "unknown"
		if providerN != nil {
			name = *providerN
		}
		hit := 0.0
		if ti > 0 {
			hit = float64(cr) / float64(ti)
		}
		out = append(out, prov{
			"provider":           name,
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
			"users":              users,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "providers": out})
}

func (h *AdminHandler) UsageTopModels(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 30, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	limit, okL := mustLimit(w, r, 20, 100)
	if !okL {
		return
	}
	start, end := win.From, win.Until()
	rows, err := h.DB.Query(r.Context(), `
		SELECT
			model,
			MAX(provider) AS provider,
			COUNT(*) AS requests,
			COUNT(*) FILTER (WHERE kind='transcription') AS transcriptions,
			COALESCE(SUM(prompt_tokens+completion_tokens), 0) AS tokens_total,
			COALESCE(SUM(prompt_tokens), 0) AS tokens_input,
			COALESCE(SUM(completion_tokens), 0) AS tokens_output,
			COALESCE(SUM(cache_read_tokens), 0) AS cache_read,
			COALESCE(SUM(cache_write_tokens), 0) AS cache_write,
			COALESCE(SUM(audio_seconds), 0)::float8 AS audio_seconds,
			COALESCE(SUM(total_cost_usd), 0)::float8 AS cost_usd,
			COUNT(DISTINCT user_id) AS users
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $3
		GROUP BY model
		ORDER BY tokens_total DESC, audio_seconds DESC
		LIMIT $2
	`, start, limit, end)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type modelRow map[string]any
	out := []modelRow{}
	for rows.Next() {
		var modelN, provN *string
		var requests, trans, tt, ti, to, cr, cw, users int64
		var audio, cost float64
		if err := rows.Scan(&modelN, &provN, &requests, &trans, &tt, &ti, &to, &cr, &cw, &audio, &cost, &users); err != nil {
			continue
		}
		m := "unknown"
		p := "unknown"
		if modelN != nil {
			m = *modelN
		}
		if provN != nil {
			p = *provN
		}
		hit := 0.0
		if ti > 0 {
			hit = float64(cr) / float64(ti)
		}
		out = append(out, modelRow{
			"model":              m,
			"provider":           p,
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
			"users":              users,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "models": out})
}

func (h *AdminHandler) UsageByMonth(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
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
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost,
		       COUNT(DISTINCT user_id) AS users
		FROM gateway_usage_events
		WHERE created_at >= $1
		GROUP BY m
		ORDER BY m
	`, start)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	byMonth := map[string]map[string]any{}
	for rows.Next() {
		var m time.Time
		var req, tk, usr int64
		var cost float64
		if err := rows.Scan(&m, &req, &tk, &cost, &usr); err == nil {
			key := m.Format("2006-01-02")
			byMonth[key] = map[string]any{
				"month": key, "requests": req, "tokens_total": tk,
				"cost_usd": round6(cost), "active_users": usr,
			}
		}
	}
	series := []map[string]any{}
	cursor := start
	for !cursor.After(now) {
		key := cursor.Format("2006-01-02")
		if v, ok := byMonth[key]; ok {
			series = append(series, v)
		} else {
			series = append(series, map[string]any{
				"month": key, "requests": 0, "tokens_total": 0,
				"cost_usd": 0.0, "active_users": 0,
			})
		}
		cursor = cursor.AddDate(0, 1, 0)
	}
	writeJSON(w, http.StatusOK, map[string]any{"months": months, "series": series})
}

func (h *AdminHandler) UsageLatencyStats(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 7, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	start, end := win.From, win.Until()
	rows, err := h.DB.Query(r.Context(), `
		SELECT
			provider,
			COUNT(*) AS samples,
			COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY latency_ms), 0)::int8 AS p50,
			COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY latency_ms), 0)::int8 AS p95,
			COALESCE(percentile_cont(0.99) WITHIN GROUP (ORDER BY latency_ms), 0)::int8 AS p99,
			COALESCE(MAX(latency_ms), 0) AS max_ms
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $2 AND latency_ms IS NOT NULL
		GROUP BY provider
		ORDER BY samples DESC
		LIMIT 50
	`, start, end)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type row map[string]any
	out := []row{}
	for rows.Next() {
		var providerN *string
		var samples, p50, p95, p99, max int64
		if err := rows.Scan(&providerN, &samples, &p50, &p95, &p99, &max); err == nil {
			name := "unknown"
			if providerN != nil {
				name = *providerN
			}
			out = append(out, row{
				"provider": name,
				"samples":  samples,
				"p50_ms":   p50,
				"p95_ms":   p95,
				"p99_ms":   p99,
				"max_ms":   max,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "providers": out})
}

func (h *AdminHandler) UsageErrorBreakdown(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 7, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	start, end := win.From, win.Until()
	var total int64
	_ = h.DB.QueryRow(r.Context(), `SELECT COUNT(*) FROM gateway_usage_events WHERE created_at >= $1 AND created_at < $2`, start, end).Scan(&total)
	rows, err := h.DB.Query(r.Context(), `
		SELECT provider, error_class, COUNT(*) AS errors
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $2 AND error_class IS NOT NULL AND error_class <> ''
		GROUP BY provider, error_class
		ORDER BY errors DESC
		LIMIT 100
	`, start, end)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type errRow map[string]any
	out := []errRow{}
	for rows.Next() {
		var prov, ec *string
		var count int64
		if err := rows.Scan(&prov, &ec, &count); err == nil {
			pname := "unknown"
			if prov != nil {
				pname = *prov
			}
			ename := ""
			if ec != nil {
				ename = *ec
			}
			out = append(out, errRow{
				"provider":    pname,
				"error_class": ename,
				"count":       count,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "total_requests": total, "errors": out})
}

func (h *AdminHandler) UsageCacheStats(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 7, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	start, end := win.From, win.Until()
	var total, hits int64
	_ = h.DB.QueryRow(r.Context(), `
		SELECT COUNT(*), COUNT(*) FILTER (WHERE cache_hit)
		FROM gateway_usage_events WHERE created_at >= $1 AND created_at < $2
	`, start, end).Scan(&total, &hits)
	rate := 0.0
	if total > 0 {
		rate = float64(hits) / float64(total)
	}
	rows, _ := h.DB.Query(r.Context(), `
		SELECT date_trunc('day', created_at)::date AS day,
		       COUNT(*) AS total,
		       COUNT(*) FILTER (WHERE cache_hit) AS hits
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $2
		GROUP BY day
		ORDER BY day
	`, start, end)
	type cell map[string]any
	timeline := []cell{}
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
				timeline = append(timeline, cell{
					"day":      day.Format("2006-01-02"),
					"total":    t,
					"hits":     hh,
					"hit_rate": round4(rr),
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"days":           days,
		"total_requests": total,
		"cache_hits":     hits,
		"hit_rate":       round4(rate),
		"timeline":       timeline,
	})
}

func (h *AdminHandler) UsageFailoverStats(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 7, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	limit, okL := mustLimit(w, r, 10, 50)
	if !okL {
		return
	}
	start, end := win.From, win.Until()
	var total, failovered int64
	_ = h.DB.QueryRow(r.Context(), `
		SELECT COUNT(*), COUNT(*) FILTER (WHERE attempts > 1)
		FROM gateway_usage_events WHERE created_at >= $1 AND created_at < $2
	`, start, end).Scan(&total, &failovered)
	rate := 0.0
	if total > 0 {
		rate = float64(failovered) / float64(total)
	}
	rows, _ := h.DB.Query(r.Context(), `
		SELECT t.value AS failing_provider, COUNT(*) AS hits
		FROM gateway_usage_events e
		CROSS JOIN LATERAL jsonb_array_elements_text(e.failover_trail) AS t(value)
		WHERE e.created_at >= $1 AND e.created_at < $3 AND e.attempts > 1 AND e.failover_trail IS NOT NULL
		  AND t.value IS DISTINCT FROM e.served_by
		GROUP BY t.value
		ORDER BY hits DESC
		LIMIT $2
	`, start, limit, end)
	type row map[string]any
	failing := []row{}
	if rows != nil {
		defer rows.Close()
		for rows.Next() {
			var p string
			var n int64
			if err := rows.Scan(&p, &n); err == nil {
				failing = append(failing, row{"provider": p, "hits": n})
			}
		}
	}
	savedRows, _ := h.DB.Query(r.Context(), `
		SELECT served_by, COUNT(*) AS events
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $3 AND attempts > 1 AND served_by IS NOT NULL
		GROUP BY served_by
		ORDER BY events DESC
		LIMIT $2
	`, start, limit, end)
	saved := []row{}
	if savedRows != nil {
		defer savedRows.Close()
		for savedRows.Next() {
			var p string
			var n int64
			if err := savedRows.Scan(&p, &n); err == nil {
				saved = append(saved, row{"provider": p, "events": n})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"days":              days,
		"total_requests":    total,
		"failover_requests": failovered,
		"failover_rate":     round4(rate),
		"failing_providers": failing,
		"saved_by":          saved,
	})
}

func (h *AdminHandler) UsageServedBy(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 7, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	limit, okL := mustLimit(w, r, 20, 50)
	if !okL {
		return
	}
	start, end := win.From, win.Until()
	rows, err := h.DB.Query(r.Context(), `
		SELECT served_by, COUNT(*) AS requests,
		       COALESCE(SUM(prompt_tokens+completion_tokens), 0) AS tokens,
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost,
		       AVG(latency_ms)::float8 AS avg_lat,
		       COUNT(*) FILTER (WHERE attempts > 1) AS via_failover
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $3 AND served_by IS NOT NULL
		GROUP BY served_by
		ORDER BY requests DESC
		LIMIT $2
	`, start, limit, end)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type row map[string]any
	out := []row{}
	for rows.Next() {
		var sb string
		var req, tk, vf int64
		var cost, lat float64
		var latPtr *float64
		if err := rows.Scan(&sb, &req, &tk, &cost, &latPtr, &vf); err != nil {
			continue
		}
		var latVal any
		if latPtr != nil {
			lat = *latPtr
			latVal = int64(lat)
		}
		out = append(out, row{
			"provider":       sb,
			"requests":       req,
			"tokens_total":   tk,
			"cost_usd":       round6(cost),
			"avg_latency_ms": latVal,
			"via_failover":   vf,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "served_by": out})
}

func (h *AdminHandler) UsageTruncationStats(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 7, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	start, end := win.From, win.Until()
	var total, truncated, droppedTotal int64
	_ = h.DB.QueryRow(r.Context(), `
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE truncated_dropped > 0),
		       COALESCE(SUM(truncated_dropped), 0)
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $2
	`, start, end).Scan(&total, &truncated, &droppedTotal)
	rate := 0.0
	if total > 0 {
		rate = float64(truncated) / float64(total)
	}
	bySrvRows, _ := h.DB.Query(r.Context(), `
		SELECT served_by, COUNT(*) AS truncated, COALESCE(SUM(truncated_dropped), 0) AS dropped
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $2 AND truncated_dropped > 0 AND served_by IS NOT NULL
		GROUP BY served_by ORDER BY truncated DESC LIMIT 20
	`, start, end)
	type sb map[string]any
	bySrv := []sb{}
	if bySrvRows != nil {
		defer bySrvRows.Close()
		for bySrvRows.Next() {
			var s string
			var n, dropped int64
			if err := bySrvRows.Scan(&s, &n, &dropped); err == nil {
				bySrv = append(bySrv, sb{"provider": s, "truncated_requests": n, "total_dropped": dropped})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"days": days, "total_requests": total,
		"truncated_requests":   truncated,
		"truncation_rate":      round4(rate),
		"total_blocks_dropped": droppedTotal,
		"by_served_by":         bySrv,
	})
}

func (h *AdminHandler) UsageByApp(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 30, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	limit, okL := mustLimit(w, r, 50, 200)
	if !okL {
		return
	}
	userIDFilter := r.URL.Query().Get("user_id")
	start, end := win.From, win.Until()
	var rows interface {
		Next() bool
		Scan(...any) error
		Close()
		Err() error
	}
	var err error
	if userIDFilter != "" {
		rows, err = h.DB.Query(r.Context(), `
			SELECT app_id, COUNT(*) AS requests,
			       COALESCE(SUM(prompt_tokens+completion_tokens), 0) AS tokens_total,
			       COALESCE(SUM(prompt_tokens), 0) AS tokens_input,
			       COALESCE(SUM(completion_tokens), 0) AS tokens_output,
			       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost,
			       COUNT(DISTINCT user_id) AS users,
			       COUNT(DISTINCT agent_id) FILTER (WHERE agent_id IS NOT NULL) AS agents,
			       COUNT(DISTINCT external_sid) FILTER (WHERE external_sid IS NOT NULL) AS sessions,
			       AVG(latency_ms) AS avg_lat,
			       MIN(created_at) AS first_seen,
			       MAX(created_at) AS last_seen
			FROM gateway_usage_events
			WHERE created_at >= $1 AND created_at < $4 AND app_id IS NOT NULL AND user_id = $3
			GROUP BY app_id ORDER BY tokens_total DESC LIMIT $2
		`, start, limit, userIDFilter, end)
	} else {
		rows, err = h.DB.Query(r.Context(), `
			SELECT app_id, COUNT(*) AS requests,
			       COALESCE(SUM(prompt_tokens+completion_tokens), 0) AS tokens_total,
			       COALESCE(SUM(prompt_tokens), 0) AS tokens_input,
			       COALESCE(SUM(completion_tokens), 0) AS tokens_output,
			       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost,
			       COUNT(DISTINCT user_id) AS users,
			       COUNT(DISTINCT agent_id) FILTER (WHERE agent_id IS NOT NULL) AS agents,
			       COUNT(DISTINCT external_sid) FILTER (WHERE external_sid IS NOT NULL) AS sessions,
			       AVG(latency_ms) AS avg_lat,
			       MIN(created_at) AS first_seen,
			       MAX(created_at) AS last_seen
			FROM gateway_usage_events
			WHERE created_at >= $1 AND created_at < $3 AND app_id IS NOT NULL
			GROUP BY app_id ORDER BY tokens_total DESC LIMIT $2
		`, start, limit, end)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type appRow map[string]any
	out := []appRow{}
	for rows.Next() {
		var appID *string
		var requests, tt, ti, to, users, agents, sessions int64
		var cost float64
		var latPtr *float64
		var firstSeen, lastSeen *time.Time
		if err := rows.Scan(&appID, &requests, &tt, &ti, &to, &cost, &users, &agents, &sessions, &latPtr, &firstSeen, &lastSeen); err != nil {
			continue
		}
		var aid string
		if appID != nil {
			aid = *appID
		}
		var avgLat any
		if latPtr != nil {
			avgLat = int64(*latPtr)
		}
		var firstStr, lastStr any
		if firstSeen != nil {
			firstStr = firstSeen.Format(time.RFC3339)
		}
		if lastSeen != nil {
			lastStr = lastSeen.Format(time.RFC3339)
		}
		out = append(out, appRow{
			"app_id":         aid,
			"requests":       requests,
			"tokens_total":   tt,
			"tokens_input":   ti,
			"tokens_output":  to,
			"cost_usd":       round6(cost),
			"users":          users,
			"agents":         agents,
			"sessions":       sessions,
			"avg_latency_ms": avgLat,
			"first_seen_at":  firstStr,
			"last_seen_at":   lastStr,
		})
	}
	res := map[string]any{"days": days, "apps": out}
	if userIDFilter != "" {
		res["user_id"] = userIDFilter
	} else {
		res["user_id"] = nil
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *AdminHandler) UsageByAppUsers(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	appID := pathParam(r, "app_id")
	win, ok := mustWindow(w, r, 30, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	limit, okL := mustLimit(w, r, 50, 200)
	if !okL {
		return
	}
	start, end := win.From, win.Until()
	rows, err := h.DB.Query(r.Context(), `
		SELECT user_id, COUNT(*) AS requests,
		       COALESCE(SUM(prompt_tokens+completion_tokens), 0) AS tokens,
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost,
		       COUNT(DISTINCT external_sid) FILTER (WHERE external_sid IS NOT NULL) AS sessions,
		       MAX(created_at) AS last_seen_at
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $4 AND app_id = $2
		GROUP BY user_id ORDER BY requests DESC LIMIT $3
	`, start, appID, limit, end)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type row map[string]any
	out := []row{}
	for rows.Next() {
		var uid string
		var req, tk, sessions int64
		var cost float64
		var lastSeen time.Time
		if err := rows.Scan(&uid, &req, &tk, &cost, &sessions, &lastSeen); err == nil {
			out = append(out, row{
				"user_id": uid, "requests": req, "tokens_total": tk, "cost_usd": round6(cost),
				"sessions": sessions, "last_seen_at": lastSeen.Format(time.RFC3339),
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"app_id": appID, "days": days, "users": out})
}

func (h *AdminHandler) UsageByAppAgents(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	appID := pathParam(r, "app_id")
	win, ok := mustWindow(w, r, 30, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	limit, okL := mustLimit(w, r, 50, 200)
	if !okL {
		return
	}
	start, end := win.From, win.Until()
	rows, err := h.DB.Query(r.Context(), `
		SELECT agent_id, COUNT(*) AS requests,
		       COALESCE(SUM(prompt_tokens+completion_tokens), 0) AS tokens,
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost,
		       COUNT(DISTINCT user_id) AS users,
		       COUNT(DISTINCT external_sid) FILTER (WHERE external_sid IS NOT NULL) AS sessions,
		       COALESCE(AVG(latency_ms), 0)::float8 AS avg_latency_ms,
		       MAX(created_at) AS last_seen_at
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $4 AND app_id = $2 AND agent_id IS NOT NULL
		GROUP BY agent_id ORDER BY requests DESC LIMIT $3
	`, start, appID, limit, end)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type row map[string]any
	out := []row{}
	for rows.Next() {
		var aid *string
		var req, tk, users, sessions int64
		var cost, avgLatency float64
		var lastSeen time.Time
		if err := rows.Scan(&aid, &req, &tk, &cost, &users, &sessions, &avgLatency, &lastSeen); err == nil {
			v := ""
			if aid != nil {
				v = *aid
			}
			out = append(out, row{
				"agent_id": v, "requests": req, "tokens_total": tk, "cost_usd": round6(cost),
				"users": users, "sessions": sessions, "avg_latency_ms": round2(avgLatency),
				"last_seen_at": lastSeen.Format(time.RFC3339),
			})
		}
	}
	res := map[string]any{"app_id": appID, "days": days, "agents": out, "user_id": nil}
	if uid := r.URL.Query().Get("user_id"); uid != "" {
		res["user_id"] = uid
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *AdminHandler) UsageByUserApps(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	userID := pathParam(r, "user_id")
	win, ok := mustWindow(w, r, 30, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	limit, okL := mustLimit(w, r, 50, 200)
	if !okL {
		return
	}
	start, end := win.From, win.Until()
	rows, err := h.DB.Query(r.Context(), `
		SELECT app_id, COUNT(*) AS requests,
		       COALESCE(SUM(prompt_tokens+completion_tokens), 0) AS tokens,
		       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost,
		       COUNT(DISTINCT external_sid) FILTER (WHERE external_sid IS NOT NULL) AS sessions,
		       COUNT(DISTINCT agent_id) FILTER (WHERE agent_id IS NOT NULL) AS agents,
		       MAX(created_at) AS last_seen
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $4 AND user_id = $2 AND app_id IS NOT NULL
		GROUP BY app_id ORDER BY requests DESC LIMIT $3
	`, start, userID, limit, end)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type row map[string]any
	out := []row{}
	for rows.Next() {
		var aid *string
		var req, tk, sessions, agents int64
		var cost float64
		var lastSeen *time.Time
		if err := rows.Scan(&aid, &req, &tk, &cost, &sessions, &agents, &lastSeen); err == nil {
			v := ""
			if aid != nil {
				v = *aid
			}
			var lastStr any
			if lastSeen != nil {
				lastStr = lastSeen.Format(time.RFC3339)
			}
			out = append(out, row{
				"app_id":       v,
				"requests":     req,
				"tokens_total": tk,
				"cost_usd":     round6(cost),
				"sessions":     sessions,
				"agents":       agents,
				"last_seen_at": lastStr,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"user_id": userID, "days": days, "apps": out})
}

// usageDetailEvent/usageDetailSummary/scanUsageDetailEvents/summarizeUsageDetailEvents
// are shared by UsageSessionByID and UsageRunByID - both need the identical
// full event shape (UsageEvent on the frontend) and the identical rollup
// (UsageScopeSummary), just scoped by a different WHERE column.
type usageDetailEvent struct {
	id                                                 int64
	ts                                                 time.Time
	userID, provider, model, kind                      string
	appID, agentID, runID, sessionID, servedBy, errCls *string
	promptTok, complTok, latency, attempts             int64
	cost                                               float64
	failoverTrail                                      json.RawMessage
	truncatedDropped                                   int64
	cacheHit                                           bool
	errCode, errDetail                                 *string
	upstreamStatus                                     *int
	cacheRead, cacheWrite                              int64
	agentRole, traceID                                 *string
	usageSource                                        string
}

func scanUsageDetailEvents(rows pgx.Rows) []usageDetailEvent {
	out := []usageDetailEvent{}
	for rows.Next() {
		var e usageDetailEvent
		if err := rows.Scan(
			&e.id, &e.ts, &e.userID, &e.appID, &e.agentID, &e.runID, &e.sessionID,
			&e.provider, &e.model, &e.servedBy, &e.kind,
			&e.promptTok, &e.complTok, &e.latency, &e.cost, &e.errCls,
			&e.attempts, &e.failoverTrail, &e.truncatedDropped, &e.cacheHit,
			&e.errCode, &e.upstreamStatus, &e.errDetail,
			&e.cacheRead, &e.cacheWrite, &e.agentRole, &e.traceID, &e.usageSource,
		); err == nil {
			out = append(out, e)
		}
	}
	return out
}

func usageDetailEventJSON(e usageDetailEvent) map[string]any {
	var trail any
	if len(e.failoverTrail) > 0 {
		trail = json.RawMessage(e.failoverTrail)
	}
	return map[string]any{
		"id":                 strconv.FormatInt(e.id, 10),
		"ts":                 e.ts.Format(time.RFC3339Nano),
		"user_id":            e.userID,
		"app_id":             ptrStr(e.appID),
		"agent_id":           ptrStr(e.agentID),
		"run_id":             ptrStr(e.runID),
		"session_id":         ptrStr(e.sessionID),
		"provider":           e.provider,
		"model":              e.model,
		"served_by":          ptrStrOr(e.servedBy, ""),
		"kind":               e.kind,
		"prompt_tokens":      e.promptTok,
		"completion_tokens":  e.complTok,
		"cost_usd":           round6(e.cost),
		"latency_ms":         e.latency,
		"error_class":        ptrStr(e.errCls),
		"error_code":         ptrStr(e.errCode),
		"upstream_status":    e.upstreamStatus,
		"error_detail":       ptrStr(e.errDetail),
		"attempts":           e.attempts,
		"failover_trail":     trail,
		"truncated_dropped":  e.truncatedDropped,
		"cache_hit":          e.cacheHit,
		"cache_read_tokens":  e.cacheRead,
		"cache_write_tokens": e.cacheWrite,
		"agent_role":         ptrStr(e.agentRole),
		"trace_id":           ptrStr(e.traceID),
		"usage_source":       e.usageSource,
	}
}

func summarizeUsageDetailEvents(events []usageDetailEvent) map[string]any {
	summary := map[string]any{
		"total_requests":  0,
		"total_tokens":    int64(0),
		"total_cost_usd":  0.0,
		"first_ts":        nil,
		"last_ts":         nil,
		"distinct_agents": 0,
		"distinct_runs":   0,
		"cache_hits":      0,
		"failovers":       0,
	}
	if len(events) == 0 {
		return summary
	}
	var tokens int64
	var cost float64
	agents := map[string]struct{}{}
	runs := map[string]struct{}{}
	cacheHits, failovers := 0, 0
	first, last := events[0].ts, events[0].ts
	for _, e := range events {
		tokens += e.promptTok + e.complTok
		cost += e.cost
		if e.agentID != nil {
			agents[*e.agentID] = struct{}{}
		}
		if e.runID != nil {
			runs[*e.runID] = struct{}{}
		}
		if e.cacheHit {
			cacheHits++
		}
		if e.attempts > 1 {
			failovers++
		}
		if e.ts.Before(first) {
			first = e.ts
		}
		if e.ts.After(last) {
			last = e.ts
		}
	}
	summary["total_requests"] = len(events)
	summary["total_tokens"] = tokens
	summary["total_cost_usd"] = round6(cost)
	summary["first_ts"] = first.Format(time.RFC3339Nano)
	summary["last_ts"] = last.Format(time.RFC3339Nano)
	summary["distinct_agents"] = len(agents)
	summary["distinct_runs"] = len(runs)
	summary["cache_hits"] = cacheHits
	summary["failovers"] = failovers
	return summary
}

const usageDetailEventColumns = `
	id, created_at, user_id, app_id, agent_id, run_id, external_sid,
	provider, model, COALESCE(served_by, ''), kind,
	prompt_tokens, completion_tokens, COALESCE(latency_ms, 0),
	COALESCE(total_cost_usd, 0)::float8, error_class,
	attempts, failover_trail, truncated_dropped, cache_hit,
	error_code, upstream_status, error_detail,
	cache_read_tokens, cache_write_tokens, agent_role, trace_id, usage_source
`

func (h *AdminHandler) UsageSessionByID(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	sid := pathParam(r, "session_id")
	limit, ok := mustLimit(w, r, 1000, 10000)
	if !ok {
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT `+usageDetailEventColumns+`
		FROM gateway_usage_events
		WHERE external_sid = $1 OR external_sid LIKE $3 ESCAPE '\'
		ORDER BY created_at ASC
		LIMIT $2
	`, sid, limit+1, subSessionPattern(sid))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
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
		out = append(out, usageDetailEventJSON(e))
	}
	analysis := analyzeSession(events, h.modelWindow(r.Context(), events))
	analysis.RuntimeEvents = h.sessionRuntimeEvents(r.Context(), sid, limit)
	analysis.Signals = append(analysis.Signals, runtimeSignals(analysis.RuntimeEvents, len(analysis.Turns))...)
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id": sid,
		"events":     out,
		"truncated":  truncated,
		"summary":    summarizeUsageDetailEvents(events),
		"analysis":   analysis,
	})
}

func (h *AdminHandler) UsageRunByID(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	rid := pathParam(r, "run_id")
	limit, ok := mustLimit(w, r, 1000, 10000)
	if !ok {
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT `+usageDetailEventColumns+`
		FROM gateway_usage_events
		WHERE run_id = $1
		ORDER BY created_at ASC
		LIMIT $2
	`, rid, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	events := scanUsageDetailEvents(rows)
	out := make([]map[string]any, 0, len(events))
	for _, e := range events {
		out = append(out, usageDetailEventJSON(e))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"run_id":  rid,
		"events":  out,
		"summary": summarizeUsageDetailEvents(events),
	})
}

func (h *AdminHandler) UsageLive(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	winS, _ := strconv.Atoi(r.URL.Query().Get("window_seconds"))
	if winS < 5 || winS > 300 {
		winS = 60
	}
	start := time.Now().UTC().Add(-time.Duration(winS) * time.Second)
	var requests, tokens, activeUsers, activeSessions, errors, cacheHits, failover int64
	var cost float64
	var avgLat, p50, p95, p99 *float64
	_ = h.DB.QueryRow(r.Context(), `
		SELECT
			COUNT(*),
			COALESCE(SUM(prompt_tokens+completion_tokens), 0),
			COALESCE(SUM(total_cost_usd), 0)::float8,
			COUNT(DISTINCT user_id),
			COUNT(DISTINCT external_sid) FILTER (WHERE external_sid IS NOT NULL),
			COUNT(*) FILTER (WHERE error_class IS NOT NULL AND error_class != 'cache_hit'),
			COUNT(*) FILTER (WHERE cache_hit),
			COUNT(*) FILTER (WHERE attempts > 1),
			AVG(latency_ms)::float8,
			PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY latency_ms)::float8,
			PERCENTILE_CONT(0.95) WITHIN GROUP (ORDER BY latency_ms)::float8,
			PERCENTILE_CONT(0.99) WITHIN GROUP (ORDER BY latency_ms)::float8
		FROM gateway_usage_events
		WHERE created_at >= $1
	`, start).Scan(&requests, &tokens, &cost, &activeUsers, &activeSessions, &errors, &cacheHits, &failover, &avgLat, &p50, &p95, &p99)
	rps := 0.0
	if winS > 0 {
		rps = float64(requests) / float64(winS)
	}

	// Most recent event across the whole table (indexed MAX on created_at),
	// so the panel can show "last activity Xs ago" and never look dead when
	// traffic is simply sparse - the window can be empty while the gateway is
	// perfectly alive.
	var lastEvent *time.Time
	_ = h.DB.QueryRow(r.Context(), `SELECT MAX(created_at) FROM gateway_usage_events`).Scan(&lastEvent)

	topServed, _ := h.DB.Query(r.Context(), `
		SELECT served_by, COUNT(*) AS n
		FROM gateway_usage_events WHERE created_at >= $1 AND served_by IS NOT NULL
		GROUP BY served_by ORDER BY n DESC LIMIT 8
	`, start)
	type kv map[string]any
	topSrv := []kv{}
	if topServed != nil {
		defer topServed.Close()
		for topServed.Next() {
			var k string
			var n int64
			if err := topServed.Scan(&k, &n); err == nil {
				topSrv = append(topSrv, kv{"provider": k, "requests": n})
			}
		}
	}
	topU, _ := h.DB.Query(r.Context(), `
		SELECT user_id, COUNT(*) AS n, COALESCE(SUM(total_cost_usd), 0)::float8 AS cost
		FROM gateway_usage_events WHERE created_at >= $1
		GROUP BY user_id ORDER BY n DESC LIMIT 8
	`, start)
	topUsers := []kv{}
	if topU != nil {
		defer topU.Close()
		for topU.Next() {
			var uid string
			var n int64
			var c float64
			if err := topU.Scan(&uid, &n, &c); err == nil {
				topUsers = append(topUsers, kv{"user_id": uid, "requests": n, "cost_usd": round6(c)})
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"window_seconds":    winS,
		"now":               time.Now().UTC().Format(time.RFC3339),
		"last_event_at":     nullableTime(lastEvent),
		"rps":               round2(rps),
		"requests":          requests,
		"tokens_total":      tokens,
		"cost_usd":          round6(cost),
		"active_users":      activeUsers,
		"active_sessions":   activeSessions,
		"errors":            errors,
		"cache_hits":        cacheHits,
		"failover_requests": failover,
		"avg_latency_ms":    nullableF(avgLat),
		"p50_latency_ms":    nullableF(p50),
		"p95_latency_ms":    nullableF(p95),
		"p99_latency_ms":    nullableF(p99),
		"top_served_by":     topSrv,
		"top_users":         topUsers,
	})
}

func (h *AdminHandler) UsageForecast(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	userID := pathParam(r, "user_id")
	daysLookback, _ := strconv.Atoi(r.URL.Query().Get("days_lookback"))
	if daysLookback <= 0 {
		daysLookback = 7
	}
	if daysLookback > 90 {
		daysLookback = 90
	}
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
	`, userID, start)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type day map[string]any
	series := []day{}
	totalCost := 0.0
	totalTokens := int64(0)
	totalReqs := int64(0)
	for rows.Next() {
		var d time.Time
		var req, tk int64
		var c float64
		if err := rows.Scan(&d, &req, &tk, &c); err == nil {
			series = append(series, day{
				"day": d.Format("2006-01-02"), "requests": req, "tokens": tk, "cost_usd": round6(c),
			})
			totalCost += c
			totalTokens += tk
			totalReqs += req
		}
	}
	daysRemaining := daysRemainingInMonth(now)
	if len(series) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"user_id":                 userID,
			"days_lookback":           daysLookback,
			"daily_avg_cost_usd":      0.0,
			"daily_avg_tokens":        0,
			"daily_avg_requests":      0,
			"month_to_date_cost_usd":  0.0,
			"days_remaining_in_month": daysRemaining,
			"projected_eom_cost_usd":  0.0,
			"series":                  []day{},
		})
		return
	}
	n := float64(len(series))
	avgCost := totalCost / n
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	var mtd float64
	_ = h.DB.QueryRow(r.Context(), `SELECT COALESCE(SUM(total_cost_usd), 0)::float8 FROM gateway_usage_events WHERE user_id=$1 AND created_at >= $2`, userID, monthStart).Scan(&mtd)
	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":                 userID,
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

func daysRemainingInMonth(now time.Time) int {
	nextMonth := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	return int(nextMonth.Sub(now).Hours() / 24)
}

func (h *AdminHandler) UsageConversations(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 7, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	appID := r.URL.Query().Get("app_id")
	userID := r.URL.Query().Get("user_id")
	start, end := win.From, win.Until()

	args := []any{start, end}
	whereExtra := ""
	if appID != "" {
		args = append(args, appID)
		whereExtra += " AND app_id = $" + strconv.Itoa(len(args))
	}
	if userID != "" {
		args = append(args, userID)
		whereExtra += " AND user_id = $" + strconv.Itoa(len(args))
	}

	var totalSessions, single int64
	var avgEvents, medEvents, p95Events, maxEvents float64
	_ = h.DB.QueryRow(r.Context(), `
		WITH per_sess AS (
			SELECT external_sid, COUNT(*) AS events FROM gateway_usage_events
			WHERE created_at >= $1 AND created_at < $2 AND external_sid IS NOT NULL`+whereExtra+`
			GROUP BY external_sid
		)
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE events = 1),
		       COALESCE(AVG(events), 0)::float8,
		       COALESCE(PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY events), 0)::float8,
		       COALESCE(PERCENTILE_CONT(0.95) WITHIN GROUP (ORDER BY events), 0)::float8,
		       COALESCE(MAX(events), 0)::float8
		FROM per_sess
	`, args...).Scan(&totalSessions, &single, &avgEvents, &medEvents, &p95Events, &maxEvents)

	byApp := []map[string]any{}
	if appID == "" {
		rows, _ := h.DB.Query(r.Context(), `
			WITH per_sess AS (
				SELECT app_id, external_sid, COUNT(*) AS events FROM gateway_usage_events
				WHERE created_at >= $1 AND created_at < $2 AND external_sid IS NOT NULL AND app_id IS NOT NULL`+whereExtra+`
				GROUP BY app_id, external_sid
			)
			SELECT app_id,
			       COUNT(*) AS sessions,
			       COALESCE(AVG(events), 0)::float8 AS avg_events,
			       COALESCE(PERCENTILE_CONT(0.95) WITHIN GROUP (ORDER BY events), 0)::float8 AS p95_events,
			       COALESCE(MAX(events), 0)::int8 AS max_events
			FROM per_sess GROUP BY app_id ORDER BY sessions DESC LIMIT 50
		`, args...)
		if rows != nil {
			defer rows.Close()
			for rows.Next() {
				var aid string
				var ses, maxEvts int64
				var ae, p95Evts float64
				if err := rows.Scan(&aid, &ses, &ae, &p95Evts, &maxEvts); err == nil {
					byApp = append(byApp, map[string]any{
						"app_id":                 aid,
						"sessions":               ses,
						"avg_events_per_session": round2(ae),
						"p95_events_per_session": round2(p95Evts),
						"max_events_per_session": maxEvts,
					})
				}
			}
		}
	}

	res := map[string]any{
		"days":                      days,
		"app_id":                    nullableStr(appID),
		"user_id":                   nullableStr(userID),
		"total_sessions":            totalSessions,
		"single_event_sessions":     single,
		"avg_events_per_session":    round2(avgEvents),
		"median_events_per_session": round2(medEvents),
		"p95_events_per_session":    round2(p95Events),
		"max_events_per_session":    int64(maxEvents),
		"by_app":                    byApp,
	}
	writeJSON(w, http.StatusOK, res)
}

func nullableStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullableF(p *float64) any {
	if p == nil {
		return nil
	}
	return round2(*p)
}

func nullableTime(p *time.Time) any {
	if p == nil {
		return nil
	}
	return p.UTC().Format(time.RFC3339)
}

func (h *AdminHandler) UsageSessionsList(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	q := r.URL.Query()
	win, okW := mustWindow(w, r, 7, h.MaxDays)
	if !okW {
		return
	}
	days := win.Days()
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
	byUser := q.Get("group") == "user"
	order, ok := sessionOrder(q.Get("sort"), q.Get("order"), byUser)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "sort must be one of last_seen, cost, tokens, events, errors, agents, sessions; order asc or desc"})
		return
	}
	root := `CASE WHEN position('::' IN external_sid) > 0 THEN substring(external_sid FROM 1 FOR position('::' IN external_sid) - 1) ELSE external_sid END`
	conditions := []string{"created_at >= $1", "created_at < $2", "external_sid IS NOT NULL"}
	args := []any{win.From, win.To}
	add := func(cond string, v any) {
		args = append(args, v)
		conditions = append(conditions, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	userID, appID := q.Get("user_id"), q.Get("app_id")
	if userID != "" {
		add("user_id = ?", userID)
	}
	if appID != "" {
		add("app_id = ?", appID)
	}
	if text := strings.TrimSpace(strings.ToLower(q.Get("q"))); text != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(text) + "%"
		args = append(args, like)
		n := strconv.Itoa(len(args))
		conditions = append(conditions, "(LOWER(external_sid) LIKE $"+n+" ESCAPE '\\' OR LOWER(COALESCE(app_id, '')) LIKE $"+n+" ESCAPE '\\' OR LOWER(COALESCE(user_id, '')) LIKE $"+n+" ESCAPE '\\')")
	}
	having := ""
	if q.Get("errors") == "true" {
		having = "HAVING COUNT(*) FILTER (WHERE error_class IS NOT NULL AND error_class <> '') > 0"
	}
	key, group := root, root
	if byUser {
		key, group = "COALESCE(user_id, 'unknown')", "COALESCE(user_id, 'unknown')"
	}
	args = append(args, limit+1, offset)
	sql := `
		SELECT
			` + key + ` AS k,
			MAX(user_id) AS user_id,
			MAX(app_id) AS app_id,
			MIN(created_at) AS first_seen_at,
			MAX(created_at) AS last_seen_at,
			COUNT(*) AS events,
			COALESCE(SUM(prompt_tokens), 0)::bigint AS prompt_tokens,
			COALESCE(SUM(completion_tokens), 0)::bigint AS completion_tokens,
			COALESCE(SUM(total_cost_usd), 0)::float8 AS cost_usd,
			COUNT(DISTINCT external_sid) AS distinct_agents,
			COUNT(DISTINCT ` + root + `) AS sessions,
			COUNT(*) FILTER (WHERE error_class IS NOT NULL AND error_class <> '') AS errors,
			COUNT(*) FILTER (WHERE cache_hit) AS cache_hits,
			COUNT(*) FILTER (WHERE attempts > 1) AS failovers
		FROM gateway_usage_events
		WHERE ` + strings.Join(conditions, " AND ") + `
		GROUP BY ` + group + `
		` + having + `
		ORDER BY ` + order + `
		LIMIT $` + strconv.Itoa(len(args)-1) + ` OFFSET $` + strconv.Itoa(len(args))
	rows, err := h.DB.Query(r.Context(), sql, args...)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var k string
		var uid, aid *string
		var firstSeen, lastSeen *time.Time
		var events, promptTok, complTok, distinctAgents, sessionCount, errCount, cacheHits, failovers int64
		var costUSD float64
		if err := rows.Scan(&k, &uid, &aid, &firstSeen, &lastSeen,
			&events, &promptTok, &complTok, &costUSD, &distinctAgents, &sessionCount, &errCount, &cacheHits, &failovers); err != nil {
			continue
		}
		row := map[string]any{
			"user_id":           ptrStr(uid),
			"app_id":            ptrStr(aid),
			"first_seen_at":     ptrTime(firstSeen),
			"last_seen_at":      ptrTime(lastSeen),
			"events":            events,
			"prompt_tokens":     promptTok,
			"completion_tokens": complTok,
			"cost_usd":          round6(costUSD),
			"distinct_agents":   distinctAgents,
			"sessions":          sessionCount,
			"errors":            errCount,
			"cache_hits":        cacheHits,
			"failovers":         failovers,
		}
		if !byUser {
			row["session_id"] = k
		}
		out = append(out, row)
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	resp := map[string]any{"days": days, "user_id": nilIfEmpty(userID), "app_id": nilIfEmpty(appID), "has_more": more, "offset": offset}
	if byUser {
		resp["users"] = out
	} else {
		resp["sessions"] = out
	}
	writeJSON(w, http.StatusOK, resp)
}

func nilIfEmpty(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func (h *AdminHandler) UsageAnomalies(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	daysBaseline, _ := strconv.Atoi(r.URL.Query().Get("days_baseline"))
	if daysBaseline < 3 || daysBaseline > 90 {
		daysBaseline = 14
	}
	zThresh, _ := strconv.ParseFloat(r.URL.Query().Get("z_threshold"), 64)
	if zThresh < 0.5 || zThresh > 10 {
		zThresh = 2.0
	}
	limit, okL := mustLimit(w, r, 50, 200)
	if !okL {
		return
	}
	now := time.Now().UTC()
	yStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	yEnd := yStart.AddDate(0, 0, 1)
	baseStart := yStart.AddDate(0, 0, -daysBaseline)

	rows, err := h.DB.Query(r.Context(), `
		WITH y AS (
			SELECT user_id, model,
			       COUNT(*) AS requests,
			       COALESCE(SUM(total_cost_usd), 0)::float8 AS cost
			FROM gateway_usage_events
			WHERE created_at >= $1 AND created_at < $2
			GROUP BY user_id, model
		),
		b AS (
			SELECT user_id, model,
			       SUM(daily_count)::float8 / $4::float8 AS avg_req,
			       COALESCE(SUM(daily_cost), 0)::float8 / $4::float8 AS avg_cost,
			       COALESCE(STDDEV_SAMP(daily_count), 0)::float8 AS std_req,
			       COALESCE(STDDEV_SAMP(daily_cost), 0)::float8 AS std_cost
			FROM (
				SELECT user_id, model,
				       date_trunc('day', created_at) AS d,
				       COUNT(*) AS daily_count,
				       SUM(total_cost_usd) AS daily_cost
				FROM gateway_usage_events
				WHERE created_at >= $3 AND created_at < $1
				GROUP BY user_id, model, d
			) sub
			GROUP BY user_id, model
		)
		SELECT y.user_id, y.model, y.requests, y.cost,
		       b.avg_req, b.std_req, b.avg_cost, b.std_cost
		FROM y JOIN b USING (user_id, model)
		WHERE
		    (b.std_req > 0 AND (y.requests - b.avg_req) / b.std_req > $5) OR
		    (b.std_cost > 0 AND (y.cost - b.avg_cost) / b.std_cost > $5)
		ORDER BY GREATEST(
		    CASE WHEN b.std_req > 0 THEN (y.requests - b.avg_req) / b.std_req ELSE 0 END,
		    CASE WHEN b.std_cost > 0 THEN (y.cost - b.avg_cost) / b.std_cost ELSE 0 END
		) DESC
		LIMIT $6
	`, yStart, yEnd, baseStart, daysBaseline, zThresh, limit)
	anomalies := []map[string]any{}
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var uid, model string
			var req int64
			var cost, avgReq, stdReq, avgCost, stdCost float64
			if err := rows.Scan(&uid, &model, &req, &cost, &avgReq, &stdReq, &avgCost, &stdCost); err == nil {
				zReq := 0.0
				if stdReq > 0 {
					zReq = (float64(req) - avgReq) / stdReq
				}
				zCost := 0.0
				if stdCost > 0 {
					zCost = (cost - avgCost) / stdCost
				}
				// The WHERE clause above only ever selects the positive
				// side of the z-score (requests/cost above baseline), so
				// every row returned here is a spike - there is no
				// drop/idle detection query yet. z_score is whichever of
				// the two metrics tripped the threshold (matches the
				// ORDER BY GREATEST(...) used to rank rows).
				zScore := zReq
				if zCost > zScore {
					zScore = zCost
				}
				anomalies = append(anomalies, map[string]any{
					"user_id":                uid,
					"model":                  model,
					"kind":                   "spike",
					"z_score":                round2(zScore),
					"yesterday_requests":     req,
					"yesterday_cost_usd":     round6(cost),
					"baseline_mean_requests": round2(avgReq),
					"baseline_mean_cost_usd": round6(avgCost),
					"baseline_std_requests":  round2(stdReq),
					"baseline_std_cost_usd":  round6(stdCost),
					"baseline_active_days":   daysBaseline,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"days_baseline":  daysBaseline,
		"z_threshold":    zThresh,
		"yesterday_date": yStart.Format("2006-01-02"),
		"anomalies":      anomalies,
	})
}

func (h *AdminHandler) UsagePivot(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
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
		rowDim = "provider"
	}
	if colDim == "" {
		colDim = "model"
	}
	allowed := map[string]string{
		"user_id":   "user_id",
		"app_id":    "app_id",
		"agent_id":  "agent_id",
		"model":     "model",
		"provider":  "provider",
		"served_by": "served_by",
		"day":       "date_trunc('day', created_at)::text",
		"hour":      "date_trunc('hour', created_at)::text",
		"week":      "date_trunc('week', created_at)::text",
		"month":     "date_trunc('month', created_at)::text",
	}
	rowExpr, ok1 := allowed[rowDim]
	colExpr, ok2 := allowed[colDim]
	if !ok1 || !ok2 {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_dim", "row/col not valid"))
		return
	}
	if rowDim == colDim {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_dim", "row and col must differ"))
		return
	}
	values := map[string]string{
		"requests":       "COUNT(*)",
		"tokens_total":   "COALESCE(SUM(prompt_tokens+completion_tokens), 0)",
		"tokens_input":   "COALESCE(SUM(prompt_tokens), 0)",
		"tokens_output":  "COALESCE(SUM(completion_tokens), 0)",
		"cost_usd":       "COALESCE(SUM(total_cost_usd), 0)",
		"avg_latency_ms": "COALESCE(AVG(latency_ms), 0)",
		"errors":         "COUNT(*) FILTER (WHERE error_class IS NOT NULL AND error_class != 'cache_hit')",
		"cache_hits":     "COUNT(*) FILTER (WHERE cache_hit)",
		"failovers":      "COUNT(*) FILTER (WHERE attempts > 1)",
	}
	value := r.URL.Query().Get("value")
	if value == "" {
		value = "requests"
	}
	valExpr, ok3 := values[value]
	if !ok3 {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_value", "value not valid"))
		return
	}
	win, ok := mustWindow(w, r, 7, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	maxRows := parseCap(r, "max_rows", 30, 200)
	maxCols := parseCap(r, "max_cols", 30, 200)
	start, end := win.From, win.Until()

	where := []string{"created_at >= $1", "created_at < $2"}
	args := []any{start, end}
	if uid := strings.TrimSpace(r.URL.Query().Get("user_id")); uid != "" {
		args = append(args, uid)
		where = append(where, fmt.Sprintf("user_id = $%d", len(args)))
	}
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
		GROUP BY 1, 2
		ORDER BY 1, 2
	`, args...)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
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

	// Cap to the top-N rows/cols by aggregate value so a high-cardinality
	// dimension (user_id over a year, day over a year, ...) can't blow up
	// the payload - matches what the dashboard's "truncated to N × N"
	// badge has always claimed, but which this endpoint never actually
	// enforced (every row/col was always returned, `truncated` was a
	// hardcoded `false`).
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
	for k := range topRowKeys {
		rowOut[k] = round6(rowKeys[k])
	}
	colOut := map[string]float64{}
	for k := range topColKeys {
		colOut[k] = round6(colKeys[k])
	}
	rkeysList := make([]string, 0, len(topRowKeys))
	for k := range topRowKeys {
		rkeysList = append(rkeysList, k)
	}
	ckeysList := make([]string, 0, len(topColKeys))
	for k := range topColKeys {
		ckeysList = append(ckeysList, k)
	}
	sort.Strings(rkeysList)
	sort.Strings(ckeysList)

	availableDims := []string{"user_id", "app_id", "agent_id", "model", "provider", "served_by", "day", "hour", "week", "month"}
	availableValues := []string{"requests", "tokens_total", "tokens_input", "tokens_output", "cost_usd", "avg_latency_ms", "errors", "cache_hits", "failovers"}
	writeJSON(w, http.StatusOK, map[string]any{
		"days":             days,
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
		"available_dims":   availableDims,
		"available_values": availableValues,
	})
}

// parseCap parses a positive-int query param (max_rows/max_cols), falling
// back to def when absent/invalid/out of [1, max].
func parseCap(r *http.Request, param string, def, max int) int {
	raw := r.URL.Query().Get(param)
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 1 || v > max {
		return def
	}
	return v
}

// topNKeys returns the n keys with the highest values (ties broken by
// key for determinism). Used to cap a pivot dimension's cardinality.
func topNKeys(m map[string]float64, n int) map[string]struct{} {
	type kv struct {
		k string
		v float64
	}
	list := make([]kv, 0, len(m))
	for k, v := range m {
		list = append(list, kv{k, v})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].v != list[j].v {
			return list[i].v > list[j].v
		}
		return list[i].k < list[j].k
	})
	if n > len(list) {
		n = len(list)
	}
	out := make(map[string]struct{}, n)
	for _, e := range list[:n] {
		out[e.k] = struct{}{}
	}
	return out
}

func (h *AdminHandler) UsageCompareAliases(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if r.URL.Query().Get("source") == "" {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"detail": []map[string]any{{
				"type": "missing", "loc": []any{"query", "source"},
				"msg": "Field required", "input": nil,
			}},
		})
		return
	}
	if r.URL.Query().Get("candidates") == "" {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"detail": []map[string]any{{
				"type": "missing", "loc": []any{"query", "candidates"},
				"msg": "Field required", "input": nil,
			}},
		})
		return
	}
	win, ok := mustWindow(w, r, 7, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	start, end := win.From, win.Until()
	rows, err := h.DB.Query(r.Context(), `
		SELECT model,
		       COUNT(*) AS requests,
		       COALESCE(AVG(latency_ms), 0)::float8 AS avg_lat,
		       COALESCE(AVG(total_cost_usd), 0)::float8 AS avg_cost,
		       COALESCE(AVG(prompt_tokens), 0)::float8 AS avg_in,
		       COALESCE(AVG(completion_tokens), 0)::float8 AS avg_out,
		       COUNT(*) FILTER (WHERE error_class IS NOT NULL) AS errors
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $2
		GROUP BY model ORDER BY requests DESC LIMIT 100
	`, start, end)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type alias map[string]any
	out := []alias{}
	for rows.Next() {
		var modelN *string
		var req, errs int64
		var lat, cost, ai, ao float64
		if err := rows.Scan(&modelN, &req, &lat, &cost, &ai, &ao, &errs); err == nil {
			m := ""
			if modelN != nil {
				m = *modelN
			}
			out = append(out, alias{
				"model": m, "requests": req,
				"avg_latency_ms":        round2(lat),
				"avg_cost_usd":          round6(cost),
				"avg_prompt_tokens":     round2(ai),
				"avg_completion_tokens": round2(ao),
				"errors":                errs,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "aliases": out})
}

func (h *AdminHandler) AuditTimeline(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 30, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	limit, okL := mustLimit(w, r, 200, 1000)
	if !okL {
		return
	}
	userID := r.URL.Query().Get("user_id")
	kindsParam := r.URL.Query().Get("kinds")
	var kinds []string
	if kindsParam != "" {
		for _, k := range splitCSV(kindsParam) {
			kinds = append(kinds, k)
		}
	}
	allowed := map[string]bool{}
	for _, k := range kinds {
		allowed[k] = true
	}
	start := win.From

	events := []map[string]any{}
	if len(allowed) == 0 || allowed["plan_change"] {
		args := []any{start, limit}
		extra := ""
		if userID != "" {
			args = append(args, userID)
			extra = " AND user_id = $3"
		}
		rows, err := h.DB.Query(r.Context(), `
			SELECT id, user_id, from_plan_id, to_plan_id, changed_by, change_kind, reason, changed_at
			FROM gateway_user_plan_history
			WHERE changed_at >= $1`+extra+`
			ORDER BY changed_at DESC
			LIMIT $2
		`, args...)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var id int64
				var uid, fromP, toP, changedBy, changeKind, reason *string
				var changedAt time.Time
				if err := rows.Scan(&id, &uid, &fromP, &toP, &changedBy, &changeKind, &reason, &changedAt); err == nil {
					events = append(events, map[string]any{
						"ts":       changedAt.Format(time.RFC3339),
						"kind":     "plan_change",
						"subkind":  ptrStrOr(changeKind, ""),
						"actor_id": ptrStr(changedBy),
						"user_id":  ptrStr(uid),
						"summary":  summarizePlanChange(ptrStrOr(changeKind, ""), ptrStrOr(fromP, ""), ptrStrOr(toP, "")),
						"details": map[string]any{
							"from_plan_id": ptrStr(fromP),
							"to_plan_id":   ptrStr(toP),
							"reason":       ptrStr(reason),
						},
					})
				}
			}
		}
	}

	if (len(allowed) == 0 || allowed["model_modified"]) && userID == "" {
		rows, _ := h.DB.Query(r.Context(), `
			SELECT alias, provider_slug, real_model_id, updated_at, created_at
			FROM gateway_models
			WHERE updated_at >= $1
			ORDER BY updated_at DESC LIMIT $2
		`, start, limit)
		if rows != nil {
			defer rows.Close()
			for rows.Next() {
				var alias, provSlug, realModel string
				var updatedAt, createdAt time.Time
				if err := rows.Scan(&alias, &provSlug, &realModel, &updatedAt, &createdAt); err == nil {
					isCreate := updatedAt.Sub(createdAt).Abs() < time.Second
					sub := "updated"
					word := "updated"
					if isCreate {
						sub = "created"
						word = "created"
					}
					events = append(events, map[string]any{
						"ts":       updatedAt.Format(time.RFC3339),
						"kind":     "model_modified",
						"subkind":  sub,
						"actor_id": nil,
						"user_id":  nil,
						"summary":  fmt.Sprintf("Model `%s` %s (%s / %s)", alias, word, provSlug, realModel),
						"details": map[string]any{
							"alias":         alias,
							"provider_slug": provSlug,
							"real_model_id": realModel,
						},
					})
				}
			}
		}
	}
	if (len(allowed) == 0 || allowed["provider_modified"]) && userID == "" {
		rows, _ := h.DB.Query(r.Context(), `
			SELECT slug, name, updated_at, created_at
			FROM gateway_providers
			WHERE updated_at >= $1
			ORDER BY updated_at DESC LIMIT $2
		`, start, limit)
		if rows != nil {
			defer rows.Close()
			for rows.Next() {
				var slug, name string
				var updatedAt, createdAt time.Time
				if err := rows.Scan(&slug, &name, &updatedAt, &createdAt); err == nil {
					isCreate := updatedAt.Sub(createdAt).Abs() < time.Second
					sub := "updated"
					word := "updated"
					if isCreate {
						sub = "created"
						word = "created"
					}
					summary := fmt.Sprintf("Provider `%s` %s", slug, word)
					if name != "" {
						summary += " (" + name + ")"
					}
					events = append(events, map[string]any{
						"ts":       updatedAt.Format(time.RFC3339),
						"kind":     "provider_modified",
						"subkind":  sub,
						"actor_id": nil,
						"user_id":  nil,
						"summary":  summary,
						"details":  map[string]any{"slug": slug, "name": name},
					})
				}
			}
		}
	}

	sortEventsByTSDesc(events)
	if len(events) > limit {
		events = events[:limit]
	}

	var kindsList any = nil
	if len(kinds) > 0 {
		kindsList = kinds
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"days":    days,
		"limit":   limit,
		"user_id": nullableStr(userID),
		"kinds":   kindsList,
		"events":  events,
		"sources": map[string]string{
			"plan_change":       "gateway_user_plan_history (full append-only history)",
			"model_modified":    "gateway_models.updated_at (last-modified only)",
			"provider_modified": "gateway_providers.updated_at (last-modified only)",
		},
	})
}

func sortEventsByTSDesc(events []map[string]any) {
	for i := 0; i < len(events); i++ {
		for j := i + 1; j < len(events); j++ {
			a, _ := events[i]["ts"].(string)
			b, _ := events[j]["ts"].(string)
			if b > a {
				events[i], events[j] = events[j], events[i]
			}
		}
	}
}

func splitCSV(s string) []string {
	out := []string{}
	cur := ""
	for _, c := range s {
		if c == ',' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
		} else {
			cur += string(c)
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func summarizePlanChange(kind, from, to string) string {
	switch kind {
	case "initial":
		t := to
		if t == "" {
			t = "?"
		}
		return "Initial plan: " + t
	case "upgrade":
		return "Upgrade: " + orQ(from) + " → " + orQ(to)
	case "downgrade":
		return "Downgrade: " + orQ(from) + " → " + orQ(to)
	case "cancel":
		return "Cancelled: " + orQ(from)
	case "reactivate":
		return "Reactivated: " + orQ(to)
	}
	return "Plan change: " + orQ(from) + " → " + orQ(to)
}

func orQ(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

// UsageLiveSessions lists the conversations that made a model call in the
// last window_seconds (default 300), most recent first. Sub-agent sessions,
// named "<session>::...", are folded into the conversation they belong to.
func (h *AdminHandler) UsageLiveSessions(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	winS, _ := strconv.Atoi(r.URL.Query().Get("window_seconds"))
	if winS < 10 || winS > 3600 {
		winS = 300
	}
	limit, ok := mustLimit(w, r, 20, 200)
	if !ok {
		return
	}
	now := time.Now().UTC()
	rows, err := h.DB.Query(r.Context(), `
		SELECT external_sid, MAX(user_id), MAX(app_id), MAX(model),
		       COUNT(*),
		       COALESCE(SUM(prompt_tokens + completion_tokens), 0),
		       COALESCE(SUM(total_cost_usd), 0)::float8,
		       COUNT(*) FILTER (WHERE error_class IS NOT NULL AND error_class != 'cache_hit'),
		       MIN(created_at), MAX(created_at)
		FROM gateway_usage_events
		WHERE created_at >= $1 AND external_sid IS NOT NULL
		GROUP BY external_sid
	`, now.Add(-time.Duration(winS)*time.Second))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type liveSession struct {
		SessionID   string    `json:"session_id"`
		UserID      string    `json:"user_id"`
		AppID       string    `json:"app_id"`
		Model       string    `json:"model"`
		Calls       int64     `json:"calls"`
		Agents      int64     `json:"agents"`
		Tokens      int64     `json:"tokens"`
		CostUSD     float64   `json:"cost_usd"`
		Errors      int64     `json:"errors"`
		FirstCallAt time.Time `json:"first_call_at"`
		LastCallAt  time.Time `json:"last_call_at"`
	}
	byRoot := map[string]*liveSession{}
	for rows.Next() {
		var sid string
		var user, app, model *string
		var calls, tokens, errs int64
		var cost float64
		var first, last time.Time
		if rows.Scan(&sid, &user, &app, &model, &calls, &tokens, &cost, &errs, &first, &last) != nil {
			continue
		}
		root, _, sub := strings.Cut(sid, "::")
		s := byRoot[root]
		if s == nil {
			s = &liveSession{SessionID: root, Agents: 1, FirstCallAt: first, LastCallAt: last}
			byRoot[root] = s
		}
		if !sub || s.UserID == "" {
			s.UserID, s.AppID, s.Model = ptrStrOr(user, s.UserID), ptrStrOr(app, s.AppID), ptrStrOr(model, s.Model)
		}
		if sub {
			s.Agents++
		}
		s.Calls += calls
		s.Tokens += tokens
		s.CostUSD += cost
		s.Errors += errs
		if first.Before(s.FirstCallAt) {
			s.FirstCallAt = first
		}
		if last.After(s.LastCallAt) {
			s.LastCallAt = last
		}
	}
	rows.Close()
	out := make([]*liveSession, 0, len(byRoot))
	for _, s := range byRoot {
		s.CostUSD = round6(s.CostUSD)
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastCallAt.After(out[j].LastCallAt) })
	total := len(out)
	if len(out) > limit {
		out = out[:limit]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"window_seconds": winS,
		"now":            now.Format(time.RFC3339),
		"total":          total,
		"sessions":       out,
	})
}

func (h *AdminHandler) UsersQuotaState(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	userID := pathParam(r, "user_id")
	var planID, planName *string
	var effective, counters []byte
	var blockedUntil, blockReason, blockMetric *string
	err := h.DB.QueryRow(r.Context(), `
		SELECT $1::text, up.plan_id, p.name,
		       COALESCE(up.override_quota_def, p.quota_def),
		       b.blocked_until::text, b.reason, b.metric,
		       (SELECT jsonb_object_agg(c.metric || ':' || c.window_key, c.value)
		          FROM gateway_quota_counters c WHERE c.user_id = $1)
		FROM (SELECT 1) one
		LEFT JOIN gateway_user_plans up ON up.user_id = $1
		LEFT JOIN gateway_plans p ON p.id = up.plan_id
		LEFT JOIN gateway_quota_blocks b ON b.user_id = $1 AND b.blocked_until > NOW()
		LIMIT 1
	`, userID).Scan(&userID, &planID, &planName, &effective, &blockedUntil, &blockReason, &blockMetric, &counters)
	if err != nil {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "user_not_found"))
		return
	}
	var effOut, ctrOut any = nil, nil
	if len(effective) > 0 && string(effective) != "null" {
		effOut = jsonRaw(effective)
	}
	if len(counters) > 0 && string(counters) != "null" {
		ctrOut = jsonRaw(counters)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":             userID,
		"plan_id":             ptrStr(planID),
		"plan_name":           ptrStr(planName),
		"effective_quota_def": effOut,
		"blocked_until":       ptrStr(blockedUntil),
		"block_reason":        ptrStr(blockReason),
		"block_metric":        ptrStr(blockMetric),
		"counters":            ctrOut,
	})
}

func (h *AdminHandler) UsageTopUsersMonth(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT user_id, count(*), sum(prompt_tokens + completion_tokens)::bigint, sum(total_cost_usd),
		       avg(latency_ms)::bigint, max(created_at)
		FROM gateway_usage_events
		WHERE created_at >= date_trunc('month', NOW())
		GROUP BY user_id
		ORDER BY sum(total_cost_usd) DESC
		LIMIT 50
	`)
	type row map[string]any
	out := []row{}
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var uid string
			var eventCount, tokens *int64
			var cost, avgLat *float64
			var lastEventAt *time.Time
			if err := rows.Scan(&uid, &eventCount, &tokens, &cost, &avgLat, &lastEventAt); err == nil {
				var ec, tk any
				if eventCount != nil {
					ec = *eventCount
				}
				if tokens != nil {
					tk = *tokens
				}
				var c, l any
				if cost != nil {
					c = round6(*cost)
				}
				if avgLat != nil {
					l = round2(*avgLat)
				}
				var le any
				if lastEventAt != nil {
					le = lastEventAt.Format(time.RFC3339)
				}
				out = append(out, row{
					"user_id":        uid,
					"event_count":    ec,
					"tokens_month":   tk,
					"cost_month_usd": c,
					"avg_latency_ms": l,
					"last_event_at":  le,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(out), "rows": out})
}

func (h *AdminHandler) UsageHourlyHeatmap(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 7, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	start, end := win.From, win.Until()
	rows, err := h.DB.Query(r.Context(), `
		SELECT EXTRACT(DOW FROM created_at AT TIME ZONE 'UTC')::int AS dow,
		       EXTRACT(HOUR FROM created_at AT TIME ZONE 'UTC')::int AS hour,
		       COUNT(*) AS n,
		       COALESCE(SUM(prompt_tokens+completion_tokens), 0)::int8 AS tokens
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $2
		GROUP BY 1, 2 ORDER BY 1, 2
	`, start, end)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type cell map[string]any
	out := []cell{}
	for rows.Next() {
		var dow, hour int
		var n, tk int64
		if err := rows.Scan(&dow, &hour, &n, &tk); err == nil {
			out = append(out, cell{"dow": dow, "hour": hour, "requests": n, "tokens": tk})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "cells": out})
}

func (h *AdminHandler) UsageTimelineStacked(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 14, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	dim := r.URL.Query().Get("dimension")
	if dim == "" {
		dim = r.URL.Query().Get("dim")
	}
	if dim == "" {
		dim = "provider"
	}
	if dim != "provider" && dim != "model" && dim != "served_by" && dim != "app_id" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_dim", "dim must be provider|model|served_by|app_id"))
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
		WHERE created_at >= $1 AND created_at < $2
		GROUP BY 1, 2 ORDER BY 1, 2
	`, start, win.Until())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	defer rows.Close()
	type cell map[string]any
	out := []cell{}
	for rows.Next() {
		var day time.Time
		var dimVal string
		var v float64
		if err := rows.Scan(&day, &dimVal, &v); err == nil {
			out = append(out, cell{"date": day.Format("2006-01-02"), "dimension": dimVal, "value": round6(v)})
		}
	}
	dims := map[string]bool{}
	for _, c := range out {
		if d, ok := c["dimension"].(string); ok {
			dims[d] = true
		}
	}
	topDims := []string{}
	for d := range dims {
		topDims = append(topDims, d)
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "dimension": dim, "metric": metric, "series": out, "top_dimensions": topDims})
}

func (h *AdminHandler) UserQuotaStateV2(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	userID := pathParam(r, "user_id")

	var planIDPtr *string
	var overrideRaw, extraRaw []byte
	var walletBalance, walletGranted float64
	hasRow := false
	err := h.DB.QueryRow(r.Context(), `
		SELECT plan_id, override_quota_def, extra_usage_def,
		       COALESCE(overage_balance_usd, 0), COALESCE(overage_granted_total_usd, 0)
		FROM gateway_user_plans WHERE user_id=$1
	`, userID).Scan(&planIDPtr, &overrideRaw, &extraRaw, &walletBalance, &walletGranted)
	if err == nil {
		hasRow = true
	}

	def, _, _ := h.Plans.ResolveForUser(r.Context(), userID)

	counters := loadCountersForUser(r.Context(), h.DB, userID)

	// Real sticky block from the engine's RAM state (pure read, no side
	// effect) so the dashboard reflects whether the user is ACTUALLY blocked
	// — previously hard-coded to nil, which hid every block.
	var blocked bool
	var blockInfo any = nil
	if h.Engine != nil {
		if b := h.Engine.CheckBlock(userID); b != nil {
			blocked = true
			blockInfo = map[string]any{
				"reason": b.Reason,
				"metric": b.Metric,
				"window": b.Window,
				"limit":  b.Limit,
				"actual": b.Actual,
				"until":  b.BlockedUntil.UTC().Format(time.RFC3339),
			}
		}
	}

	var planID any = nil
	if hasRow && planIDPtr != nil {
		planID = *planIDPtr
	}
	var override any = nil
	hasOverride := false
	if hasRow && len(overrideRaw) > 0 && string(overrideRaw) != "null" && string(overrideRaw) != "{}" {
		override = jsonRaw(overrideRaw)
		hasOverride = true
	}
	var extra any = nil
	if hasRow && len(extraRaw) > 0 && string(extraRaw) != "null" && string(extraRaw) != "{}" {
		extra = jsonRaw(extraRaw)
	}
	var effective any = nil
	if def != nil {
		effective = def
	}
	_ = hasRow

	writeJSON(w, http.StatusOK, map[string]any{
		"user_id":            userID,
		"plan_id":            planID,
		"effective_limits":   effective,
		"has_override":       hasOverride,
		"override_quota_def": override,
		"extra_usage_def":    extra,
		// USD overage wallet: cash consumed after the plan limit, persists
		// across cycles. balance = remaining, granted_total = lifetime added.
		"overage_balance_usd":       walletBalance,
		"overage_granted_total_usd": walletGranted,
		"usage": map[string]any{
			"user_id":    userID,
			"blocked":    blocked,
			"block_info": blockInfo,
			"counters":   counters,
		},
	})
}

// UsageRequestsList is the admin-wide counterpart of UserHandler.UsageMeRequests
// (user.go): every request across every user, not scoped to one caller.
// This console has no separate "regular user" audience - any authenticated
// operator sees everyone, same as the rest of /admin/usage/*. An optional
// user_id narrows to one account (drill-down from the by-app/by-user views).
//
// Two queries, same filters:
//  1. summary: COUNT/SUM/AVG over the whole filtered window - the
//     aggregation strip above the table. Always time-bounded by `days`
//     (default 7, max 365, same convention as every other /admin/usage/*
//     endpoint) so it stays a bounded index range scan, never a full-table
//     aggregate - the table keeps every event forever and is never pruned.
//  2. items: the same filters + the same days bound, keyset-paginated on
//     (created_at, id) - never OFFSET, which degrades with history depth.
//     Because both queries share one WHERE clause, the summary strip always
//     describes exactly the rows the table is paging through, never a
//     mismatched wider or narrower set.
func (h *AdminHandler) UsageRequestsList(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	if h.DB == nil {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("unavailable", "usage store offline"))
		return
	}

	limit, ok := mustLimit(w, r, 50, 200)
	if !ok {
		return
	}
	win, ok := mustWindow(w, r, 7, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	start, end := win.From, win.Until()

	q := r.URL.Query()
	userID := strings.TrimSpace(q.Get("user_id"))
	model := strings.TrimSpace(q.Get("model"))
	appID := strings.TrimSpace(q.Get("app_id"))
	sessionID := strings.TrimSpace(q.Get("session_id"))
	traceID := strings.TrimSpace(q.Get("trace_id"))

	// Shared by both queries below - built once, cursor appended only to
	// the list query's own copy.
	filterArgs := []any{start, end}
	filterWhere := "created_at >= $1 AND created_at < $2"
	if userID != "" {
		filterArgs = append(filterArgs, userID)
		filterWhere += fmt.Sprintf(" AND user_id = $%d", len(filterArgs))
	}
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
		var reqCount, promptTok, complTok, cacheRead, cacheWrite, errCount, distUsers, distModels int64
		var cost, avgLat float64
		err := h.DB.QueryRow(r.Context(), `
			SELECT COUNT(*),
			       COALESCE(SUM(prompt_tokens), 0), COALESCE(SUM(completion_tokens), 0),
			       COALESCE(SUM(cache_read_tokens), 0), COALESCE(SUM(cache_write_tokens), 0),
			       COALESCE(SUM(total_cost_usd), 0)::float8,
			       COALESCE(AVG(latency_ms), 0)::float8,
			       COUNT(*) FILTER (WHERE error_class IS NOT NULL AND error_class != ''),
			       COUNT(DISTINCT user_id), COUNT(DISTINCT model)
			FROM gateway_usage_events
			WHERE `+filterWhere+`
		`, filterArgs...).Scan(
			&reqCount, &promptTok, &complTok, &cacheRead, &cacheWrite,
			&cost, &avgLat, &errCount, &distUsers, &distModels,
		)
		if err == nil {
			summary = map[string]any{
				"requests":           reqCount,
				"prompt_tokens":      promptTok,
				"completion_tokens":  complTok,
				"cache_read_tokens":  cacheRead,
				"cache_write_tokens": cacheWrite,
				"cost_usd":           round6(cost),
				"avg_latency_ms":     round2(avgLat),
				"errors":             errCount,
				"distinct_users":     distUsers,
				"distinct_models":    distModels,
			}
		}
	}

	args := append([]any{}, filterArgs...)
	where := filterWhere
	if cursor := strings.TrimSpace(q.Get("before")); cursor != "" {
		cAt, cID, ok := decodeUsageCursor(cursor)
		if !ok {
			writeJSON(w, http.StatusBadRequest, errPayload("bad_cursor", "invalid before cursor"))
			return
		}
		args = append(args, cAt, cID)
		where += fmt.Sprintf(" AND (created_at, id) < ($%d, $%d)", len(args)-1, len(args))
	}
	args = append(args, limit+1)
	limitArg := len(args)

	rows, err := h.DB.Query(r.Context(), `
		SELECT id, created_at, user_id, provider, model, agent_id, agent_role, app_id, external_sid,
		       prompt_tokens, completion_tokens, cache_read_tokens, cache_write_tokens,
		       COALESCE(latency_ms, 0), total_cost_usd, COALESCE(served_by, ''),
		       COALESCE(error_class, ''), kind, attempts,
		       COALESCE(error_code, ''), upstream_status, COALESCE(error_detail, ''),
		       trace_id, parent_span_id, usage_source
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

	type rawAdminEvent struct {
		id                                                       int64
		createdAt                                                time.Time
		userID, provider, model, kind, servedBy, errClass        string
		agentID, agentRole, appID, sessionID                     *string
		promptTok, complTok, cacheRead, cacheWrite, latency, att int64
		cost                                                     float64
		errCode, errDetail                                       string
		upstreamStatus                                           *int
		traceID, parentSpanID                                    *string
		usageSource                                              string
	}
	raw := make([]rawAdminEvent, 0, limit+1)
	for rows.Next() {
		var e rawAdminEvent
		if err := rows.Scan(
			&e.id, &e.createdAt, &e.userID, &e.provider, &e.model, &e.agentID, &e.agentRole, &e.appID, &e.sessionID,
			&e.promptTok, &e.complTok, &e.cacheRead, &e.cacheWrite,
			&e.latency, &e.cost, &e.servedBy, &e.errClass, &e.kind, &e.att,
			&e.errCode, &e.upstreamStatus, &e.errDetail,
			&e.traceID, &e.parentSpanID, &e.usageSource,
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
			"user_id":            e.userID,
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
			"trace_id":           e.traceID,
			"parent_span_id":     e.parentSpanID,
			"usage_source":       e.usageSource,
		})
	}

	resp := map[string]any{
		"days":     days,
		"summary":  summary,
		"items":    items,
		"has_more": hasMore,
	}
	if hasMore && len(raw) > 0 {
		last := raw[len(raw)-1]
		resp["next_cursor"] = encodeUsageCursor(last.createdAt, last.id)
	}
	writeJSON(w, http.StatusOK, resp)
}

func round2(v float64) float64 { return roundN(v, 2) }
func round4(v float64) float64 { return roundN(v, 4) }
func round6(v float64) float64 { return roundN(v, 6) }
func roundN(v float64, n int) float64 {
	mult := 1.0
	for i := 0; i < n; i++ {
		mult *= 10
	}
	return float64(int64(v*mult+0.5)) / mult
}

func subSessionPattern(sid string) string {
	r := strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)
	return r.Replace(sid) + "::%"
}

var sessionSortColumns = map[string]string{
	"last_seen": "MAX(created_at)",
	"cost":      "COALESCE(SUM(total_cost_usd), 0)",
	"tokens":    "COALESCE(SUM(prompt_tokens + completion_tokens), 0)",
	"events":    "COUNT(*)",
	"errors":    "COUNT(*) FILTER (WHERE error_class IS NOT NULL AND error_class <> '')",
	"agents":    "COUNT(DISTINCT external_sid)",
}

func sessionOrder(sort, order string, byUser bool) (string, bool) {
	if sort == "" {
		sort = "last_seen"
	}
	col, ok := sessionSortColumns[sort]
	if sort == "sessions" && byUser {
		col, ok = "COUNT(DISTINCT CASE WHEN position('::' IN external_sid) > 0 THEN substring(external_sid FROM 1 FOR position('::' IN external_sid) - 1) ELSE external_sid END)", true
	}
	if !ok {
		return "", false
	}
	switch order {
	case "", "desc":
		return col + " DESC, MAX(created_at) DESC", true
	case "asc":
		return col + " ASC, MAX(created_at) DESC", true
	}
	return "", false
}
