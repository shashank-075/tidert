package wiring

import (
	"log/slog"

	"github.com/tidert/tidert/harness/internal/runtime/guard"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
)

// warnUnmatchedGuardTools reports the guard rules that name a tool the app no longer has. It runs when an app's tools
// change, never on a call.
func warnUnmatchedGuardTools(app *appmgr.RuntimeApp, universe []policy.AvailableAction) {
	if app == nil || app.Definition == nil || app.Definition.Security == nil || app.Definition.Security.Guard == nil {
		return
	}
	names := make([]string, len(universe))
	for i := range universe {
		names[i] = universe[i].Module + "." + universe[i].Action
	}
	for _, u := range guard.UnmatchedTools(app.Definition.Security.Guard, names) {
		slog.Warn("guard: a rule names a tool this app does not have, so it protects nothing; the tool may have been renamed",
			"app", app.Definition.App.AppID, "rule", u.Rule, "tool", u.Tool)
	}
}
