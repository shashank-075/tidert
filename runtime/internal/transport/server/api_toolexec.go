package server

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/go-chi/chi/v5"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

type toolExecRequest struct {
	Tool    string         `json:"tool"`
	Params  map[string]any `json:"params,omitempty"`
	AgentID string         `json:"agent_id,omitempty"`
}

func (d *Daemon) devToolExecute(w http.ResponseWriter, r *http.Request) {
	eng, ok := d.engine.(harness.ToolExecutor)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "no_engine", "runtime engine not wired")
		return
	}
	var req toolExecRequest
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if strings.TrimSpace(req.Tool) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "tool required")
		return
	}
	sid := sessionIDParam(r)
	if _, err := d.requireOwnedSession(r.Context(), sid); err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	jwt := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	ctx := tool.WithEventBus(r.Context(), d.eventBus)

	out := eng.ExecuteToolGated(ctx, harness.ToolInvocation{
		CallID:    fmt.Sprintf("ext-%d", time.Now().UnixNano()),
		Name:      req.Tool,
		Args:      req.Params,
		AppID:     chi.URLParam(r, "app_id"),
		AgentID:   req.AgentID,
		SessionID: sid,
		UserID:    userIDOf(ctx),
		UserJWT:   jwt,
	})

	var text strings.Builder
	for _, p := range out.Parts {
		text.WriteString(p.Text)
	}
	resp := map[string]any{
		"status":      out.Status,
		"result":      text.String(),
		"duration_ms": out.DurationMs,
	}
	if out.Error != "" {
		resp["error"] = out.Error
	}
	if len(out.Metadata) > 0 {
		resp["metadata"] = out.Metadata
	}
	writeJSON(w, http.StatusOK, resp)
}

func (d *Daemon) devToolSurface(w http.ResponseWriter, r *http.Request) {
	if !d.mayActOnHost(r.Context()) {
		writeError(w, http.StatusForbidden, "forbidden", "administrator access required")
		return
	}
	eng, ok := d.engine.(harness.ToolSurfaceDebugger)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "no_engine", "runtime engine not wired")
		return
	}
	appID := chi.URLParam(r, "app_id")
	if !d.appVisibleGate(w, r, appID) {
		return
	}
	targetUser := userIDOf(r.Context())
	if callerIsAdmin(r.Context()) {
		if u := r.URL.Query().Get("user"); u != "" {
			targetUser = u
		}
	}
	sysPrompt, tools, err := eng.VoiceContextFor(r.Context(), appID, r.URL.Query().Get("agent"), targetUser, r.URL.Query().Get("session"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "surface_failed", err.Error())
		return
	}
	list := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		list = append(list, map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"parameters":  t.Parameters,
		})
	}
	resp := map[string]any{
		"app_id":            appID,
		"tools":             list,
		"system_prompt_len": len(sysPrompt),
		"index_fqns":        eng.ToolIndexFQNs(r.Context(), appID, r.URL.Query().Get("agent"), targetUser),
	}
	if c := eng.ContextCacheDebug(); c != nil {
		resp["index_cache"] = c
	}
	writeJSON(w, http.StatusOK, resp)
}
