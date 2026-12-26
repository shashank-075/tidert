package routes

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"github.com/rs/zerolog/log"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/tidert/tidert/gateway/internal/traces"
)

// TracesHandler receives OTLP trace exports and serves the stored traces
// to the dashboard. Ingest decodes in the sender's request and hands the
// spans to the store's queue; nothing on a model call's path waits.
type TracesHandler struct {
	Store         *traces.Store
	Limits        traces.Limits
	MaxBodyBytes  int64
	RetentionDays int
	RequireAdmin  func(w http.ResponseWriter, r *http.Request) bool
}

func (h *TracesHandler) Ingest(w http.ResponseWriter, r *http.Request) {
	owner := userIDFromCtx(r)
	if owner == "" {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "sign in or send an API key to export traces"))
		return
	}
	body := io.Reader(http.MaxBytesReader(w, r.Body, h.MaxBodyBytes))
	if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(body)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "the body is not gzip"))
			return
		}
		defer gz.Close()
		body = io.LimitReader(gz, h.MaxBodyBytes+1)
	}
	raw, err := io.ReadAll(body)
	if err != nil || int64(len(raw)) > h.MaxBodyBytes {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) || int64(len(raw)) > h.MaxBodyBytes {
			writeJSON(w, http.StatusRequestEntityTooLarge, errPayload("too_large", "the export is larger than the gateway accepts; send smaller batches"))
			return
		}
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "the body could not be read"))
		return
	}
	ct := r.Header.Get("Content-Type")
	spans, rejected, err := traces.Decode(raw, ct, h.Limits)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "the body is not an OTLP trace export (protobuf or JSON)"))
		return
	}
	for i := range spans {
		spans[i].OwnerID = owner
	}
	rejected += h.Store.Record(spans)
	resp := &coltrace.ExportTraceServiceResponse{}
	if rejected > 0 {
		resp.PartialSuccess = &coltrace.ExportTracePartialSuccess{
			RejectedSpans: int64(rejected),
			ErrorMessage:  "some spans were not stored: a trace or span id is missing or invalid, the start is outside the retention window, or the store is full",
		}
	}
	if strings.Contains(ct, "json") {
		out, _ := protojson.Marshal(resp)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
		return
	}
	out, _ := proto.Marshal(resp)
	w.Header().Set("Content-Type", "application/x-protobuf")
	_, _ = w.Write(out)
}

func (h *TracesHandler) List(w http.ResponseWriter, r *http.Request) {
	if !h.RequireAdmin(w, r) {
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
		AppID:      strings.TrimSpace(q.Get("app_id")),
		UserID:     strings.TrimSpace(q.Get("user_id")),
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

func (h *TracesHandler) Get(w http.ResponseWriter, r *http.Request) {
	if !h.RequireAdmin(w, r) {
		return
	}
	id := strings.ToLower(pathParam(r, "trace_id"))
	if len(id) != 32 || !lowerHex(id) {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "a trace id is 32 hexadecimal characters"))
		return
	}
	spans, truncated, err := h.Store.Get(r.Context(), id)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not load the trace"))
		return
	}
	if len(spans) == 0 {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "no trace with this id, or it is past the retention"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"trace_id": id, "spans": spans, "truncated": truncated})
}

func (h *TracesHandler) Content(w http.ResponseWriter, r *http.Request) {
	if !h.RequireAdmin(w, r) {
		return
	}
	span := strings.ToLower(pathParam(r, "span_id"))
	if len(span) != 16 || strings.Trim(span, "0123456789abcdef") != "" {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "span_id must be 16 hexadecimal characters"))
		return
	}
	if !h.Store.ContentEnabled() {
		writeJSON(w, http.StatusNotFound, errPayload("content_off", "this gateway does not keep what model calls receive and answer; set TIDE_GATEWAY_TRACES_CONTENT=true to keep it"))
		return
	}
	c, err := h.Store.CallContent(r.Context(), span)
	if errors.Is(err, traces.ErrNoContent) {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "no content is kept for this call: it may be past the retention, or it was not a model call made through this gateway"))
		return
	}
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not load the call's content"))
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (h *TracesHandler) Stats(w http.ResponseWriter, r *http.Request) {
	if !h.RequireAdmin(w, r) {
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
	tools, models, sampled, err := h.Store.Stats(r.Context(), win.From.UnixNano(), win.To.UnixNano(), limit)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not sum up the traces"))
		return
	}
	writeJSON(w, http.StatusOK, h.windowFields(win, map[string]any{"tools": tools, "models": models, "spans": sampled, "complete": sampled < limit}))
}

// Tools sums up how agents use their tools in the window, for one app (app_id) or all of them: usage, failures,
// retries and loops, result sizes, latency, neighbours, tool discovery, and findings.
func (h *TracesHandler) Tools(w http.ResponseWriter, r *http.Request) {
	if !h.RequireAdmin(w, r) {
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
	report, err := h.Store.ToolInsights(r.Context(), win.From.UnixNano(), win.To.UnixNano(), strings.TrimSpace(r.URL.Query().Get("app_id")), limit, traces.DefaultToolFindings())
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not sum up the tool calls"))
		return
	}
	report.Hours = win.Hours()
	report.FromNs, report.ToNs, report.KeptFromNs = win.From.UnixNano(), win.To.UnixNano(), h.keptFromNs()
	writeJSON(w, http.StatusOK, report)
}

func (h *TracesHandler) Failures(w http.ResponseWriter, r *http.Request) {
	if !h.RequireAdmin(w, r) {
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
	causes, sampled, err := h.Store.Failures(r.Context(), win.From.UnixNano(), win.To.UnixNano(), limit)
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not group the failures"))
		return
	}
	writeJSON(w, http.StatusOK, h.windowFields(win, map[string]any{"causes": causes, "summary": traces.SummarizeFailures(causes), "spans": sampled, "complete": sampled < limit}))
}

// traceWindow reads the period of a traces request: from and to, or hours back from now. Without them, and at most
// when counted back from now, it covers what the gateway keeps.
func (h *TracesHandler) traceWindow(w http.ResponseWriter, r *http.Request) (window, bool) {
	keep := h.windowHours()
	win, err := parseWindow(r, max(1, keep/24), 0, time.Now())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", err.Error()))
		return window{}, false
	}
	if !win.Custom && win.To.Sub(win.From) > time.Duration(keep)*time.Hour {
		win.From = win.To.Add(-time.Duration(keep) * time.Hour)
	}
	return win, true
}

// keptFromNs is the oldest moment the gateway still keeps traces for, 0 when it keeps them forever.
func (h *TracesHandler) keptFromNs() int64 {
	if h.RetentionDays <= 0 {
		return 0
	}
	return time.Now().AddDate(0, 0, -h.RetentionDays).UnixNano()
}

// windowFields adds the period a statistics answer covers: hours, from_ns, to_ns, and kept_from_ns, so a client
// knows when a comparison reaches before the history the gateway keeps.
func (h *TracesHandler) windowFields(win window, out map[string]any) map[string]any {
	out["hours"], out["from_ns"], out["to_ns"], out["kept_from_ns"] = win.Hours(), win.From.UnixNano(), win.To.UnixNano(), h.keptFromNs()
	return out
}

func (h *TracesHandler) windowHours() int {
	if h.RetentionDays > 0 {
		return h.RetentionDays * 24
	}
	return 100 * 365 * 24
}

// SetFailureState records what the team decided about one cause of Failures:
// resolved (with a note, such as the fix), archived, or open again. A resolved
// cause that fails again reads as regressed in Failures.
func (h *TracesHandler) SetFailureState(w http.ResponseWriter, r *http.Request) {
	if !h.RequireAdmin(w, r) {
		return
	}
	var b struct {
		Kind    string `json:"kind"`
		Step    string `json:"step"`
		Code    string `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
		Note    string `json:"note"`
		Fix     string `json:"fix"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&b); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "send kind, step, code, message as /admin/traces/failures returns them, and status"))
		return
	}
	if len([]rune(b.Note)) > 500 {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "note: 500 characters at most"))
		return
	}
	if len([]rune(b.Fix)) > 300 {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "fix: 300 characters at most (a link to the pull request or commit)"))
		return
	}
	by := userIDFromCtx(r)
	if by == "" {
		by = "admin"
	}
	st, err := h.Store.SetFailureState(r.Context(), b.Kind, b.Step, b.Code, b.Message, b.Status, b.Note, b.Fix, by)
	if errors.Is(err, traces.ErrBadFailureState) {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "status: open, resolved or archived; kind and step name the cause"))
		return
	}
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not record the status"))
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// FailureOccurrences lists the failed steps of one cause of Failures, newest
// first, with who, which conversation, which agent and model, and the model
// calls that hold the step's arguments and result.
func (h *TracesHandler) FailureOccurrences(w http.ResponseWriter, r *http.Request) {
	if !h.RequireAdmin(w, r) {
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
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "kind and step name the cause, as /admin/traces/failures returns them"))
		return
	}
	items, next, err := h.Store.Occurrences(r.Context(), traces.OccurrenceQuery{
		SinceNs: win.From.UnixNano(), BeforeNs: before,
		Kind: q.Get("kind"), Step: q.Get("step"), Code: q.Get("code"), Message: q.Get("message"),
		UserID: q.Get("user_id"), Session: q.Get("session"), Limit: limit,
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
