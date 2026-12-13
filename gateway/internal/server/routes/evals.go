package routes

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/evals"
)

// EvalRunScope lets an API key run evaluations: claim runs, read their cases
// and report results. It reaches nothing else of the admin API.
const EvalRunScope = "evals:run"

// EvalsHandler serves evaluation runs: administrators start and read them
// under /admin/evals, runners play them under /v1/evals.
type EvalsHandler struct {
	Store        *evals.Store
	RequireAdmin func(w http.ResponseWriter, r *http.Request) bool
}

// OnlyAdmins lets administrators through.
func (h *EvalsHandler) OnlyAdmins(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.RequireAdmin == nil || h.RequireAdmin(w, r) {
			next.ServeHTTP(w, r)
		}
	})
}

// OnlyRunners lets through an API key with the evals:run scope, or an
// administrator.
func (h *EvalsHandler) OnlyRunners(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := auth.FromContext(r.Context()); ok && p != nil && p.TokenType == "api_key" {
			for _, s := range p.Roles {
				if s == EvalRunScope {
					next.ServeHTTP(w, r)
					return
				}
			}
			writeJSON(w, http.StatusForbidden, errPayload("forbidden", "this key cannot run evaluations: give it the evals:run scope"))
			return
		}
		h.OnlyAdmins(next).ServeHTTP(w, r)
	})
}

func evalError(w http.ResponseWriter, err error, what string) {
	switch {
	case errors.Is(err, evals.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "no such "+what))
	case errors.Is(err, evals.ErrNoCases):
		writeJSON(w, http.StatusUnprocessableEntity, errPayload("no_cases", "the dataset has no case to replay"))
	case errors.Is(err, evals.ErrFinished):
		writeJSON(w, http.StatusConflict, errPayload("run_over", "the run is not running: it was stopped or has ended"))
	case errors.Is(err, evals.ErrBadInput):
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "give a dataset_id, a mode (live or recorded), a budget_usd above 0 and a number of messages (0 = all)"))
	default:
		writeJSON(w, http.StatusInternalServerError, errPayload("query_failed", "could not "+what))
	}
}

func (h *EvalsHandler) Estimate(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	dataset, _ := strconv.ParseInt(q.Get("dataset_id"), 10, 64)
	messages, _ := strconv.Atoi(q.Get("messages"))
	from, _ := strconv.Atoi(q.Get("from_message"))
	if dataset < 1 || messages < 0 || from < 0 {
		evalError(w, evals.ErrBadInput, "estimate")
		return
	}
	est, err := h.Store.Estimate(r.Context(), dataset, strings.TrimSpace(q.Get("model")), from, messages)
	if err != nil {
		evalError(w, err, "dataset")
		return
	}
	writeJSON(w, http.StatusOK, est)
}

func (h *EvalsHandler) Create(w http.ResponseWriter, r *http.Request) {
	var in evals.NewRun
	if !decodeStrict(w, r, &in) {
		return
	}
	by := ""
	if p, ok := auth.FromContext(r.Context()); ok && p != nil {
		by = p.Email
		if by == "" {
			by = p.UserID
		}
	}
	run, err := h.Store.Create(r.Context(), in, by)
	if err != nil {
		evalError(w, err, "dataset")
		return
	}
	writeJSON(w, http.StatusCreated, run)
}

func (h *EvalsHandler) List(w http.ResponseWriter, r *http.Request) {
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	runs, err := h.Store.List(r.Context(), before, limit+1)
	if err != nil {
		evalError(w, err, "read the runs")
		return
	}
	out := map[string]any{"items": runs}
	if len(runs) > limit {
		out["items"] = runs[:limit]
		out["next_before"] = runs[limit-1].ID
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *EvalsHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	run, results, err := h.Store.Get(r.Context(), id)
	if err != nil {
		evalError(w, err, "run")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "results": results})
}

func (h *EvalsHandler) Stop(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	run, err := h.Store.RequestStop(r.Context(), id)
	if err != nil {
		evalError(w, err, "run")
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func caseParam(w http.ResponseWriter, r *http.Request) (int64, int64, bool) {
	run, ok := idParam(w, r)
	if !ok {
		return 0, 0, false
	}
	c, err := strconv.ParseInt(pathParam(r, "case_id"), 10, 64)
	if err != nil || c < 1 {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_request", "the case id is a positive number"))
		return 0, 0, false
	}
	return run, c, true
}

func (h *EvalsHandler) Compare(w http.ResponseWriter, r *http.Request) {
	run, c, ok := caseParam(w, r)
	if !ok {
		return
	}
	cmp, err := h.Store.Compare(r.Context(), run, c)
	if err != nil {
		evalError(w, err, "case")
		return
	}
	writeJSON(w, http.StatusOK, cmp)
}

// Claim gives the oldest queued run to the runner, with its cases, or 204.
func (h *EvalsHandler) Claim(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Runner string `json:"runner"`
	}
	if !decodeStrict(w, r, &in) {
		return
	}
	run, results, err := h.Store.Claim(r.Context(), strings.TrimSpace(in.Runner))
	if err != nil {
		evalError(w, err, "claim a run")
		return
	}
	if run == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "results": results, "variant": evals.Variant(run.Model)})
}

func (h *EvalsHandler) Source(w http.ResponseWriter, r *http.Request) {
	run, c, ok := caseParam(w, r)
	if !ok {
		return
	}
	body, contentType, err := h.Store.Source(r.Context(), run, c)
	if err != nil {
		evalError(w, err, "case")
		return
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(body)
}

func (h *EvalsHandler) CaseStarted(w http.ResponseWriter, r *http.Request) {
	run, c, ok := caseParam(w, r)
	if !ok {
		return
	}
	var in struct {
		ReplaySessionID string `json:"replay_session_id"`
	}
	if !decodeStrict(w, r, &in) {
		return
	}
	if err := h.Store.CaseStarted(r.Context(), run, c, in.ReplaySessionID); err != nil {
		evalError(w, err, "case")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *EvalsHandler) CaseFinished(w http.ResponseWriter, r *http.Request) {
	run, c, ok := caseParam(w, r)
	if !ok {
		return
	}
	var in evals.CaseOutcome
	if !decodeStrict(w, r, &in) {
		return
	}
	if err := h.Store.CaseFinished(r.Context(), run, c, in); err != nil {
		evalError(w, err, "case")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *EvalsHandler) Finish(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var in struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if !decodeStrict(w, r, &in) {
		return
	}
	if err := h.Store.Finish(r.Context(), id, in.Status, in.Error); err != nil {
		evalError(w, err, "run")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
