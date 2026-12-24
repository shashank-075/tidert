package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"github.com/tidert/tidert/runtime/internal/transport/apihttp"
)

func osReadDir(name string) ([]os.DirEntry, error) { return os.ReadDir(name) }

type installRequest struct {
	Source string `json:"source"`
}

type installResponse struct {
	AppID      string   `json:"app_id"`
	Name       string   `json:"name"`
	Version    string   `json:"version"`
	Source     string   `json:"source"`
	InstallDir string   `json:"install_dir"`
	Enabled    bool     `json:"enabled"`
	BYOK       bool     `json:"byok"`
	Warnings   []string `json:"warnings,omitempty"`
}

func (d *Daemon) installApp(w http.ResponseWriter, r *http.Request) {
	var req installRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.Source == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "source required")
		return
	}

	// A source on this machine (a directory or a file of the server) makes the
	// daemon read that path: only an administrator may name one.
	if !d.mayActOnHost(r.Context()) {
		writeError(w, http.StatusForbidden, "admin_only", "installing from a path on the server is reserved to administrators")
		return
	}

	jwt := bearerToken(r)
	installOpts := appmgr.InstallOpts{OwnerUserID: userIDOf(r.Context())}

	if d.appCompiler != nil {
		d.appCompiler.InvalidateCatalog()
	}
	app, err := d.appMgr.InstallWithOpts(r.Context(), req.Source, jwt, installOpts)
	if err != nil {
		writeError(w, appMgrErrStatus(err), "install_failed", err.Error())
		return
	}
	d.forgetApp(app.AppID)
	go func(app *appmgr.App) {
		defer safego.Recover("server.installApp")
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		d.pushTriggersToBackground(ctx, app, jwt)
	}(app)
	// Fetch whatever the app says it needs, now rather than never: nothing else
	// asks, and an app whose tool is missing fails at the moment the user is
	// counting on it. A requirement is a binary that runs on this machine, so
	// only an administrator's install fetches one.
	if d.mayActOnHost(r.Context()) {
		go func(appID string) {
			defer safego.Recover("server.installApp")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			d.provisionAppRequirements(ctx, appID)
		}(app.AppID)
	}
	writeJSON(w, http.StatusOK, installResponse{
		AppID: app.AppID, Name: app.Name, Version: app.Version,
		// The resolved source, not the requested one: an upgrade may carry none
		// and be served from the URI recorded at install time.
		Source: app.Source, InstallDir: filepath.Join(d.cfg.Apps.Root, app.AppID),
		Enabled: app.Enabled, BYOK: app.BYOK, Warnings: app.Warnings,
	})
}

func isRemoteAppSource(src string) bool {
	s := strings.ToLower(strings.TrimSpace(src))
	return strings.HasPrefix(s, "hub://") || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")
}

func (d *Daemon) upgradeApp(w http.ResponseWriter, r *http.Request) {
	if !d.requireAppOwner(w, r) {
		return
	}
	appID := chi.URLParam(r, "app_id")
	var req installRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if !d.mayActOnHost(r.Context()) {
		src := strings.TrimSpace(req.Source)
		if src == "" {
			if cur, gerr := d.appMgr.GetApp(r.Context(), appID); gerr == nil && cur != nil {
				src = strings.TrimSpace(cur.Source)
			}
		}
		if src == "" || !isRemoteAppSource(src) {
			writeError(w, http.StatusForbidden, "admin_only", "upgrading from a path on the server is reserved to administrators")
			return
		}
	}
	app, err := d.appMgr.Upgrade(r.Context(), appID, req.Source, bearerToken(r))
	if err != nil {
		writeError(w, appMgrErrStatus(err), "upgrade_failed", err.Error())
		return
	}
	d.forgetApp(appID)
	writeJSON(w, http.StatusOK, installResponse{
		AppID: app.AppID, Name: app.Name, Version: app.Version,
		// The resolved source, not the requested one: an upgrade may carry none
		// and be served from the URI recorded at install time.
		Source: app.Source, InstallDir: filepath.Join(d.cfg.Apps.Root, app.AppID),
		Enabled: app.Enabled, BYOK: app.BYOK, Warnings: app.Warnings,
	})
}

func (d *Daemon) uninstallApp(w http.ResponseWriter, r *http.Request) {
	if !d.requireAppOwner(w, r) {
		return
	}
	appID := chi.URLParam(r, "app_id")
	purge := r.URL.Query().Get("purge") == "true"
	if err := d.appMgr.Uninstall(r.Context(), appID, purge); err != nil {
		writeError(w, appMgrErrStatus(err), "uninstall_failed", err.Error())
		return
	}
	if d.functions != nil {
		d.functions.drop(appID)
	}
	if d.userSkills != nil {
		d.userSkills.ForgetApp(appID)
	}
	d.purgeTriggersFromBackground(r.Context(), appID)
	d.forgetApp(appID)
	writeJSON(w, http.StatusOK, map[string]any{
		"app_id":      appID,
		"uninstalled": true,
		"purge":       purge,
	})
}

func (d *Daemon) enableApp(w http.ResponseWriter, r *http.Request) {
	if !d.requireAppOwner(w, r) {
		return
	}
	appID := chi.URLParam(r, "app_id")
	if d.appRemoved(r.Context(), appID) {
		writeError(w, http.StatusConflict, "app_removed", "this app was removed and cannot be re-enabled")
		return
	}
	if err := d.appMgr.Enable(r.Context(), appID); err != nil {
		writeError(w, appMgrErrStatus(err), "enable_failed", err.Error())
		return
	}
	d.pauseTriggersInBackground(r.Context(), appID, false)
	writeJSON(w, http.StatusOK, map[string]any{"app_id": appID, "enabled": true})
}

func (d *Daemon) disableApp(w http.ResponseWriter, r *http.Request) {
	if !d.requireAppOwner(w, r) {
		return
	}
	appID := chi.URLParam(r, "app_id")
	if err := d.appMgr.Disable(r.Context(), appID); err != nil {
		writeError(w, appMgrErrStatus(err), "disable_failed", err.Error())
		return
	}
	d.pauseTriggersInBackground(r.Context(), appID, true)
	writeJSON(w, http.StatusOK, map[string]any{"app_id": appID, "enabled": false})
}

func (d *Daemon) setAppBYOK(w http.ResponseWriter, r *http.Request) {
	if !d.requireAppOwner(w, r) {
		return
	}
	appID := chi.URLParam(r, "app_id")
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := d.appMgr.SetBYOK(r.Context(), appID, body.Enabled); err != nil {
		code := "set_byok_failed"
		if errors.Is(err, appmgr.ErrBYOKLocked) {
			code = "byok_locked"
		}
		writeError(w, appMgrErrStatus(err), code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"app_id": appID,
		"byok":   body.Enabled,
	})
}

// manifestRequiredConnectors lists the connectors an app declares it NEEDS via
// tools.modules.connector.constraints.required: [gmail, slack]. Drives the setup
// form (the user is prompted to connect these) - never blocking: a missing
// connector degrades gracefully at call time, it never gates chat opening.
func manifestRequiredConnectors(def *schema.AppDefinition) []string {
	out := []string{}
	if def == nil || def.Tools == nil {
		return out
	}
	mb, ok := def.Tools.Modules["connector"]
	if !ok || mb.Constraints == nil {
		return out
	}
	raw, ok := mb.Constraints["required"]
	if !ok {
		return out
	}
	switch v := raw.(type) {
	case []string:
		out = append(out, v...)
	case []any:
		for _, e := range v {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func (d *Daemon) setAppDisplayName(w http.ResponseWriter, r *http.Request) {
	if !d.requireAppOwner(w, r) {
		return
	}
	appID := chi.URLParam(r, "app_id")
	var body struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if err := d.appMgr.SetDisplayName(r.Context(), appID, body.Name); err != nil {
		writeError(w, appMgrErrStatus(err), "set_display_name_failed", err.Error())
		return
	}
	short := strings.TrimSpace(body.Name)
	if ra, err := d.appMgr.Get(r.Context(), appID); err == nil && ra != nil && ra.Meta != nil {
		short = ra.Meta.ShortName
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"app_id":     appID,
		"short_name": short,
	})
}

func (d *Daemon) reloadApp(w http.ResponseWriter, r *http.Request) {
	if !d.requireAppOwner(w, r) {
		return
	}
	appID := chi.URLParam(r, "app_id")
	if err := d.appMgr.Reload(r.Context(), appID); err != nil {
		writeError(w, appMgrErrStatus(err), "reload_failed", err.Error())
		return
	}
	d.forgetApp(appID)
	app, err := d.appMgr.GetApp(r.Context(), appID)
	if err != nil {
		writeError(w, appMgrErrStatus(err), "reload_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, app)
}

func (d *Daemon) listApps(w http.ResponseWriter, r *http.Request) {
	includeDisabled := r.URL.Query().Get("include_disabled") == "true"
	apps, err := d.appMgr.List(r.Context(), includeDisabled)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	uid := userIDOf(r.Context())
	// Craft "my apps": ?mine=1 or ?mine=true (also ?owned=…).
	mineQ := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mine")))
	ownedQ := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("owned")))
	mine := mineQ == "1" || mineQ == "true" || ownedQ == "1" || ownedQ == "true"
	// Default catalogue (home / agents) hides debug installs. Drafts
	// use ?mine=1; opt-in with ?include_debug=1 for tooling.
	incDbg := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("include_debug")))
	includeDebug := mine || incDbg == "1" || incDbg == "true"
	origin := strings.TrimSpace(r.URL.Query().Get("origin"))
	visitor := embedUserOf(r.Context())
	filtered := make([]appmgr.App, 0, len(apps))
	for i := range apps {
		a := apps[i]
		if visitor != nil && !visitor.allows(a.AppID) {
			continue
		}
		if !d.appVisible(r.Context(), &a, uid) {
			continue
		}
		if visitor == nil && d.hiddenFromCaller(r.Context(), uid, a.AppID) {
			continue
		}
		if !a.Enabled && d.appRemoved(r.Context(), a.AppID) {
			continue
		}
		if !includeDebug {
			vis := a.Visibility
			if vis == "" {
				vis = appmgr.VisibilityProduction
			}
			if vis == appmgr.VisibilityDebug {
				continue
			}
		}
		if mine && (uid == "" || a.OwnerUserID != uid) {
			continue
		}
		if origin != "" && a.Origin != origin {
			continue
		}
		filtered = append(filtered, a)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"data":    filtered,
		"apps":    filtered,
		"count":   len(filtered),
	})
}

func (d *Daemon) appsHealth(w http.ResponseWriter, r *http.Request) {
	broken := d.appMgr.BrokenApps()
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"broken":  broken,
		"count":   len(broken),
		"healthy": len(broken) == 0,
	})
}

func (d *Daemon) listDisabledApps(w http.ResponseWriter, r *http.Request) {
	all, err := d.appMgr.ListDisabled(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	apps := all[:0]
	for i := range all {
		a := all[i]
		if d.appRemoved(r.Context(), a.AppID) {
			continue
		}
		if a.OwnerUserID != "" && !d.canReadAppSource(r.Context(), &a) {
			continue
		}
		a.Channel = d.appIsChannel(r.Context(), a.AppID)
		apps = append(apps, a)
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": apps, "apps": apps, "count": len(apps)})
}

func (d *Daemon) getApp(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	app, err := d.appMgr.GetApp(r.Context(), appID)
	if err != nil {
		writeError(w, appMgrErrStatus(err), "get_failed", err.Error())
		return
	}
	if !d.appVisible(r.Context(), app, userIDOf(r.Context())) {
		writeError(w, http.StatusNotFound, "app_not_found", "app \""+appID+"\" is not installed or not enabled")
		return
	}
	writeJSON(w, http.StatusOK, app)
}

// builderAppIDAvailable reports whether an app_id is ALREADY taken, GLOBALLY
// (any owner, any visibility - including other users' owner-only debug installs),
// without leaking the app itself ({app_id, taken}). The identity dialog's old
// check hit GET /api/apps/{id}, which 404s on a stranger's debug install, so a
// taken id looked free right up until deploy refused it (a 403 the builder then
// mislabelled as "please sign in"). This pure-existence check closes that hole.
func (d *Daemon) builderAppIDAvailable(w http.ResponseWriter, r *http.Request) {
	if d.appMgr == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "app manager not ready")
		return
	}
	appID := chi.URLParam(r, "app_id")
	if appID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "app_id required")
		return
	}
	_, err := d.appMgr.GetApp(r.Context(), appID)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"app_id": appID, "taken": true})
	case errors.Is(err, appmgr.ErrAppNotFound):
		writeJSON(w, http.StatusOK, map[string]any{"app_id": appID, "taken": false})
	default:
		writeError(w, http.StatusServiceUnavailable, "unavailable", err.Error())
	}
}

func (d *Daemon) appVisibleGate(w http.ResponseWriter, r *http.Request, appID string) bool {
	app, err := d.appMgr.GetApp(r.Context(), appID)
	if err != nil || !d.appVisible(r.Context(), app, userIDOf(r.Context())) {
		writeError(w, http.StatusNotFound, "app_not_found", "app \""+appID+"\" is not installed or not enabled")
		return false
	}
	return true
}

func (d *Daemon) getManifest(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	if !d.appVisibleGate(w, r, appID) {
		return
	}
	def, err := d.appMgr.GetManifest(r.Context(), appID)
	if err != nil {
		writeError(w, appMgrErrStatus(err), "manifest_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, d.manifestFor(r, appID, def))
}

func (d *Daemon) manifestFor(r *http.Request, appID string, def any) any {
	if embedUserOf(r.Context()) != nil {
		return visitorManifest(def)
	}
	if app, err := d.appMgr.GetApp(r.Context(), appID); err != nil || app == nil || app.OwnerUserID == "" || app.OwnerUserID != userIDOf(r.Context()) {
		return redactedManifest(def)
	}
	return def
}

func (d *Daemon) getAppDocs(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	if !d.appVisibleGate(w, r, appID) {
		return
	}
	def, err := d.appMgr.GetManifest(r.Context(), appID)
	if err != nil {
		writeError(w, appMgrErrStatus(err), "docs_failed", err.Error())
		return
	}
	if def.Docs == nil || len(def.Docs.Pages) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"pages":           []any{},
			"default_page_id": "",
		})
		return
	}
	pages := make([]map[string]string, 0, len(def.Docs.Pages))
	for _, p := range def.Docs.Pages {
		if p.ID == "" || p.Path == "" {
			continue
		}
		title := p.Title
		if title == "" {
			title = p.ID
		}
		row := map[string]string{
			"id":    p.ID,
			"title": title,
		}
		if p.Section != "" {
			row["section"] = p.Section
		}
		pages = append(pages, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pages":           pages,
		"default_page_id": defaultDocsPageID(def.Docs),
	})
}

func (d *Daemon) getAppDocsPage(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	pageID := chi.URLParam(r, "page_id")
	if !d.appVisibleGate(w, r, appID) {
		return
	}
	def, err := d.appMgr.GetManifest(r.Context(), appID)
	if err != nil {
		writeError(w, appMgrErrStatus(err), "docs_failed", err.Error())
		return
	}
	page, ok := findDocsPage(def.Docs, pageID)
	if !ok {
		writeError(w, http.StatusNotFound, "docs_page_not_found", "documentation page not found")
		return
	}
	bundle := filepath.Join(d.cfg.Apps.Root, appID)
	abs, err := resolveDocsMarkdownPath(bundle, page.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, "docs_path_invalid", err.Error())
		return
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "docs_file_missing", "documentation file not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "docs_read_failed", err.Error())
		return
	}
	title := page.Title
	if title == "" {
		title = page.ID
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":       page.ID,
		"title":    title,
		"markdown": string(data),
	})
}

func defaultDocsPageID(docs *schema.DocsBlock) string {
	if docs == nil || len(docs.Pages) == 0 {
		return ""
	}
	if docs.Readme != "" {
		for _, p := range docs.Pages {
			if p.Path == docs.Readme && p.ID != "" {
				return p.ID
			}
		}
	}
	for _, p := range docs.Pages {
		if p.ID != "" {
			return p.ID
		}
	}
	return ""
}

func findDocsPage(docs *schema.DocsBlock, pageID string) (schema.DocsPage, bool) {
	if docs == nil || pageID == "" {
		return schema.DocsPage{}, false
	}
	for _, p := range docs.Pages {
		if p.ID == pageID && p.Path != "" {
			return p, true
		}
	}
	return schema.DocsPage{}, false
}

func resolveDocsMarkdownPath(bundle, rel string) (string, error) {
	rel = filepath.Clean(strings.TrimSpace(rel))
	if rel == "" || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("invalid documentation path")
	}
	if !strings.EqualFold(filepath.Ext(rel), ".md") {
		return "", fmt.Errorf("documentation path must be a .md file")
	}
	bundleAbs, err := filepath.Abs(bundle)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(filepath.Join(bundleAbs, rel))
	if err != nil {
		return "", err
	}
	sep := string(filepath.Separator)
	if abs != bundleAbs && !strings.HasPrefix(abs, bundleAbs+sep) {
		return "", fmt.Errorf("path escapes bundle")
	}
	return abs, nil
}

func (d *Daemon) serveIcon(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	if !d.appVisibleGate(w, r, appID) {
		return
	}
	app, err := d.appMgr.GetApp(r.Context(), appID)
	if err != nil {
		writeError(w, appMgrErrStatus(err), "icon_failed", err.Error())
		return
	}
	bundle, ok := withinDir(d.cfg.Apps.Root, filepath.Join(d.cfg.Apps.Root, appID))
	if !ok || bundle == filepath.Clean(d.cfg.Apps.Root) {
		writeError(w, http.StatusForbidden, "forbidden", "invalid app id")
		return
	}

	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	assetsDir := filepath.Join(bundle, "assets")
	if app.Icon != "" && isImageRef(app.Icon) {
		serveBundleFile(w, r, assetsDir, filepath.Join(assetsDir, filepath.Clean("/"+app.Icon)), false)
		return
	}
	matches, _ := filepath.Glob(filepath.Join(assetsDir, "icon.*"))
	if len(matches) > 0 {
		serveBundleFile(w, r, assetsDir, matches[0], false)
		return
	}
	svg := renderBrandTileSVG(appID, app.Name, app.Color)
	h := fnv.New64a()
	_, _ = h.Write([]byte(svg))
	etag := fmt.Sprintf("%q", strconv.FormatUint(h.Sum64(), 16))
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	_, _ = w.Write([]byte(svg))
}

func isImageRef(s string) bool {
	ext := strings.ToLower(filepath.Ext(s))
	switch ext {
	case ".png", ".svg", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".avif":
		return true
	}
	return false
}

var brandPalette = []string{
	"#6366F1", "#8B5CF6", "#3B82F6", "#0EA5E9", "#10B981",
	"#0FB5A6", "#F59E0B", "#EF4444", "#EC4899", "#5B8DEF",
}

func shadeHex(hex string, f float64) string {
	h := strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(h) != 6 {
		return hex
	}
	v, err := strconv.ParseUint(h, 16, 32)
	if err != nil {
		return hex
	}
	r, g, b := float64(v>>16&0xff), float64(v>>8&0xff), float64(v&0xff)
	if f >= 0 {
		r += (255 - r) * f
		g += (255 - g) * f
		b += (255 - b) * f
	} else {
		r *= 1 + f
		g *= 1 + f
		b *= 1 + f
	}
	cl := func(x float64) uint64 {
		if x < 0 {
			return 0
		}
		if x > 255 {
			return 255
		}
		return uint64(x)
	}
	return fmt.Sprintf("#%02x%02x%02x", cl(r), cl(g), cl(b))
}

func brandMonogram(name string) string {
	var out []rune
	for _, w := range strings.Fields(name) {
		for _, r := range w {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				out = append(out, unicode.ToUpper(r))
				break
			}
		}
		if len(out) == 2 {
			break
		}
	}
	if len(out) == 0 {
		return "?"
	}
	return string(out)
}

func renderBrandTileSVG(appID, name, hexColor string) string {
	base := strings.TrimSpace(hexColor)
	if len(strings.TrimPrefix(base, "#")) != 6 {
		h := fnv.New32a()
		_, _ = h.Write([]byte(appID))
		base = brandPalette[h.Sum32()%uint32(len(brandPalette))]
	}
	mono := brandMonogram(name)
	fontSize := "56"
	if len([]rune(mono)) > 1 {
		fontSize = "44"
	}
	uid := strings.NewReplacer("-", "", ".", "", "_", "").Replace(appID)
	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 128 128">` +
		`<defs>` +
		`<linearGradient id="bg` + uid + `" x1="0" y1="0" x2="0.5" y2="1">` +
		`<stop offset="0" stop-color="` + shadeHex(base, 0.20) + `"/>` +
		`<stop offset="1" stop-color="` + shadeHex(base, -0.34) + `"/>` +
		`</linearGradient>` +
		`<linearGradient id="gl` + uid + `" x1="0" y1="0" x2="0" y2="1">` +
		`<stop offset="0" stop-color="#fff" stop-opacity="0.28"/>` +
		`<stop offset="0.55" stop-color="#fff" stop-opacity="0"/>` +
		`</linearGradient>` +
		`</defs>` +
		`<rect width="128" height="128" rx="30" fill="url(#bg` + uid + `)"/>` +
		`<rect width="128" height="128" rx="30" fill="url(#gl` + uid + `)"/>` +
		`<rect x="1" y="1" width="126" height="126" rx="29" fill="none" stroke="#fff" stroke-opacity="0.20" stroke-width="1.2"/>` +
		`<text x="64" y="66" text-anchor="middle" dominant-baseline="central" ` +
		`font-size="` + fontSize + `" font-weight="700" ` +
		`font-family="system-ui, -apple-system, &quot;Segoe UI&quot;, sans-serif" ` +
		`fill="#ffffff" fill-opacity="0.96">` + escapeXMLContent(mono) + `</text>` +
		`</svg>`
}

func escapeXMLContent(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&apos;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (d *Daemon) listFiles(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	if app, err := d.appMgr.GetApp(r.Context(), appID); err != nil || app == nil || app.OwnerUserID == "" || app.OwnerUserID != userIDOf(r.Context()) {
		writeError(w, http.StatusNotFound, "app_not_found", "app \""+appID+"\" is not installed or not enabled")
		return
	}
	bundle, ok := withinDir(d.cfg.Apps.Root, filepath.Join(d.cfg.Apps.Root, appID))
	if !ok || bundle == filepath.Clean(d.cfg.Apps.Root) {
		writeError(w, http.StatusForbidden, "forbidden", "invalid app id")
		return
	}
	subdir := r.URL.Query().Get("subdir")
	target := bundle
	if subdir != "" {
		resolved, ok := withinDir(bundle, filepath.Join(bundle, subdir))
		if !ok {
			writeError(w, http.StatusForbidden, "forbidden", "subdir escapes bundle")
			return
		}
		target = resolved
	}
	entries, err := listDir(target)
	if err != nil {
		writeError(w, http.StatusNotFound, "files_failed", "directory not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"app_id":  appID,
		"subdir":  subdir,
		"entries": entries,
	})
}

func (d *Daemon) serveAsset(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	rest := chi.URLParam(r, "*")
	if rest == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "asset path required")
		return
	}
	if !d.appVisibleGate(w, r, appID) {
		return
	}
	bundle, ok := withinDir(d.cfg.Apps.Root, filepath.Join(d.cfg.Apps.Root, appID))
	if !ok || bundle == filepath.Clean(d.cfg.Apps.Root) {
		writeError(w, http.StatusForbidden, "forbidden", "invalid app id")
		return
	}
	assetsRoot := filepath.Join(bundle, "assets")
	target, ok := withinDir(assetsRoot, filepath.Join(assetsRoot, rest))
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "asset path escapes assets dir")
		return
	}
	serveBundleFile(w, r, assetsRoot, target, false)
}

func (d *Daemon) serveAppWeb(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	app, err := d.appMgr.GetApp(r.Context(), appID)
	if err != nil || app == nil {
		writeError(w, appMgrErrStatus(err), "web_failed", "app not found")
		return
	}
	if d.isolatesAgents() && !d.appVisible(r.Context(), app, userIDOf(r.Context())) {
		writeError(w, http.StatusNotFound, "app_not_found", "app \""+appID+"\" is not installed or not enabled")
		return
	}
	bundle, ok := withinDir(d.cfg.Apps.Root, filepath.Join(d.cfg.Apps.Root, appID))
	if !ok || bundle == filepath.Clean(d.cfg.Apps.Root) {
		writeError(w, http.StatusForbidden, "forbidden", "invalid app id")
		return
	}
	root := filepath.Join(bundle, "web", "dist")
	rest := strings.TrimPrefix(filepath.Clean("/"+chi.URLParam(r, "*")), "/")
	if rest == "" || rest == "." {
		rest = "index.html"
	}
	target, ok := withinDir(root, filepath.Join(root, rest))
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "path escapes web dir")
		return
	}
	if fi, err := os.Stat(target); err != nil || fi.IsDir() {
		target = filepath.Join(root, "index.html")
	}
	w.Header().Set("Content-Security-Policy", "sandbox allow-scripts; default-src 'self' 'unsafe-inline' data: blob:")
	serveBundleFile(w, r, root, target, true)
}

func (d *Daemon) getIndex(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	if !d.appVisibleGate(w, r, appID) {
		return
	}
	def, err := d.appMgr.GetManifest(r.Context(), appID)
	if err != nil {
		writeError(w, appMgrErrStatus(err), "index_failed", err.Error())
		return
	}
	raw, _ := json.Marshal(d.manifestFor(r, appID, def))
	var view map[string]any
	_ = json.Unmarshal(raw, &view)
	writeJSON(w, http.StatusOK, map[string]any{"app_id": appID, "agents": view["agents"], "tools": view["tools"], "runtime": view["runtime"]})
}

func appMgrErrStatus(err error) int {
	switch {
	case errors.Is(err, appmgr.ErrAppNotFound):
		return http.StatusNotFound
	case errors.Is(err, appmgr.ErrAppDisabled),
		errors.Is(err, appmgr.ErrAppForbidden),
		errors.Is(err, appmgr.ErrBYOKLocked):
		return http.StatusForbidden
	case errors.Is(err, appmgr.ErrAppConflict),
		errors.Is(err, appmgr.ErrIncompatible):
		return http.StatusConflict
	case errors.Is(err, appmgr.ErrSourceMissingYAML),
		errors.Is(err, appmgr.ErrAppIDMismatch),
		errors.Is(err, appmgr.ErrBadSource),
		errors.Is(err, appmgr.ErrCompileFailed):
		return http.StatusBadRequest
	case errors.Is(err, appmgr.ErrArchiveTooBig),
		errors.Is(err, appmgr.ErrArchiveTraversal):
		return http.StatusUnprocessableEntity
	case errors.Is(err, appmgr.ErrHubFetch):
		return http.StatusBadGateway
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

func bearerToken(r *http.Request) string { return apihttp.BearerToken(r) }

func serveBundleFile(w http.ResponseWriter, r *http.Request, bundle, path string, allowInlineHTML bool) {
	abs, ok := withinDir(bundle, path)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "path escapes bundle")
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	ext := filepath.Ext(abs)
	ct := mime.TypeByExtension(ext)
	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if isSVGContent(ct, ext) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	} else if !allowInlineHTML && isActiveWebContent(ct, ext) {
		w.Header().Set("Content-Disposition", formatContentDisposition("attachment", filepath.Base(abs)))
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	}
	http.ServeFile(w, r, abs)
}

func listDir(dir string) ([]map[string]any, error) {
	entries, err := osReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		row := map[string]any{
			"name":   e.Name(),
			"is_dir": e.IsDir(),
		}
		if info, err := e.Info(); err == nil {
			row["size"] = strconv.FormatInt(info.Size(), 10)
		}
		out = append(out, row)
	}
	return out, nil
}
