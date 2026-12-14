package server

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/publicapi"
)

// The plans of the key's project: what its users may use, enforced before the
// agent runs. A project made with tided key create belongs to no account, so
// its secret key is how its plans are managed.

func (d *Daemon) v1ListPlans(w http.ResponseWriter, r *http.Request) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return
	}
	plans, err := publicapi.New(d.gdb).ListPlans(r.Context(), p.Project.OwnerScope, p.Project.ID)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	v1OK(w, http.StatusOK, map[string]any{"data": plans})
}

func (d *Daemon) v1PutPlan(w http.ResponseWriter, r *http.Request) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return
	}
	var plan publicapi.Plan
	if !v1Decode(w, r, &plan) {
		return
	}
	plan.Key = chi.URLParam(r, "plan")
	saved, err := publicapi.New(d.gdb).SavePlan(r.Context(), p.Project.OwnerScope, p.Project.ID, plan)
	switch {
	case errors.Is(err, publicapi.ErrBadInput):
		v1Invalid(w, r, "plan", "key: a lowercase letter then up to 39 of a-z 0-9 _ -; name: 1 to 80 characters; limits: up to 30 of {counter: messages, amount: a whole number, period: day, week, month or lifetime}; features: up to 50; a project holds 20 plans at most")
	case err != nil:
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
	default:
		v1OK(w, http.StatusOK, saved)
	}
}

func (d *Daemon) v1DeletePlan(w http.ResponseWriter, r *http.Request) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return
	}
	err := publicapi.New(d.gdb).DeletePlan(r.Context(), p.Project.OwnerScope, p.Project.ID, chi.URLParam(r, "plan"))
	switch {
	case errors.Is(err, publicapi.ErrBadInput):
		v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "default_plan", Message: "make another plan the default before deleting this one"})
	case errors.Is(err, publicapi.ErrPlanNotFound), errors.Is(err, publicapi.ErrNotFound):
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "plan_not_found", Message: "the project has no plan with this key"})
	case err != nil:
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
