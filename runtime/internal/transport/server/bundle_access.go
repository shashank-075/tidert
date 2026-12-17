package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func callerIsAdmin(ctx context.Context) bool {
	c := ClaimsOf(ctx)
	if c == nil {
		return false
	}
	for _, role := range c.Roles {
		if strings.EqualFold(role, "admin") {
			return true
		}
	}
	for _, p := range c.Permissions {
		switch strings.ToLower(p) {
		case "*", "admin":
			return true
		}
	}
	return false
}

// canReadAppSource reports whether the caller may pull an app's whole bundle:
// its YAML, system prompts, MCP wiring and every file shipped with it.
//
// Running an app and reading how it was written are different permissions.
// VisibleToCaller answers the first and lets anyone reach a production app,
// which is right for running it and wrong for handing out its source.
func (d *Daemon) canReadAppSource(ctx context.Context, app *appmgr.App) bool {
	if app == nil {
		return false
	}
	if d.cfg == nil || !d.cfg.Auth.Enabled {
		return true
	}
	userID := userIDOf(ctx)
	if userID == "" || userID == "anonymous" {
		return false
	}
	if app.OwnerUserID != "" && app.OwnerUserID == userID {
		return true
	}
	return callerIsAdmin(ctx)
}

func (d *Daemon) canBindOwnConnection(ctx context.Context, app *appmgr.App) bool {
	if app == nil {
		return false
	}
	userID := userIDOf(ctx)
	if userID == "" || userID == "anonymous" {
		return false
	}
	if d.canReadAppSource(ctx, app) {
		return true
	}
	if d.gdb == nil {
		return false
	}
	var row models.AppInstall
	err := d.gdb.WithContext(ctx).
		Where("app_id = ? AND user_id = ? AND status = ?", app.AppID, userID, "active").
		First(&row).Error
	return err == nil
}

func (d *Daemon) requireAppOwner(w http.ResponseWriter, r *http.Request) bool {
	appID := chi.URLParam(r, "app_id")
	app, err := d.appMgr.GetApp(r.Context(), appID)
	if err != nil {
		writeError(w, appMgrErrStatus(err), "app_not_found", err.Error())
		return false
	}
	if !d.canReadAppSource(r.Context(), app) {
		writeError(w, http.StatusForbidden, "forbidden", "you do not own this app")
		return false
	}
	return true
}

// requirePerUserSecretAccess gates the per-user secret endpoints. Every secret is
// stored keyed by the caller's uid, so the question is who may manage THEIR OWN
// copy for this app:
//   - An OWNED app (OwnerUserID set — a dev's app): only the owner/admin. A
//     non-owner must not touch it even to set their own key (they don't use it as
//     a multi-tenant app), preserving the "no hijack of someone else's app" rule.
//   - An OWNERLESS app (builtins like claw, OwnerUserID==""): any user the app is
//     visible to may manage their own per-user secret (their bot token, etc.).
//
// Returns false and writes the response when access is denied.
func (d *Daemon) requirePerUserSecretAccess(w http.ResponseWriter, r *http.Request) bool {
	appID := chi.URLParam(r, "app_id")
	if appID == bgAuthApp || strings.HasPrefix(appID, "__") {
		writeError(w, http.StatusNotFound, "app_not_found", "app not found")
		return false
	}
	app, err := d.appMgr.GetApp(r.Context(), appID)
	if err != nil {
		writeError(w, appMgrErrStatus(err), "app_not_found", err.Error())
		return false
	}
	// Ownerless (builtin) app: usage-gated, per-user.
	if app != nil && app.OwnerUserID == "" {
		if !d.appVisible(r.Context(), app, userIDOf(r.Context())) {
			writeError(w, http.StatusNotFound, "app_not_found", "app \""+appID+"\" is not installed or not enabled")
			return false
		}
		return true
	}
	// Owned app: owner/admin only.
	if !d.canReadAppSource(r.Context(), app) {
		writeError(w, http.StatusForbidden, "forbidden", "you do not own this app")
		return false
	}
	return true
}
