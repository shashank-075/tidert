package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/mode"
	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	"github.com/tidert/tidert/runtime/internal/application/usersnippets"
	"github.com/tidert/tidert/runtime/internal/infrastructure/functions"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

func (d *Daemon) v1ResolveAgent(w http.ResponseWriter, r *http.Request) (string, v1Agent, bool) {
	id := chi.URLParam(r, "agent")
	if !v1AgentRe.MatchString(id) {
		v1Invalid(w, r, "agent", "an agent id")
		return "", v1Agent{}, false
	}
	list, fail := d.v1Agents(r, false)
	if fail != nil {
		v1Relay(w, r, *fail)
		return "", v1Agent{}, false
	}
	for _, a := range list {
		if a.ID == id {
			return id, a, true
		}
	}
	v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "agent_not_found", Message: "no agent with this id for this key"})
	return "", v1Agent{}, false
}

func (d *Daemon) v1BuildAgentInterface(ctx context.Context, appID string) map[string]any {
	if d.appMgr == nil {
		return nil
	}
	def, err := d.appMgr.GetManifest(ctx, appID)
	if err != nil || def == nil {
		return nil
	}
	out := map[string]any{}
	greeting := ""
	if def.UI != nil && def.UI.Greeting != "" {
		greeting = def.UI.Greeting
	} else if def.App.Identity != nil && def.App.Identity.Greeting != "" {
		greeting = def.App.Identity.Greeting
	}
	if greeting != "" {
		out["greeting"] = greeting
	}

	var prompts []schema.QuickPrompt
	if def.UI != nil && len(def.UI.QuickPrompts) > 0 {
		prompts = def.UI.QuickPrompts
	} else if len(def.App.QuickPrompts) > 0 {
		prompts = def.App.QuickPrompts
	}
	if len(prompts) > 0 {
		qp := make([]map[string]any, 0, len(prompts))
		for _, p := range prompts {
			row := map[string]any{"label": p.Label, "message": p.Message}
			if p.Icon != "" {
				row["icon"] = p.Icon
			}
			qp = append(qp, row)
		}
		out["quick_prompts"] = qp
	} else {
		out["quick_prompts"] = []map[string]any{}
	}

	if def.UI != nil && len(def.UI.SlashCommands) > 0 {
		sc := make([]map[string]any, 0, len(def.UI.SlashCommands))
		for _, c := range def.UI.SlashCommands {
			row := map[string]any{"command": c.Command}
			if c.Description != "" {
				row["description"] = c.Description
			}
			if c.Template != "" {
				row["template"] = c.Template
			}
			sc = append(sc, row)
		}
		out["slash_commands"] = sc
	} else {
		out["slash_commands"] = []map[string]any{}
	}

	if def.UI != nil && len(def.UI.ClientTools) > 0 {
		ct := make([]map[string]any, 0, len(def.UI.ClientTools))
		for _, t := range def.UI.ClientTools {
			timeout := t.Timeout
			if timeout <= 0 && !t.Display {
				timeout = 60
			}
			row := map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"display":     t.Display,
			}
			if !t.Display {
				row["timeout"] = timeout
			}
			if len(t.Parameters) > 0 {
				row["parameters"] = t.Parameters
			}
			ct = append(ct, row)
		}
		out["client_tools"] = ct
	} else {
		out["client_tools"] = []map[string]any{}
	}

	cats := make([]string, 0, len(def.App.Attachments))
	for _, cat := range def.App.Attachments {
		cats = append(cats, string(cat))
	}
	attEnabled := len(cats) > 0
	if def.UI != nil && def.UI.Features != nil {
		if v, has := def.UI.Features["attachments"]; has && !v {
			attEnabled = false
		}
	}
	out["attachments"] = map[string]any{
		"enabled":        attEnabled,
		"categories":     cats,
		"max_file_bytes": v1FileMaxBytes,
		"max_files":      v1MaxAttachments,
	}

	var modelsList []map[string]any
	seenModels := map[string]bool{}
	for idx, ag := range def.Agents {
		if ag.Brain.Model != "" && !seenModels[ag.Brain.Model] {
			seenModels[ag.Brain.Model] = true
			modelsList = append(modelsList, map[string]any{
				"id":      ag.Brain.Model,
				"default": idx == 0,
			})
		}
		for _, extra := range ag.Brain.Models {
			if extra != "" && !seenModels[extra] {
				seenModels[extra] = true
				modelsList = append(modelsList, map[string]any{
					"id":      extra,
					"default": false,
				})
			}
		}
	}
	if modelsList == nil {
		modelsList = []map[string]any{}
	}
	out["models"] = modelsList

	workdirMode := "auto"
	if def.Runtime != nil {
		if def.Runtime.WorkdirMode != "" {
			workdirMode = string(def.Runtime.WorkdirMode)
		} else if def.Runtime.Mode == "one_shot" {
			workdirMode = "none"
		}
	}
	out["workdir_mode"] = workdirMode

	var modesList []map[string]any
	order, defaultMode := v1ManifestModes(def)
	for _, id := range order {
		md, ok := def.Runtime.Modes[id]
		if !ok {
			continue
		}
		row := map[string]any{
			"id":      id,
			"default": id == defaultMode,
		}
		if md.Label != "" {
			row["label"] = md.Label
		}
		if md.Description != "" {
			row["description"] = md.Description
		}
		if md.Icon != "" {
			row["icon"] = md.Icon
		}
		if md.Accent != "" {
			row["accent"] = md.Accent
		}
		if len(md.I18n) > 0 {
			row["i18n"] = md.I18n
		}
		modesList = append(modesList, row)
	}
	if defaultMode != "" {
		out["default_mode"] = defaultMode
	}
	if modesList == nil {
		modesList = []map[string]any{}
	}
	out["modes"] = modesList

	showWork := !d.appHidesWork(appID)
	thinkingVisible := false
	if def.UI != nil && def.UI.Thinking != nil && def.UI.Thinking.Visible != nil {
		thinkingVisible = *def.UI.Thinking.Visible
	}
	hasWorkspace := workdirMode != "none"
	userSkills, _ := d.appDevSkills(ctx, appID)
	hasVoice := def.Voice != nil
	hasSubagents := len(def.Agents) > 1
	if !hasSubagents && def.Tools != nil && def.Tools.Modules != nil {
		_, hasSubagents = def.Tools.Modules["agent_spawn"]
	}

	var requiredConnectors []string
	for serverID, sc := range d.mcpServers(appID) {
		if sc.Auth.PerUser() {
			requiredConnectors = append(requiredConnectors, serverID)
		}
	}
	sort.Strings(requiredConnectors)

	features := map[string]any{
		"show_work":             showWork,
		"thinking":              thinkingVisible && showWork,
		"subagents":             hasSubagents,
		"workspace":             hasWorkspace,
		"user_skills":           userSkills,
		"voice":                 hasVoice,
		"one_shot":              def.Runtime != nil && def.Runtime.Mode == "one_shot",
		"agent_can_switch_mode": def.Runtime != nil && len(def.Runtime.Modes) > 0 && def.Runtime.AgentCanSwitchMode,
		"connectors_required":   nonNil(requiredConnectors),
	}
	if def.UI != nil && len(def.UI.Theme) > 0 {
		out["theme"] = def.UI.Theme
	} else if len(def.App.Theme) > 0 {
		out["theme"] = def.App.Theme
	}
	out["features"] = features
	return out
}

func v1ManifestModes(def *schema.AppDefinition) ([]string, string) {
	if def == nil || def.Runtime == nil || len(def.Runtime.Modes) == 0 {
		return nil, ""
	}
	order := make([]string, 0, len(def.Runtime.Modes))
	seen := map[string]bool{}
	for _, id := range def.Runtime.ModesOrder {
		if _, ok := def.Runtime.Modes[id]; ok && !seen[id] {
			seen[id] = true
			order = append(order, id)
		}
	}
	var extra []string
	for id := range def.Runtime.Modes {
		if !seen[id] {
			extra = append(extra, id)
		}
	}
	sort.Strings(extra)
	order = append(order, extra...)
	return order, mode.DefaultModeID(def.Runtime.Modes, order, def.Runtime.DefaultMode)
}

func (d *Daemon) v1DefaultAgentMode(ctx context.Context, appID string) string {
	if d.appMgr == nil {
		return ""
	}
	def, err := d.appMgr.GetManifest(ctx, appID)
	if err != nil || def == nil {
		return ""
	}
	_, dm := v1ManifestModes(def)
	return dm
}

func (d *Daemon) v1ValidateAgentMode(w http.ResponseWriter, r *http.Request, appID, modeID string) bool {
	if modeID == "" || d.appMgr == nil {
		return true
	}
	def, err := d.appMgr.GetManifest(r.Context(), appID)
	if err != nil || def == nil {
		return true
	}
	if def.Runtime == nil || len(def.Runtime.Modes) == 0 {
		v1Invalid(w, r, "mode", "this agent does not declare modes")
		return false
	}
	if _, ok := def.Runtime.Modes[modeID]; !ok {
		order, _ := v1ManifestModes(def)
		v1Invalid(w, r, "mode", "must be one of the modes declared by this agent: "+strings.Join(order, ", "))
		return false
	}
	return true
}

func (d *Daemon) v1AgentIcon(w http.ResponseWriter, r *http.Request) {
	appID, _, ok := d.v1ResolveAgent(w, r)
	if !ok {
		return
	}
	x := d.v1Call(r, http.MethodGet, "/api/apps/"+url.PathEscape(appID)+"/icon", nil, nil)
	if x.Status != http.StatusOK {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "icon_not_found", Message: "this agent has no icon"})
		return
	}
	ct := http.DetectContentType(x.Body)
	if strings.Contains(string(x.Body[:min(len(x.Body), 256)]), "<svg") {
		ct = "image/svg+xml"
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'")
	h.Set("Cache-Control", "private, max-age=300")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(x.Body)
}

func (d *Daemon) v1AgentDocs(w http.ResponseWriter, r *http.Request) {
	appID, _, ok := d.v1ResolveAgent(w, r)
	if !ok {
		return
	}
	def, err := d.appMgr.GetManifest(r.Context(), appID)
	if err != nil || def == nil || def.Docs == nil || len(def.Docs.Pages) == 0 {
		v1OK(w, http.StatusOK, map[string]any{"data": []map[string]string{}, "default_page": "", "next_cursor": nil})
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
		row := map[string]string{"id": p.ID, "title": title}
		if p.Section != "" {
			row["section"] = p.Section
		}
		pages = append(pages, row)
	}
	v1OK(w, http.StatusOK, map[string]any{"data": pages, "default_page": defaultDocsPageID(def.Docs), "next_cursor": nil})
}

func (d *Daemon) v1AgentDocsPage(w http.ResponseWriter, r *http.Request) {
	appID, _, ok := d.v1ResolveAgent(w, r)
	if !ok {
		return
	}
	pageID := chi.URLParam(r, "page")
	def, err := d.appMgr.GetManifest(r.Context(), appID)
	if err != nil || def == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "page_not_found", Message: "no documentation page with this id"})
		return
	}
	page, found := findDocsPage(def.Docs, pageID)
	if !found || d.cfg == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "page_not_found", Message: "no documentation page with this id"})
		return
	}
	bundle := filepath.Join(d.cfg.Apps.Root, appID)
	abs, err := resolveDocsMarkdownPath(bundle, page.Path)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "page_not_found", Message: "no documentation page with this id"})
		return
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "page_not_found", Message: "no documentation page with this id"})
		return
	}
	title := page.Title
	if title == "" {
		title = page.ID
	}
	v1OK(w, http.StatusOK, map[string]any{"id": page.ID, "title": title, "markdown": string(data)})
}

func (d *Daemon) v1InvokeAgent(w http.ResponseWriter, r *http.Request) {
	if !v1NeedUser(w, r) || d.v1RefuseRestarting(w, r) {
		return
	}
	appID, _, ok := d.v1ResolveAgent(w, r)
	if !ok {
		return
	}
	var req struct {
		Input          string  `json:"input"`
		TimeoutSeconds float64 `json:"timeout_seconds"`
	}
	if !v1Decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Input) == "" {
		v1Invalid(w, r, "input", "required")
		return
	}
	if len(req.Input) > v1MaxContent {
		v1Invalid(w, r, "input", "at most 100000 characters")
		return
	}
	if req.TimeoutSeconds < 0 || req.TimeoutSeconds > 300 {
		v1Invalid(w, r, "timeout_seconds", "0 to 300 seconds")
		return
	}
	if !d.v1InvokeAllowed(w, r, appID) {
		return
	}
	if d.oneShot == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "one-shot invocation is not ready", RetryAfter: 5})
		return
	}
	timeout := time.Duration(req.TimeoutSeconds * float64(time.Second))
	eff := timeout
	if eff <= 0 {
		eff = harness.DefaultOneShotTimeout
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(eff + 10*time.Second))
	start := time.Now()
	caller := v1Caller(v1PrincipalOf(r.Context()))
	res, err := d.oneShot.InvokeOneShot(r.Context(), harness.OneShotInvokeRequest{
		TargetAppID: appID,
		UserID:      caller,
		UserJWT:     d.resolveGatewayJWT(r),
		Input:       req.Input,
		Timeout:     timeout,
	})
	if err != nil {
		switch {
		case errors.Is(err, harness.ErrOneShotAppNotFound):
			v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "agent_not_found", Message: "no agent with this id for this key"})
		case errors.Is(err, harness.ErrOneShotNotOneShotMode):
			v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "not_one_shot", Message: "this agent uses conversations; open one with POST /v1/conversations"})
		case errors.Is(err, context.DeadlineExceeded):
			v1Fail(w, r, v1Problem{Status: http.StatusGatewayTimeout, Code: "timeout", Message: "The agent did not finish within the timeout.", Retryable: true})
		default:
			v1Fail(w, r, v1Problem{Status: http.StatusBadGateway, Code: "invoke_failed", Message: "The agent could not finish. Retry later.", Retryable: true})
		}
		return
	}
	var output any = res.Content
	if res.JSON != nil {
		output = res.JSON
	}
	v1OK(w, http.StatusOK, map[string]any{
		"agent":       appID,
		"output":      output,
		"duration_ms": time.Since(start).Milliseconds(),
	})
}

func (d *Daemon) v1CallAgentFunction(w http.ResponseWriter, r *http.Request) {
	if !v1NeedUser(w, r) {
		return
	}
	appID, _, ok := d.v1ResolveAgent(w, r)
	if !ok {
		return
	}
	fnName := chi.URLParam(r, "function")
	if fnName == "" || len(fnName) > 128 || strings.Contains(fnName, "/") {
		v1Invalid(w, r, "function", "a function name")
		return
	}
	if d.functions == nil || d.appMgr == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "agent functions are not available on this server"})
		return
	}
	app, err := d.appMgr.Get(r.Context(), appID)
	if err != nil || app == nil || app.Meta == nil || app.BundleDir == "" {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "function_not_found", Message: "no screen function with this name on this agent"})
		return
	}
	spec, found := d.functions.spec(r.Context(), app.Meta.AppID, app.BundleDir, fnName)
	if !found || !spec.Screen {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "function_not_found", Message: "no screen function with this name on this agent"})
		return
	}
	var args map[string]any
	if requestHasBody(r) && !v1Decode(w, r, &args) {
		return
	}
	caller := v1Caller(v1PrincipalOf(r.Context()))
	call := functions.Call{AppID: app.Meta.AppID, UserID: caller, Profile: d.endUserProfile(r.Context(), caller)}
	if app.Meta.OwnerUserID != "" {
		call.Secrets = d.ensureSecretStore().values(app.Meta.OwnerUserID, app.Meta.AppID)
	}
	res := d.functions.run(r.Context(), d, app.Meta.AppID, app.BundleDir, fnName, args, call, spec.Timeout)
	if res.Error != "" {
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "function_error", Message: res.Error})
		return
	}
	v1OK(w, http.StatusOK, map[string]any{"output": res.Output})
}

func (d *Daemon) v1ListSnippets(w http.ResponseWriter, r *http.Request) {
	if !v1NeedUser(w, r) {
		return
	}
	appID, _, ok := d.v1ResolveAgent(w, r)
	if !ok {
		return
	}
	if d.userSnippets == nil {
		v1OK(w, http.StatusOK, map[string]any{"data": []any{}, "next_cursor": nil})
		return
	}
	caller := v1Caller(v1PrincipalOf(r.Context()))
	items, err := d.userSnippets.List(r.Context(), caller, appID)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	v1OK(w, http.StatusOK, map[string]any{"data": nonNil(items), "next_cursor": nil})
}

func (d *Daemon) v1PutSnippet(w http.ResponseWriter, r *http.Request) {
	if !v1NeedUser(w, r) {
		return
	}
	appID, _, ok := d.v1ResolveAgent(w, r)
	if !ok {
		return
	}
	if d.userSnippets == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "snippets are not available on this server"})
		return
	}
	snippetID := chi.URLParam(r, "snippet")
	var req struct {
		Title string   `json:"title"`
		Body  string   `json:"body"`
		Emoji string   `json:"emoji"`
		Tags  []string `json:"tags"`
	}
	if !v1Decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Title) == "" {
		v1Invalid(w, r, "title", "required")
		return
	}
	if strings.TrimSpace(req.Body) == "" {
		v1Invalid(w, r, "body", "required")
		return
	}
	caller := v1Caller(v1PrincipalOf(r.Context()))
	sn, err := d.userSnippets.Update(r.Context(), caller, appID, snippetID, &req.Title, &req.Body, &req.Emoji, &req.Tags)
	if errors.Is(err, usersnippets.ErrNotFound) {
		named := usersnippets.NamedID(caller, appID, snippetID)
		sn, err = d.userSnippets.Update(r.Context(), caller, appID, named, &req.Title, &req.Body, &req.Emoji, &req.Tags)
		if errors.Is(err, usersnippets.ErrNotFound) {
			created, cerr := d.userSnippets.CreateWithID(r.Context(), named, caller, appID, req.Title, req.Body, req.Emoji, req.Tags)
			if cerr != nil {
				v1SnippetFail(w, r, cerr)
				return
			}
			v1OK(w, http.StatusCreated, created)
			return
		}
	}
	if err != nil {
		v1SnippetFail(w, r, err)
		return
	}
	v1OK(w, http.StatusOK, sn)
}

func v1SnippetFail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, usersnippets.ErrInvalidInput) {
		v1Invalid(w, r, "snippet", strings.TrimPrefix(err.Error(), "usersnippets: invalid input: "))
		return
	}
	v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
}

func (d *Daemon) v1DeleteSnippet(w http.ResponseWriter, r *http.Request) {
	if !v1NeedUser(w, r) {
		return
	}
	appID, _, ok := d.v1ResolveAgent(w, r)
	if !ok {
		return
	}
	if d.userSnippets == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "snippet_not_found", Message: "no snippet with this id"})
		return
	}
	snippetID := chi.URLParam(r, "snippet")
	caller := v1Caller(v1PrincipalOf(r.Context()))
	err := d.userSnippets.Delete(r.Context(), caller, appID, snippetID)
	if errors.Is(err, usersnippets.ErrNotFound) {
		err = d.userSnippets.Delete(r.Context(), caller, appID, usersnippets.NamedID(caller, appID, snippetID))
	}
	if err != nil {
		if errors.Is(err, usersnippets.ErrNotFound) {
			v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "snippet_not_found", Message: "no snippet with this id"})
			return
		}
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	v1OK(w, http.StatusOK, map[string]any{"id": snippetID, "deleted": true})
}

func (d *Daemon) v1ListConnectors(w http.ResponseWriter, r *http.Request) {
	if !v1NeedUser(w, r) {
		return
	}
	appID, _, ok := d.v1ResolveAgent(w, r)
	if !ok {
		return
	}
	caller := v1Caller(v1PrincipalOf(r.Context()))
	var items []map[string]any
	for serverID, sc := range d.mcpServers(appID) {
		if !sc.Auth.PerUser() {
			continue
		}
		status := "disconnected"
		provider := serverID
		if d.mcpOAuth != nil {
			provider = d.mcpOAuth.ProviderKeyResolved(r.Context(), sc.Auth, appID, serverID)
			if d.mcpOAuth.HasValidToken(r.Context(), caller, provider) {
				status = "connected"
			}
		}
		mode := "oauth2"
		if sc.Auth.Type == schema.MCPAuthHostToken {
			mode = "token_deposit"
		}
		items = append(items, map[string]any{
			"id":       serverID,
			"kind":     "mcp",
			"provider": provider,
			"mode":     mode,
			"required": true,
			"status":   status,
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i]["id"].(string) < items[j]["id"].(string) })
	v1OK(w, http.StatusOK, map[string]any{"data": nonNil(items), "next_cursor": nil})
}

func (d *Daemon) v1ConnectConnector(w http.ResponseWriter, r *http.Request) {
	if !v1NeedUser(w, r) {
		return
	}
	appID, _, ok := d.v1ResolveAgent(w, r)
	if !ok {
		return
	}
	connectorID := chi.URLParam(r, "connector")
	if d.mcpOAuth == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "oauth_unavailable", Message: "connector authentication is not configured on this server"})
		return
	}
	cfg, found := d.mcpServerAuth(appID, connectorID)
	if !found {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "connector_not_found", Message: "no user connector with this id on this agent"})
		return
	}
	var req struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresAt    int64  `json:"expires_at"`
		ExpiresIn    int64  `json:"expires_in"`
		Scope        string `json:"scope"`
		ReturnURL    string `json:"return_url"`
	}
	if requestHasBody(r) && !v1Decode(w, r, &req) {
		return
	}
	principal := v1PrincipalOf(r.Context())
	caller := v1Caller(principal)
	if req.ReturnURL != "" && !d.v1ReturnURLAllowed(principal, req.ReturnURL) {
		v1Invalid(w, r, "return_url", "an absolute http or https URL on this machine (localhost, 127.0.0.1, [::1]) or on one of the project's origins")
		return
	}
	if strings.TrimSpace(req.AccessToken) != "" {
		tok := &mcpoauth.Token{
			AccessToken:  req.AccessToken,
			RefreshToken: req.RefreshToken,
			TokenType:    req.TokenType,
			ExpiresAt:    req.ExpiresAt,
			Scope:        req.Scope,
		}
		if tok.ExpiresAt == 0 && req.ExpiresIn > 0 {
			tok.ExpiresAt = time.Now().UTC().Unix() + req.ExpiresIn
		}
		provider := d.mcpOAuth.ProviderKeyResolved(r.Context(), cfg, appID, connectorID)
		if err := d.mcpOAuth.SetManual(r.Context(), caller, provider, tok); err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
			return
		}
		if d.mcpCatalog != nil {
			d.mcpCatalog.invalidate(appID)
		}
		v1OK(w, http.StatusOK, map[string]any{"id": connectorID, "status": "connected"})
		return
	}
	if cfg.Type == schema.MCPAuthHostToken {
		v1Invalid(w, r, "access_token", "this connector requires an access_token deposited by your server")
		return
	}
	authURL, state, err := d.mcpOAuth.AuthorizeReturning(r.Context(), cfg, caller, appID, connectorID, req.ReturnURL)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusBadGateway, Code: "authorize_failed", Message: "The sign-in could not be started with the service. Retry later."})
		return
	}
	d.setMCPOAuthCookie(w, r, state)
	v1OK(w, http.StatusOK, map[string]any{
		"id":            connectorID,
		"status":        "pending",
		"authorize_url": authURL,
		"state":         state,
		"expires_in":    600,
	})
}

func (d *Daemon) v1DisconnectConnector(w http.ResponseWriter, r *http.Request) {
	if !v1NeedUser(w, r) {
		return
	}
	appID, _, ok := d.v1ResolveAgent(w, r)
	if !ok {
		return
	}
	connectorID := chi.URLParam(r, "connector")
	if d.mcpOAuth == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "oauth_unavailable", Message: "connector authentication is not configured on this server"})
		return
	}
	cfg, found := d.mcpServerAuth(appID, connectorID)
	if !found {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "connector_not_found", Message: "no user connector with this id on this agent"})
		return
	}
	caller := v1Caller(v1PrincipalOf(r.Context()))
	if err := d.mcpOAuth.Revoke(r.Context(), cfg, caller, appID, connectorID); err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	if d.mcpCatalog != nil {
		d.mcpCatalog.invalidate(appID)
	}
	v1OK(w, http.StatusOK, map[string]any{"id": connectorID, "status": "disconnected", "deleted": true})
}

// v1InvokeAllowed applies to a one-shot invocation the checks a message goes
// through: an account may only run an agent it can see, and a project's user
// spends a message of their plan, refused once it is used up.
func (d *Daemon) v1InvokeAllowed(w http.ResponseWriter, r *http.Request, appID string) bool {
	p := v1PrincipalOf(r.Context())
	if p == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "invalid, expired or revoked key"})
		return false
	}
	if p.Kind == v1Account && d.appMgr != nil {
		app, err := d.appMgr.GetApp(r.Context(), appID)
		if err != nil || !d.appRunnable(r.Context(), app, p.Account) {
			v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "agent_not_found", Message: "no agent with this id for this key"})
			return false
		}
	}
	if p.Kind == v1Project && p.Project != nil && p.User != nil && d.gdb != nil {
		b, err := publicapi.New(d.gdb).Consume(r.Context(), p.Project, p.User, publicapi.CounterMessages, 1, time.Now())
		if err != nil {
			slog.Warn("plans: an invocation could not be counted", "project", p.Project.ID, "err", err)
		}
		if b != nil {
			rec := httptest.NewRecorder()
			writeQuotaReached(rec, b)
			v1Relay(w, r, v1Reply{Status: rec.Code, Body: rec.Body.Bytes()})
			return false
		}
	}
	return true
}
