package routes

import (
	"encoding/json"
	"github.com/rs/zerolog/log"
	"net/http"
	"sort"
	"strings"
	"time"
)

const rootSessionSQL = `CASE WHEN position('::' IN external_sid) > 0 THEN substring(external_sid FROM 1 FOR position('::' IN external_sid) - 1) ELSE external_sid END`

type variantStats struct {
	Variant         string   `json:"variant"`
	Versions        []string `json:"versions"`
	Calls           int64    `json:"calls"`
	Messages        int64    `json:"messages"`
	Sessions        int64    `json:"sessions"`
	CostUSD         float64  `json:"cost_usd"`
	CostPerMessage  float64  `json:"cost_per_message_usd"`
	PromptTokens    int64    `json:"prompt_tokens"`
	CompletionTok   int64    `json:"completion_tokens"`
	CacheRead       int64    `json:"cache_read_tokens"`
	CacheWrite      int64    `json:"cache_write_tokens"`
	CacheReadShare  float64  `json:"cache_read_share"`
	Errors          int64    `json:"errors"`
	PeakPromptToken int64    `json:"peak_prompt_tokens"`
	LatencyP50MS    int64    `json:"latency_p50_ms"`
	LatencyP95MS    int64    `json:"latency_p95_ms"`
	latencies       []int64
	messages        map[string]bool
	sessions        map[string]bool
	versions        map[string]bool
}

type sessionVariant struct {
	Session  string  `json:"session_id"`
	Source   string  `json:"source_session_id,omitempty"`
	Variant  string  `json:"variant"`
	Calls    int64   `json:"calls"`
	Messages int64   `json:"messages"`
	CostUSD  float64 `json:"cost_usd"`
	Peak     int64   `json:"peak_prompt_tokens"`
	Errors   int64   `json:"errors"`
	messages map[string]bool
}

func (h *AdminHandler) ListExperiments(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 90, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	rows, err := h.DB.Query(r.Context(), `
		SELECT experiment, COUNT(DISTINCT variant), COUNT(*), COUNT(DISTINCT session),
		       COALESCE(SUM(cost), 0)::float8, MIN(created_at), MAX(created_at)
		FROM (
			SELECT experiment, COALESCE(variant, '') AS variant, `+rootSessionSQL+` AS session, total_cost_usd AS cost, created_at
			FROM gateway_usage_events
			WHERE experiment IS NOT NULL AND created_at >= $1 AND created_at < $2
			UNION ALL
			SELECT m.experiment, m.variant, m.session_id, u.total_cost_usd, u.created_at
			FROM gateway_experiment_sessions m
			JOIN gateway_usage_events u ON u.external_sid = m.session_id
			  OR (u.external_sid >= m.session_id || '::' AND u.external_sid < m.session_id || ':;')
			WHERE u.created_at >= $1 AND u.created_at < $2 AND (u.experiment IS NULL OR u.experiment <> m.experiment)
		) x
		GROUP BY experiment
		ORDER BY MAX(created_at) DESC
	`, win.From, win.Until())
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not read the experiments"))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var name string
		var variants, calls, sessions int64
		var cost float64
		var first, last time.Time
		if rows.Scan(&name, &variants, &calls, &sessions, &cost, &first, &last) != nil {
			continue
		}
		out = append(out, map[string]any{"experiment": name, "variants": variants, "calls": calls, "sessions": sessions, "cost_usd": round6(cost), "first_at": first, "last_at": last})
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "experiments": out})
}

func (h *AdminHandler) GetExperiment(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	name := pathParam(r, "experiment")
	if strings.TrimSpace(name) == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "name the experiment"))
		return
	}
	rows, err := h.DB.Query(r.Context(), `
		SELECT COALESCE(variant, ''), COALESCE(client_version, ''), `+rootSessionSQL+`, '', COALESCE(trace_id, ''),
		       prompt_tokens, completion_tokens, cache_read_tokens, cache_write_tokens,
		       total_cost_usd, latency_ms, (error_class IS NOT NULL AND error_class <> '')
		FROM gateway_usage_events
		WHERE experiment = $1
		UNION ALL
		SELECT m.variant, COALESCE(u.client_version, ''), m.session_id, COALESCE(m.source_session_id, ''), COALESCE(u.trace_id, ''),
		       u.prompt_tokens, u.completion_tokens, u.cache_read_tokens, u.cache_write_tokens,
		       u.total_cost_usd, u.latency_ms, (u.error_class IS NOT NULL AND u.error_class <> '')
		FROM gateway_experiment_sessions m
		JOIN gateway_usage_events u ON u.external_sid = m.session_id
		  OR (u.external_sid >= m.session_id || '::' AND u.external_sid < m.session_id || ':;')
		WHERE m.experiment = $1 AND (u.experiment IS NULL OR u.experiment <> $1)
	`, name)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not read the experiments"))
		return
	}
	defer rows.Close()
	byVariant := map[string]*variantStats{}
	bySession := map[[2]string]*sessionVariant{}
	for rows.Next() {
		var variant, version, session, source, trace string
		var in, out, cr, cw, latency int64
		var cost float64
		var failed bool
		if rows.Scan(&variant, &version, &session, &source, &trace, &in, &out, &cr, &cw, &cost, &latency, &failed) != nil {
			continue
		}
		v := byVariant[variant]
		if v == nil {
			v = &variantStats{Variant: variant, messages: map[string]bool{}, sessions: map[string]bool{}, versions: map[string]bool{}}
			byVariant[variant] = v
		}
		v.Calls++
		v.CostUSD += cost
		v.PromptTokens += in
		v.CompletionTok += out
		v.CacheRead += cr
		v.CacheWrite += cw
		v.latencies = append(v.latencies, latency)
		if failed {
			v.Errors++
		}
		if in > v.PeakPromptToken {
			v.PeakPromptToken = in
		}
		if trace != "" {
			v.messages[trace] = true
		}
		v.sessions[session] = true
		if version != "" {
			v.versions[version] = true
		}
		k := [2]string{session, variant}
		sv := bySession[k]
		if sv == nil {
			sv = &sessionVariant{Session: session, Source: source, Variant: variant, messages: map[string]bool{}}
			bySession[k] = sv
		}
		sv.Calls++
		sv.CostUSD += cost
		if failed {
			sv.Errors++
		}
		if in > sv.Peak {
			sv.Peak = in
		}
		if trace != "" {
			sv.messages[trace] = true
		}
	}
	if len(byVariant) == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "no model call carries this experiment"))
		return
	}
	variants := make([]*variantStats, 0, len(byVariant))
	for _, v := range byVariant {
		v.Messages, v.Sessions = int64(len(v.messages)), int64(len(v.sessions))
		if v.Messages > 0 {
			v.CostPerMessage = round6(v.CostUSD / float64(v.Messages))
		}
		v.CostUSD = round6(v.CostUSD)
		if v.PromptTokens > 0 {
			v.CacheReadShare = float64(v.CacheRead) / float64(v.PromptTokens)
		}
		sort.Slice(v.latencies, func(i, j int) bool { return v.latencies[i] < v.latencies[j] })
		v.LatencyP50MS = v.latencies[len(v.latencies)/2]
		v.LatencyP95MS = v.latencies[(len(v.latencies)*95)/100]
		for ver := range v.versions {
			v.Versions = append(v.Versions, ver)
		}
		sort.Strings(v.Versions)
		variants = append(variants, v)
	}
	sort.Slice(variants, func(i, j int) bool { return variants[i].Variant < variants[j].Variant })
	sessions := make([]*sessionVariant, 0, len(bySession))
	for _, sv := range bySession {
		sv.Messages = int64(len(sv.messages))
		sv.CostUSD = round6(sv.CostUSD)
		sessions = append(sessions, sv)
	}
	sort.Slice(sessions, func(i, j int) bool {
		if sessions[i].Session != sessions[j].Session {
			return sessions[i].Session < sessions[j].Session
		}
		return sessions[i].Variant < sessions[j].Variant
	})
	writeJSON(w, http.StatusOK, map[string]any{"experiment": name, "variants": variants, "sessions": sessions})
}

func (h *AdminHandler) UsageByVersion(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	win, ok := mustWindow(w, r, 30, h.MaxDays)
	if !ok {
		return
	}
	days := win.Days()
	rows, err := h.DB.Query(r.Context(), `
		SELECT COALESCE(client_version, ''), date_trunc('day', created_at) AS day,
		       COUNT(*), COUNT(DISTINCT trace_id), COALESCE(SUM(total_cost_usd), 0)::float8,
		       COALESCE(SUM(prompt_tokens), 0)::bigint, COALESCE(SUM(cache_read_tokens), 0)::bigint,
		       COUNT(*) FILTER (WHERE error_class IS NOT NULL AND error_class <> ''),
		       COALESCE(AVG(COALESCE(CAST(latency_ns AS DOUBLE PRECISION) / 1000000, latency_ms)), 0)::float8
		FROM gateway_usage_events
		WHERE created_at >= $1 AND created_at < $2
		GROUP BY COALESCE(client_version, ''), date_trunc('day', created_at)
		ORDER BY day ASC
	`, win.From, win.Until())
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not read the experiments"))
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var version string
		var day time.Time
		var calls, messages, prompt, cacheRead, errs int64
		var cost, latency float64
		if rows.Scan(&version, &day, &calls, &messages, &cost, &prompt, &cacheRead, &errs, &latency) != nil {
			continue
		}
		perMessage := 0.0
		if messages > 0 {
			perMessage = cost / float64(messages)
		}
		share := 0.0
		if prompt > 0 {
			share = float64(cacheRead) / float64(prompt)
		}
		out = append(out, map[string]any{"version": version, "day": day.Format("2006-01-02"), "calls": calls, "messages": messages, "cost_usd": round6(cost), "cost_per_message_usd": round6(perMessage), "cache_read_share": share, "errors": errs, "latency_avg_ms": int64(latency)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "points": out})
}

type experimentSessionReq struct {
	SessionID       string `json:"session_id"`
	Variant         string `json:"variant"`
	SourceSessionID string `json:"source_session_id"`
}

func (h *AdminHandler) AddExperimentSession(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	name := strings.TrimSpace(pathParam(r, "experiment"))
	var req experimentSessionReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "send session_id, variant and, for a replay, source_session_id"))
		return
	}
	req.SessionID, req.Variant, req.SourceSessionID = strings.TrimSpace(req.SessionID), strings.TrimSpace(req.Variant), strings.TrimSpace(req.SourceSessionID)
	switch {
	case name == "" || len(name) > 120:
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "name the experiment in the path, at most 120 characters"))
		return
	case req.SessionID == "" || len(req.SessionID) > 300 || strings.Contains(req.SessionID, "::"):
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "session_id is the conversation's id, without a sub-agent suffix"))
		return
	case req.Variant == "" || len(req.Variant) > 120:
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "variant names the version being compared, such as baseline or tree-on"))
		return
	}
	var source any
	if req.SourceSessionID != "" {
		source = req.SourceSessionID
	}
	if _, err := h.DB.Exec(r.Context(), `
		INSERT INTO gateway_experiment_sessions (experiment, session_id, variant, source_session_id)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (experiment, session_id) DO UPDATE SET variant = excluded.variant, source_session_id = excluded.source_session_id
	`, name, req.SessionID, req.Variant, source); err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not add the conversation to the experiment"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"experiment": name, "session_id": req.SessionID, "variant": req.Variant, "source_session_id": req.SourceSessionID})
}

func (h *AdminHandler) RemoveExperimentSession(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	tag, err := h.DB.Exec(r.Context(), `DELETE FROM gateway_experiment_sessions WHERE experiment = $1 AND session_id = $2`, pathParam(r, "experiment"), pathParam(r, "session"))
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not remove the conversation from the experiment"))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "this conversation is not in the experiment"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
