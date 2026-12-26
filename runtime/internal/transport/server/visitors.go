package server

import (
	"context"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/policy"
	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
)

// A visitor is a person who writes on the channel account of one of the app's users. The runtime made their user, and
// counts what they use as that user's: nothing they send can change whose visitor they are.

// visitorOf is what the app may know of the user a visitor writes to.
func visitorOf(ctx context.Context, st *publicapi.Store, u *models.PublicEndUser) map[string]any {
	out := map[string]any{}
	if host, err := st.EndUserRecord(ctx, u.BilledTo); err == nil {
		if host.Name != "" {
			out["name"] = host.Name
		}
		if host.Kind == publicapi.UserToken {
			out["external_id"] = host.ExternalID
		}
	}
	return out
}

// isVisitor says yes when it cannot tell: a visitor taken for a user would get the tools kept from them.
func (d *Daemon) isVisitor(userID string) bool {
	id, ok := strings.CutPrefix(userID, "eu_")
	if !ok || d.gdb == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	u, err := publicapi.New(d.gdb).EndUserRecord(ctx, id)
	return err != nil || u.BilledTo != ""
}

// lentToVisitor names the user whose credentials an MCP server is called with for a visitor. nil: the caller's own.
func (d *Daemon) lentToVisitor(ctx context.Context, userID, appID, server, tool string) *mcpoauth.Loan {
	id, ok := strings.CutPrefix(userID, "eu_")
	if !ok || d.gdb == nil || d.appMgr == nil {
		return nil
	}
	app, err := d.appMgr.Get(ctx, appID)
	if err != nil || app == nil || app.Definition == nil || app.Definition.Tools == nil || !policy.LentToVisitor(app.Definition.Tools.Capabilities, server, tool) {
		return nil
	}
	u, err := publicapi.New(d.gdb).EndUserRecord(ctx, id)
	if err != nil || u.BilledTo == "" {
		return nil
	}
	return &mcpoauth.Loan{User: "eu_" + u.BilledTo, Visitor: u.ExternalID}
}

// forVisitor keeps the tools an app lists for its visitors, so that the agent neither sees nor finds the others.
func (a registryActions) forVisitor(appID, userID string, all []policy.AvailableAction) []policy.AvailableAction {
	if a.Visitor == nil || a.Apps == nil {
		return all
	}
	app, err := a.Apps.Get(context.Background(), appID)
	if err != nil || app == nil || app.Definition == nil || app.Definition.Tools == nil {
		return all
	}
	caps := app.Definition.Tools.Capabilities
	if caps == nil || caps.Visitors == nil || !a.Visitor(userID) {
		return all
	}
	kept := make([]policy.AvailableAction, 0, len(all))
	for _, t := range all {
		if policy.VisitorMay(caps, t.Module, t.Action) {
			kept = append(kept, t)
		}
	}
	return kept
}
