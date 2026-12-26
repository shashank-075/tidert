package routes

import (
	"encoding/json"
	"errors"
	"github.com/rs/zerolog/log"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tidert/tidert/gateway/internal/traces"
)

const (
	maxFeedbackComment = 4000
	maxFeedbackLabel   = 64
)

type feedbackBody struct {
	TraceID   string  `json:"trace_id"`
	SessionID string  `json:"session_id"`
	SpanID    string  `json:"span_id"`
	Score     *int    `json:"score"`
	Label     *string `json:"label"`
	Comment   string  `json:"comment"`
	Reviewed  *bool   `json:"reviewed"`
}

func readFeedback(w http.ResponseWriter, r *http.Request) (feedbackBody, bool) {
	var b feedbackBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "the body is not a feedback object: "+err.Error()))
		return b, false
	}
	b.TraceID, b.SpanID = strings.ToLower(strings.TrimSpace(b.TraceID)), strings.ToLower(strings.TrimSpace(b.SpanID))
	b.Comment = strings.TrimSpace(b.Comment)
	if b.Label != nil {
		l := strings.TrimSpace(*b.Label)
		b.Label = &l
	}
	switch {
	case b.TraceID != "" && (len(b.TraceID) != 32 || !lowerHex(b.TraceID)):
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "trace_id is 32 hexadecimal characters"))
	case b.SpanID != "" && (len(b.SpanID) != 16 || !lowerHex(b.SpanID)):
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "span_id is 16 hexadecimal characters"))
	case b.Score != nil && (*b.Score < -1 || *b.Score > 1):
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "score is -1 (bad), 0 (neutral) or 1 (good)"))
	case utf8.RuneCountInString(b.Comment) > maxFeedbackComment:
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "comment is at most 4000 characters"))
	case b.Label != nil && utf8.RuneCountInString(*b.Label) > maxFeedbackLabel:
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "label is at most 64 characters"))
	default:
		return b, true
	}
	return b, false
}

func labelOf(b feedbackBody) string {
	if b.Label == nil {
		return ""
	}
	return *b.Label
}

// SendFeedback lets an application record its user's rating of a trace: the
// trace by id, or the latest trace of a conversation. A caller rates only the
// traces it exported.
func (h *TracesHandler) SendFeedback(w http.ResponseWriter, r *http.Request) {
	caller := userIDFromCtx(r)
	if caller == "" {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "sign in or send an API key to send feedback"))
		return
	}
	b, ok := readFeedback(w, r)
	if !ok {
		return
	}
	if b.Score == nil && b.Comment == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "send a score, a comment, or both"))
		return
	}
	notFound := errPayload("not_found", "no stored trace of yours matches; traces are stored a few seconds after a turn ends")
	if b.TraceID == "" {
		if strings.TrimSpace(b.SessionID) == "" {
			writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "name the trace (trace_id) or the conversation (session_id)"))
			return
		}
		id, err := h.Store.LatestTrace(r.Context(), caller, strings.TrimSpace(b.SessionID))
		if errors.Is(err, traces.ErrNoTrace) {
			writeJSON(w, http.StatusNotFound, notFound)
			return
		}
		if err != nil {
			log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
			writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not find the conversation's trace"))
			return
		}
		b.TraceID = id
	}
	owner, _, _, _, err := h.Store.TraceOwner(r.Context(), b.TraceID)
	if errors.Is(err, traces.ErrNoTrace) || (err == nil && owner != caller) {
		writeJSON(w, http.StatusNotFound, notFound)
		return
	}
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not read the trace"))
		return
	}
	f, err := h.Store.AddFeedback(r.Context(), traces.Feedback{TraceID: b.TraceID, SpanID: b.SpanID, Kind: traces.FeedbackFromUser, Score: b.Score, Label: labelOf(b), Comment: b.Comment, Author: caller})
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not store the feedback"))
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": f.ID, "trace_id": f.TraceID})
}

// AddNote stores a reviewer's note on a trace or one of its steps.
func (h *TracesHandler) AddNote(w http.ResponseWriter, r *http.Request) {
	if !h.RequireAdmin(w, r) {
		return
	}
	id := strings.ToLower(pathParam(r, "trace_id"))
	if len(id) != 32 || !lowerHex(id) {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "a trace id is 32 hexadecimal characters"))
		return
	}
	b, ok := readFeedback(w, r)
	if !ok {
		return
	}
	if b.Score == nil && b.Comment == "" && labelOf(b) == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "a note has a score, a label or a comment"))
		return
	}
	author := userIDFromCtx(r)
	if author == "" {
		author = "admin"
	}
	f, err := h.Store.AddFeedback(r.Context(), traces.Feedback{TraceID: id, SpanID: b.SpanID, Kind: traces.FeedbackFromReview, Score: b.Score, Label: labelOf(b), Comment: b.Comment, Author: author})
	if errors.Is(err, traces.ErrNoTrace) {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "no stored trace with this id"))
		return
	}
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not store the note"))
		return
	}
	writeJSON(w, http.StatusCreated, f)
}

// ListFeedback lists ratings and notes, newest first, for the review queue.
func (h *TracesHandler) ListFeedback(w http.ResponseWriter, r *http.Request) {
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
	fq := traces.FeedbackQuery{
		SinceNs: win.From.UnixNano(), UntilNs: win.To.UnixNano(),
		TraceID: strings.ToLower(pathParam(r, "trace_id")), Kind: q.Get("kind"), Rating: q.Get("rating"), Status: q.Get("status"),
		Label: q.Get("label"), AppID: q.Get("app_id"), UserID: q.Get("user_id"), Limit: limit,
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
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not list the feedback"))
		return
	}
	page := map[string]any{"items": items}
	if next > 0 {
		page["next_before"] = strconv.FormatInt(next, 10)
	}
	writeJSON(w, http.StatusOK, page)
}

// FeedbackSummary counts ratings, notes and what is left to review.
func (h *TracesHandler) FeedbackSummary(w http.ResponseWriter, r *http.Request) {
	if !h.RequireAdmin(w, r) {
		return
	}
	win, ok := h.traceWindow(w, r)
	if !ok {
		return
	}
	sum, err := h.Store.SummarizeFeedback(r.Context(), win.From.UnixNano(), win.To.UnixNano())
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not count the feedback"))
		return
	}
	writeJSON(w, http.StatusOK, h.windowFields(win, map[string]any{"summary": sum}))
}

// ReviewFeedback marks a feedback reviewed (or not) and may change its label.
func (h *TracesHandler) ReviewFeedback(w http.ResponseWriter, r *http.Request) {
	if !h.RequireAdmin(w, r) {
		return
	}
	id, err := strconv.ParseInt(pathParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "a feedback id is a positive number"))
		return
	}
	b, ok := readFeedback(w, r)
	if !ok {
		return
	}
	if b.Reviewed == nil && b.Label == nil {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "send reviewed, label, or both"))
		return
	}
	by := userIDFromCtx(r)
	if by == "" {
		by = "admin"
	}
	f, err := h.Store.ReviewFeedback(r.Context(), id, b.Reviewed, b.Label, by)
	if errors.Is(err, traces.ErrNoFeedback) {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "no feedback with this id"))
		return
	}
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not update the feedback"))
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (h *TracesHandler) DeleteFeedback(w http.ResponseWriter, r *http.Request) {
	if !h.RequireAdmin(w, r) {
		return
	}
	id, err := strconv.ParseInt(pathParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "a feedback id is a positive number"))
		return
	}
	err = h.Store.DeleteFeedback(r.Context(), id)
	if errors.Is(err, traces.ErrNoFeedback) {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "no feedback with this id"))
		return
	}
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("query_failed")
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not delete the feedback"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
