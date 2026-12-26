package routes

import (
	"errors"
	"github.com/rs/zerolog/log"
	"io"
	"net/http"
	"strconv"

	"github.com/tidert/tidert/gateway/internal/datasets"
)

// DatasetsHandler serves the datasets of frozen conversations, under
// /admin/datasets.
type DatasetsHandler struct {
	Store        *datasets.Store
	RequireAdmin func(w http.ResponseWriter, r *http.Request) bool
}

// OnlyAdmins lets administrators through.
func (h *DatasetsHandler) OnlyAdmins(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.RequireAdmin == nil || h.RequireAdmin(w, r) {
			next.ServeHTTP(w, r)
		}
	})
}

func datasetError(w http.ResponseWriter, err error, what string) {
	switch {
	case errors.Is(err, datasets.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "no such "+what))
	case errors.Is(err, datasets.ErrNameTaken):
		writeJSON(w, http.StatusConflict, errPayload("name_taken", "a dataset already has this name"))
	case errors.Is(err, datasets.ErrDuplicate):
		writeJSON(w, http.StatusConflict, errPayload("duplicate", "this conversation is already in the dataset"))
	case errors.Is(err, datasets.ErrNoSession):
		writeJSON(w, http.StatusNotFound, errPayload("no_conversation", "the gateway has no trace of this conversation"))
	case errors.Is(err, datasets.ErrTooLarge):
		writeJSON(w, http.StatusRequestEntityTooLarge, errPayload("too_large", "the recording is larger than TIDE_GATEWAY_DATASETS_MAX_EVENTS_BYTES"))
	case errors.Is(err, datasets.ErrBadInput):
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "give a name (120 characters at most), and for a case a session_id or trace_id and a reason among manual, failure, report, bad_feedback, sample"))
	default:
		log.Error().Err(err).Msg("could not " + what)
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not "+what))
	}
}

func caseIDs(w http.ResponseWriter, r *http.Request) (int64, int64, bool) {
	dataset, ok := idParam(w, r)
	if !ok {
		return 0, 0, false
	}
	id, err := strconv.ParseInt(pathParam(r, "case_id"), 10, 64)
	if err != nil || id < 1 {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "the case id is a positive number"))
		return 0, 0, false
	}
	return dataset, id, true
}

func (h *DatasetsHandler) List(w http.ResponseWriter, r *http.Request) {
	all, err := h.Store.Datasets(r.Context())
	if err != nil {
		datasetError(w, err, "read the datasets")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"datasets": all})
}

func (h *DatasetsHandler) Create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if !decodeStrict(w, r, &in) {
		return
	}
	d, err := h.Store.CreateDataset(r.Context(), in.Name, in.Description)
	if err != nil {
		datasetError(w, err, "create the dataset")
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

func (h *DatasetsHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	d, err := h.Store.Dataset(r.Context(), id)
	if err != nil {
		datasetError(w, err, "dataset")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (h *DatasetsHandler) Update(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var in struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
	}
	if !decodeStrict(w, r, &in) {
		return
	}
	d, err := h.Store.UpdateDataset(r.Context(), id, in.Name, in.Description)
	if err != nil {
		datasetError(w, err, "dataset")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (h *DatasetsHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	if err := h.Store.DeleteDataset(r.Context(), id); err != nil {
		datasetError(w, err, "dataset")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *DatasetsHandler) Cases(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	items, err := h.Store.Cases(r.Context(), id, before, limit+1)
	if err != nil {
		datasetError(w, err, "read the cases")
		return
	}
	out := map[string]any{"items": items}
	if len(items) > limit {
		out["items"] = items[:limit]
		out["next_before"] = items[limit-1].ID
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *DatasetsHandler) AddCase(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var in datasets.NewCase
	if !decodeStrict(w, r, &in) {
		return
	}
	c, err := h.Store.AddCase(r.Context(), id, in)
	if err != nil {
		datasetError(w, err, "add the conversation")
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (h *DatasetsHandler) Case(w http.ResponseWriter, r *http.Request) {
	dataset, id, ok := caseIDs(w, r)
	if !ok {
		return
	}
	c, view, err := h.Store.Case(r.Context(), dataset, id)
	if err != nil {
		datasetError(w, err, "case")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"case": c, "view": view})
}

func (h *DatasetsHandler) DeleteCase(w http.ResponseWriter, r *http.Request) {
	dataset, id, ok := caseIDs(w, r)
	if !ok {
		return
	}
	if err := h.Store.DeleteCase(r.Context(), dataset, id); err != nil {
		datasetError(w, err, "case")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// PutEvents stores the runtime's recording of a case: its session events,
// one JSON object per line.
func (h *DatasetsHandler) PutEvents(w http.ResponseWriter, r *http.Request) {
	dataset, id, ok := caseIDs(w, r)
	if !ok {
		return
	}
	body := r.Body
	if h.Store.MaxEventsBytes > 0 {
		body = http.MaxBytesReader(w, r.Body, int64(h.Store.MaxEventsBytes)+1)
	}
	events, err := io.ReadAll(body)
	if err != nil {
		datasetError(w, datasets.ErrTooLarge, "case")
		return
	}
	c, err := h.Store.SetEvents(r.Context(), dataset, id, events)
	if err != nil {
		datasetError(w, err, "case")
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (h *DatasetsHandler) Events(w http.ResponseWriter, r *http.Request) {
	dataset, id, ok := caseIDs(w, r)
	if !ok {
		return
	}
	events, err := h.Store.Events(r.Context(), dataset, id)
	if err != nil {
		datasetError(w, err, "case")
		return
	}
	if events == nil {
		writeJSON(w, http.StatusNotFound, errPayload("no_events", "no runtime recording was uploaded for this case"))
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	_, _ = w.Write(events)
}
