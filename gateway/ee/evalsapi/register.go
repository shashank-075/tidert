package evalsapi

import (
	"context"

	"github.com/tidert/tidert/gateway/ee/evals"
	"github.com/tidert/tidert/gateway/internal/extension"
)

func init() {
	extension.Register("evals", Start)
}

// Start serves evaluation runs: an admin replays a dataset against another
// model, prompt or runtime, and runners report each case.
func Start(_ context.Context, h extension.Host) (extension.Features, error) {
	if h.Datasets == nil {
		return extension.Features{}, nil
	}
	ev := &EvalsHandler{Store: evals.NewStore(h.DB, h.Datasets)}
	return extension.Features{Mount: func(r extension.Routers) {
		ev.RequireAdmin = r.RequireAdmin
		if r.User != nil {
			runner := r.User.With(ev.OnlyRunners)
			runner.Post("/v1/evals/claim", ev.Claim)
			runner.Get("/v1/evals/runs/{id}", ev.Get)
			runner.Get("/v1/evals/runs/{id}/cases/{case_id}/source", ev.Source)
			runner.Post("/v1/evals/runs/{id}/cases/{case_id}/start", ev.CaseStarted)
			runner.Post("/v1/evals/runs/{id}/cases/{case_id}/finish", ev.CaseFinished)
			runner.Post("/v1/evals/runs/{id}/finish", ev.Finish)
		}
		if r.Admin != nil {
			admin := r.Admin.With(ev.OnlyAdmins)
			admin.Get("/admin/evals/estimate", ev.Estimate)
			admin.Get("/admin/evals/runs", ev.List)
			admin.Get("/admin/evals/runs/{id}", ev.Get)
			admin.Get("/admin/evals/runs/{id}/cases/{case_id}", ev.Compare)
			admin.Post("/admin/evals/runs", ev.Create)
			admin.Post("/admin/evals/runs/{id}/stop", ev.Stop)
		}
	}}, nil
}
