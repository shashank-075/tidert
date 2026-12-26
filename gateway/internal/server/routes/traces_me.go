package routes

import (
	"errors"
	"github.com/rs/zerolog/log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/traces"
)

var hiddenSpanAttributes = []string{
	"gateway.cost.upstream_usd",
	"gateway.cost.margin_usd",
	"gateway.served_by",
	"gateway.credential_id",
	"gateway.credential_label",
	"gateway.route_id",
	"gateway.failover_trail",
	"gateway.attempts",
	"gateway.error.upstream_status",
}

func scrubSpanForUser(sp traces.Span) traces.Span {
	if sp.Attributes != nil {
		cleaned := make(map[string]any, len(sp.Attributes))
		for k, v := range sp.Attributes {
			cleaned[k] = v
		}
		for _, k := range hiddenSpanAttributes {
			delete(cleaned, k)
		}
		sp.Attributes = cleaned
	}
	return sp
}

func (h *TracesHandler) ListMine(w http.ResponseWriter, r *http.Request) {
	owner := userIDFromCtx(r)
	if owner == "" {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "sign in to view traces"))
		return
	}
	q := r.URL.Query()
	limit, ok := mustLimit(w, r, 50, 200)
	if !ok {
		return
	}
	win, ok := h.traceWindow(w, r)
	if !ok {
		return
	}
	f := traces.Filter{
		OwnerID:    owner,
		AppID:      strings.TrimSpace(q.Get("app_id")),
		SessionID:  strings.TrimSpace(q.Get("session_id")),
		ErrorsOnly: q.Get("errors") == "true",
		Tool:       strings.TrimSpace(q.Get("tool")),
		ToolFailed: q.Get("tool_failed") == "true",
		Model:      strings.TrimSpace(q.Get("model")),
		ErrorText:  strings.TrimSpace(q.Get("error")),
		SinceNs:    win.From.UnixNano(),
		Limit:      limit,
	}
	if win.Custom {
		f.UntilNs = win.To.UnixNano()
	}
	if v := q.Get("min_cost"); v != "" {
		c, err := strconv.ParseFloat(v, 64)
		if err != nil || c < 0 {
			writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "min_cost must be a positive amount in US dollars"))
			return
		}
		f.MinCostUSD = c
	}
	if v := q.Get("min_duration_ms"); v != "" {
		d, err := strconv.ParseInt(v, 10, 64)
		if err != nil || d < 0 {
			writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "min_duration_ms must be a positive number of milliseconds"))
			return
		}
		f.MinDurNs = d * int64(time.Millisecond)
	}
	if c := q.Get("before"); c != "" {
		ns, id, ok := strings.Cut(c, ":")
		n, err := strconv.ParseInt(ns, 10, 64)
		if !ok || err != nil || id == "" {
			writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "before must be the next_cursor of the previous page"))
			return
		}
		f.BeforeNs, f.BeforeID = n, id
	}
	items, more, err := h.Store.List(r.Context(), f)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not load traces"))
		return
	}
	if items == nil {
		items = []traces.Summary{}
	}
	resp := map[string]any{"items": items, "has_more": more, "retention_days": h.RetentionDays}
	if more {
		last := items[len(items)-1]
		resp["next_cursor"] = strconv.FormatInt(last.StartNs, 10) + ":" + last.TraceID
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *TracesHandler) GetMine(w http.ResponseWriter, r *http.Request) {
	owner := userIDFromCtx(r)
	if owner == "" {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "sign in to view traces"))
		return
	}
	id := strings.ToLower(pathParam(r, "trace_id"))
	if len(id) != 32 || !lowerHex(id) {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "a trace id is 32 hexadecimal characters"))
		return
	}
	spans, truncated, err := h.Store.GetForOwner(r.Context(), id, owner)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not load the trace"))
		return
	}
	if len(spans) == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "no trace with this id"))
		return
	}
	for i := range spans {
		spans[i] = scrubSpanForUser(spans[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{"trace_id": id, "spans": spans, "truncated": truncated})
}

func (h *TracesHandler) ContentMine(w http.ResponseWriter, r *http.Request) {
	owner := userIDFromCtx(r)
	if owner == "" {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "sign in to view trace content"))
		return
	}
	span := strings.ToLower(pathParam(r, "span_id"))
	if len(span) != 16 || strings.Trim(span, "0123456789abcdef") != "" {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "span_id must be 16 hexadecimal characters"))
		return
	}
	if !h.Store.ContentEnabled() {
		writeJSON(w, http.StatusNotFound, errPayload("content_off", "content capture is disabled"))
		return
	}
	c, err := h.Store.CallContentForOwner(r.Context(), span, owner)
	if errors.Is(err, traces.ErrNoContent) {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "no content is stored for this call"))
		return
	}
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not load the call's content"))
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (h *TracesHandler) StatsMine(w http.ResponseWriter, r *http.Request) {
	owner := userIDFromCtx(r)
	if owner == "" {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "sign in to view trace stats"))
		return
	}
	limit, ok := mustLimit(w, r, 50000, 500000)
	if !ok {
		return
	}
	win, ok := h.traceWindow(w, r)
	if !ok {
		return
	}
	tools, models, sampled, err := h.Store.StatsFiltered(r.Context(), win.From.UnixNano(), win.To.UnixNano(), owner, limit)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not sum up the traces"))
		return
	}
	writeJSON(w, http.StatusOK, h.windowFields(win, map[string]any{"tools": tools, "models": models, "spans": sampled, "complete": sampled < limit}))
}

func (h *TracesHandler) ToolsMine(w http.ResponseWriter, r *http.Request) {
	owner := userIDFromCtx(r)
	if owner == "" {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "sign in to view tool insights"))
		return
	}
	limit, ok := mustLimit(w, r, 50000, 500000)
	if !ok {
		return
	}
	win, ok := h.traceWindow(w, r)
	if !ok {
		return
	}
	report, err := h.Store.ToolInsightsFiltered(r.Context(), win.From.UnixNano(), win.To.UnixNano(), strings.TrimSpace(r.URL.Query().Get("app_id")), owner, limit, traces.DefaultToolFindings())
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not sum up the tool calls"))
		return
	}
	report.Hours = win.Hours()
	report.FromNs, report.ToNs, report.KeptFromNs = win.From.UnixNano(), win.To.UnixNano(), h.keptFromNs()
	writeJSON(w, http.StatusOK, report)
}

func (h *TracesHandler) FailuresMine(w http.ResponseWriter, r *http.Request) {
	owner := userIDFromCtx(r)
	if owner == "" {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "sign in to view failures"))
		return
	}
	limit, ok := mustLimit(w, r, 50000, 500000)
	if !ok {
		return
	}
	win, ok := h.traceWindow(w, r)
	if !ok {
		return
	}
	causes, sampled, err := h.Store.FailuresFiltered(r.Context(), win.From.UnixNano(), win.To.UnixNano(), owner, limit)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not group the failures"))
		return
	}
	writeJSON(w, http.StatusOK, h.windowFields(win, map[string]any{"causes": causes, "summary": traces.SummarizeFailures(causes), "spans": sampled, "complete": sampled < limit}))
}

func (h *TracesHandler) FailureOccurrencesMine(w http.ResponseWriter, r *http.Request) {
	owner := userIDFromCtx(r)
	if owner == "" {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "sign in to view failure occurrences"))
		return
	}
	limit, ok := mustLimit(w, r, 50, 200)
	if !ok {
		return
	}
	q := r.URL.Query()
	win, ok := h.traceWindow(w, r)
	if !ok {
		return
	}
	before := win.To.UnixNano()
	if v := q.Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "before must be the next_before of a previous page"))
			return
		}
		before = n
	}
	if q.Get("kind") == "" || q.Get("step") == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "kind and step name the cause"))
		return
	}
	items, next, err := h.Store.Occurrences(r.Context(), traces.OccurrenceQuery{
		OwnerID:  owner,
		SinceNs:  win.From.UnixNano(),
		BeforeNs: before,
		Kind:     q.Get("kind"),
		Step:     q.Get("step"),
		Code:     q.Get("code"),
		Message:  q.Get("message"),
		Session:  q.Get("session"),
		Limit:    limit,
	})
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not list the failures of this cause"))
		return
	}
	if items == nil {
		items = []traces.Occurrence{}
	}
	page := map[string]any{"items": items, "content_kept": h.Store.ContentEnabled()}
	if next > 0 {
		page["next_before"] = strconv.FormatInt(next, 10)
	}
	writeJSON(w, http.StatusOK, page)
}

func (h *TracesHandler) ListFeedbackMine(w http.ResponseWriter, r *http.Request) {
	owner := userIDFromCtx(r)
	if owner == "" {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "sign in to view feedback"))
		return
	}
	limit, ok := mustLimit(w, r, 50, 200)
	if !ok {
		return
	}
	q := r.URL.Query()
	win, ok := h.traceWindow(w, r)
	if !ok {
		return
	}
	fq := traces.FeedbackQuery{
		OwnerID: owner,
		SinceNs: win.From.UnixNano(),
		UntilNs: win.To.UnixNano(),
		TraceID: strings.ToLower(pathParam(r, "trace_id")),
		Kind:    q.Get("kind"),
		Rating:  q.Get("rating"),
		Status:  q.Get("status"),
		Label:   q.Get("label"),
		AppID:   q.Get("app_id"),
		Limit:   limit,
	}
	if fq.TraceID != "" {
		fq.SinceNs, fq.UntilNs = 0, 0
	}
	if v := q.Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "before is the next_before of a previous page"))
			return
		}
		fq.BeforeID = n
	}
	items, next, err := h.Store.ListFeedback(r.Context(), fq)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not list feedback"))
		return
	}
	page := map[string]any{"items": items}
	if next > 0 {
		page["next_before"] = strconv.FormatInt(next, 10)
	}
	writeJSON(w, http.StatusOK, page)
}

func (h *TracesHandler) FeedbackSummaryMine(w http.ResponseWriter, r *http.Request) {
	owner := userIDFromCtx(r)
	if owner == "" {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "sign in to view feedback summary"))
		return
	}
	win, ok := h.traceWindow(w, r)
	if !ok {
		return
	}
	sum, err := h.Store.SummarizeFeedbackFiltered(r.Context(), win.From.UnixNano(), win.To.UnixNano(), owner)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not count feedback"))
		return
	}
	writeJSON(w, http.StatusOK, h.windowFields(win, map[string]any{"summary": sum}))
}
