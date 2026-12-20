package server

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/infrastructure/mcpservers"
	"github.com/tidert/tidert/runtime/internal/infrastructure/modules/mcp"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
)

const managedMCPAppID = "@mcp-managed"

func (d *Daemon) managedReady(w http.ResponseWriter) bool {
	if !d.mcpModuleAllowed(w) {
		return false
	}
	if d.managedMCP == nil {
		writeError(w, http.StatusServiceUnavailable, "mcp_servers_unavailable", "managed MCP servers are not configured on this daemon")
		return false
	}
	return true
}

func (d *Daemon) mcpModuleAllowed(w http.ResponseWriter) bool {
	if d.cfg != nil {
		if slices.Contains(d.cfg.Modules.Disabled, "mcp") || (len(d.cfg.Modules.Enabled) > 0 && !slices.Contains(d.cfg.Modules.Enabled, "mcp")) {
			writeError(w, http.StatusForbidden, "module_disabled", "mcp module is disabled on this daemon")
			return false
		}
	}
	return true
}

func isStdioMCP(transport, command, rawURL string) bool {
	if strings.TrimSpace(command) != "" {
		return true
	}
	t := strings.ToLower(strings.TrimSpace(transport))
	if t == "stdio" {
		return true
	}
	return t == "" && strings.TrimSpace(rawURL) == ""
}

func (d *Daemon) mcpStdioAllowed(w http.ResponseWriter, r *http.Request) bool {
	if !d.mayActOnHost(r.Context()) {
		writeError(w, http.StatusForbidden, "forbidden", "stdio MCP servers require host administrator access")
		return false
	}
	if d.cfg != nil {
		if slices.Contains(d.cfg.Modules.Disabled, "bash") || (len(d.cfg.Modules.Enabled) > 0 && !slices.Contains(d.cfg.Modules.Enabled, "bash")) {
			writeError(w, http.StatusForbidden, "module_disabled", "host command execution is disabled on this daemon")
			return false
		}
	}
	return true
}

type mcpInstallReq struct {
	ServerID    string            `json:"server_id"`
	DisplayName string            `json:"display_name"`
	Transport   string            `json:"transport"`
	Command     string            `json:"command"`
	Args        []string          `json:"args"`
	URL         string            `json:"url"`
	Env         map[string]string `json:"env"`
	Credentials map[string]string `json:"credentials"`
	Secrets     map[string]string `json:"secrets"`
	AuthType    string            `json:"auth_type"`
}

func (d *Daemon) mcpInstallServer(w http.ResponseWriter, r *http.Request) {
	if !d.managedReady(w) {
		return
	}
	var req mcpInstallReq
	if err := readJSONLenient(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if strings.TrimSpace(req.ServerID) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "server_id is required")
		return
	}
	userID := userIDOf(r.Context())

	if req.Command == "" && req.URL == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "command or url is required")
		return
	}
	if isStdioMCP(req.Transport, req.Command, req.URL) && !d.mcpStdioAllowed(w, r) {
		return
	}
	spec := mcpservers.Spec{
		ServerID: req.ServerID, DisplayName: req.DisplayName, Source: "custom",
		Transport: req.Transport, Command: req.Command, Args: req.Args, URL: req.URL,
		Env: req.Env, Secrets: mergeStrMaps(req.Credentials, req.Secrets), AuthType: req.AuthType,
	}

	server, err := d.managedMCP.Install(r.Context(), userID, spec)
	if err != nil {
		d.writeManagedErr(w, err)
		return
	}
	resp := map[string]any{"server": server, "requires_connect": server.AuthType == "oauth2"}
	if server.AuthType == "oauth2" {
		resp["connect_url"] = "/api/mcp/servers/" + server.ServerID + "/connect"
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (d *Daemon) mcpListServers(w http.ResponseWriter, r *http.Request) {
	if !d.managedReady(w) {
		return
	}
	servers, err := d.managedMCP.List(r.Context(), userIDOf(r.Context()))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": servers, "count": len(servers)})
}

func (d *Daemon) mcpGetServer(w http.ResponseWriter, r *http.Request) {
	if !d.managedReady(w) {
		return
	}
	server, found, err := d.managedMCP.Get(r.Context(), userIDOf(r.Context()), chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "get_failed", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "no managed server "+chi.URLParam(r, "id"))
		return
	}
	writeJSON(w, http.StatusOK, server)
}

type mcpUpdateReq struct {
	DisplayName *string            `json:"display_name"`
	Transport   *string            `json:"transport"`
	Command     *string            `json:"command"`
	Args        *[]string          `json:"args"`
	URL         *string            `json:"url"`
	Env         *map[string]string `json:"env"`
	Secrets     *map[string]string `json:"secrets"`
	AuthType    *string            `json:"auth_type"`
}

func (d *Daemon) mcpUpdateServer(w http.ResponseWriter, r *http.Request) {
	if !d.managedReady(w) {
		return
	}
	var req mcpUpdateReq
	if err := readJSONLenient(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	var nextTransport, nextCmd, nextURL string
	if req.Transport != nil {
		nextTransport = *req.Transport
	}
	if req.Command != nil {
		nextCmd = *req.Command
	}
	if req.URL != nil {
		nextURL = *req.URL
	}
	if (req.Command != nil || req.Transport != nil) && isStdioMCP(nextTransport, nextCmd, nextURL) && !d.mcpStdioAllowed(w, r) {
		return
	}
	patch := mcpservers.Patch{
		DisplayName: req.DisplayName, Transport: req.Transport, Command: req.Command,
		Args: req.Args, URL: req.URL, Env: req.Env, Secrets: req.Secrets, AuthType: req.AuthType,
	}
	server, err := d.managedMCP.Update(r.Context(), userIDOf(r.Context()), chi.URLParam(r, "id"), patch)
	if err != nil {
		d.writeManagedErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, server)
}

func (d *Daemon) mcpDeleteServer(w http.ResponseWriter, r *http.Request) {
	if !d.managedReady(w) {
		return
	}
	if err := d.managedMCP.Delete(r.Context(), userIDOf(r.Context()), chi.URLParam(r, "id")); err != nil {
		d.writeManagedErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (d *Daemon) mcpTestServer(w http.ResponseWriter, r *http.Request) {
	if !d.managedReady(w) {
		return
	}
	view, secrets, found, err := d.managedMCP.Reveal(r.Context(), userIDOf(r.Context()), chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "reveal_failed", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "no managed server "+chi.URLParam(r, "id"))
		return
	}
	probe := mcp.ProbeInput{
		Transport: view.Transport,
		Command:   view.Command,
		Args:      view.Args,
		URL:       view.URL,
		Env:       view.Env,
	}
	if view.Transport == "stdio" || view.Transport == "" || strings.TrimSpace(view.Command) != "" {
		if !d.mcpStdioAllowed(w, r) {
			return
		}
		probe.Env = mergeStrMaps(view.Env, secrets)
	} else {
		probe.Headers = secrets
		if view.AuthType == "oauth2" {
			probe.Headers = mergeStrMaps(secrets, d.managedOAuthHeaders(r.Context(), userIDOf(r.Context()), view.URL))
		}
	}
	result := mcp.ProbeConfig(r.Context(), probe)
	status := http.StatusOK
	if !result.OK {
		status = http.StatusBadGateway
	}
	writeJSON(w, status, result)
}

type mcpProbeDraft struct {
	Transport string            `json:"transport"`
	Command   string            `json:"command"`
	Args      []string          `json:"args"`
	Env       map[string]string `json:"env"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	Timeout   float64           `json:"timeout"`
}

// resolveProbeInput normalizes+validates an unsaved server draft shared by
// mcpProbe and mcpProbeCall. Returns ok=false after writing the error itself.
func resolveProbeInput(w http.ResponseWriter, req mcpProbeDraft) (mcp.ProbeInput, bool) {
	transport := strings.TrimSpace(req.Transport)
	if transport == "" {
		if strings.TrimSpace(req.URL) != "" {
			transport = "streamable_http"
		} else {
			transport = "stdio"
		}
	}
	// Accept UI aliases.
	switch transport {
	case "streamable-http", "http":
		transport = "streamable_http"
	}
	if transport == "stdio" && strings.TrimSpace(req.Command) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "stdio probe requires command")
		return mcp.ProbeInput{}, false
	}
	if (transport == "sse" || transport == "streamable_http") && strings.TrimSpace(req.URL) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "http probe requires url")
		return mcp.ProbeInput{}, false
	}
	probe := mcp.ProbeInput{
		Transport: transport,
		Command:   strings.TrimSpace(req.Command),
		Args:      req.Args,
		Env:       req.Env,
		URL:       strings.TrimSpace(req.URL),
		Headers:   req.Headers,
	}
	if req.Timeout > 0 {
		probe.Timeout = time.Duration(req.Timeout * float64(time.Second))
	}
	return probe, true
}

// mcpProbe dials an ephemeral MCP config (builder probe-before-add).
// Does not touch the managed user store — body is the full transport draft.
func (d *Daemon) mcpProbe(w http.ResponseWriter, r *http.Request) {
	if !d.mcpModuleAllowed(w) {
		return
	}
	var req mcpProbeDraft
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	probe, ok := resolveProbeInput(w, req)
	if !ok {
		return
	}
	if probe.Transport == "stdio" && !d.mcpStdioAllowed(w, r) {
		return
	}
	result := mcp.ProbeConfig(r.Context(), probe)
	status := http.StatusOK
	if !result.OK {
		status = http.StatusBadGateway
	}
	writeJSON(w, status, result)
}

// mcpProbeCall dials the same unsaved draft and calls one real tool on it -
// lets a client try a tool before the server is ever saved to the app.
func (d *Daemon) mcpProbeCall(w http.ResponseWriter, r *http.Request) {
	if !d.mcpModuleAllowed(w) {
		return
	}
	var req struct {
		mcpProbeDraft
		Tool     string         `json:"tool"`
		ToolArgs map[string]any `json:"tool_args"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if strings.TrimSpace(req.Tool) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "tool is required")
		return
	}
	probe, ok := resolveProbeInput(w, req.mcpProbeDraft)
	if !ok {
		return
	}
	if probe.Transport == "stdio" && !d.mcpStdioAllowed(w, r) {
		return
	}
	result := mcp.ProbeCallTool(r.Context(), mcp.ProbeCallInput{
		ProbeInput: probe,
		Tool:       strings.TrimSpace(req.Tool),
		ToolArgs:   req.ToolArgs,
	})
	status := http.StatusOK
	if !result.OK {
		status = http.StatusBadGateway
	}
	writeJSON(w, status, result)
}

func (d *Daemon) mcpConnectServer(w http.ResponseWriter, r *http.Request) {
	if !d.managedReady(w) || !d.oauthReady(w) {
		return
	}
	userID := userIDOf(r.Context())
	id := chi.URLParam(r, "id")
	view, found, err := d.managedMCP.Get(r.Context(), userID, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "get_failed", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "no managed server "+id)
		return
	}
	if view.AuthType != "oauth2" {
		writeError(w, http.StatusBadRequest, "not_oauth2", "server "+id+" is not an oauth2 server (auth_type="+view.AuthType+")")
		return
	}
	if view.URL == "" {
		writeError(w, http.StatusBadRequest, "no_url", "oauth2 server "+id+" has no URL to discover an authorization server from")
		return
	}
	cfg := &schema.MCPAuthConfig{Type: "oauth2"}
	ctx := mcpoauth.WithServerURL(r.Context(), view.URL)
	authURL, state, err := d.mcpOAuth.Authorize(ctx, cfg, userID, managedMCPAppID, id)
	if err != nil {
		writeError(w, http.StatusBadGateway, "authorize_failed", err.Error())
		return
	}
	d.setMCPOAuthCookie(w, r, state)
	writeJSON(w, http.StatusOK, map[string]any{
		"auth_url": authURL, "state": state, "server_id": id,
		"provider": d.mcpOAuth.ProviderKeyResolved(ctx, cfg, managedMCPAppID, id),
	})
}

func (d *Daemon) managedOAuthHeaders(ctx context.Context, userID, serverURL string) map[string]string {
	if d.mcpOAuth == nil || serverURL == "" {
		return nil
	}
	cfg := &schema.MCPAuthConfig{Type: "oauth2"}
	ctx = mcpoauth.WithServerURL(ctx, serverURL)
	ac := d.mcpOAuth.ListingAuthContext(ctx, cfg, userID, managedMCPAppID, "")
	if ac == nil || ac.Token == "" {
		return nil
	}
	scheme := ac.TokenType
	if scheme == "" {
		scheme = "Bearer"
	}
	return map[string]string{"Authorization": scheme + " " + ac.Token}
}

func (d *Daemon) writeManagedErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, mcpservers.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, mcpservers.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, mcpservers.ErrInvalidID), errors.Is(err, mcpservers.ErrInvalidSpec):
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "store_error", err.Error())
	}
}

func firstNonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func mergeStrMaps(base, over map[string]string) map[string]string {
	if len(base) == 0 && len(over) == 0 {
		return nil
	}
	out := make(map[string]string, len(base)+len(over))
	maps.Copy(out, base)
	maps.Copy(out, over)
	return out
}
