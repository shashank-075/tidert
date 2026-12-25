package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/toolname"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/pkg/harness"
	"github.com/tidert/tidert/runtime/pkg/module"
)

type v1ScreenRequest struct {
	Method string `json:"method"`
	Params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
		URI       string         `json:"uri"`
	} `json:"params"`
}

// v1CallFromScreen passes what the screen of a tool call asks on to the MCP server that gave it, and to no other. The
// screen itself is read at once: the call that shows it was allowed. Anything else goes through the agent's own rules.
func (d *Daemon) v1CallFromScreen(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	var req v1ScreenRequest
	if !v1Decode(w, r, &req) {
		return
	}
	server, uri := d.screenOfCall(sid, chi.URLParam(r, "call"))
	if uri == "" || d.appHidesWork(agent) {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "screen_not_found", Message: "no tool call with this id shows a screen in this conversation"})
		return
	}
	inv := harness.ToolInvocation{
		CallID: "scr_" + randomHex(8), AppID: agent, SessionID: sid, UserID: v1Caller(v1PrincipalOf(r.Context())),
	}
	switch {
	case req.Method == "resources/read" && req.Params.URI != "":
		inv.Name, inv.Args = server+".read_resource", map[string]any{"uri": req.Params.URI}
	case req.Method == "tools/call" && req.Params.Name != "":
		inv.Name, inv.Args = server+"."+req.Params.Name, nonNilMap(req.Params.Arguments)
	default:
		v1Invalid(w, r, "method", "resources/read with params.uri, or tools/call with params.name")
		return
	}
	eng, gated := d.engine.(harness.ToolExecutor)
	if !gated || d.toolBus == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable})
		return
	}
	ctx := module.WithScreenCall(tool.WithEventBus(r.Context(), d.eventBus))
	run := eng.ExecuteToolGated
	if req.Method == "resources/read" && req.Params.URI == uri {
		run = d.toolBus.Dispatch
	}
	out := run(ctx, inv)
	var text strings.Builder
	for _, p := range out.Parts {
		text.WriteString(p.Text)
	}
	result := json.RawMessage(text.String())
	if out.Status != "completed" || !json.Valid(result) {
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "tool_failed", Message: out.Error})
		return
	}
	v1OKCompressed(w, r, http.StatusOK, map[string]any{"result": result})
}

// screenOfCall gives the MCP server of a tool call, as the runtime names its module, and the screen it showed.
func (d *Daemon) screenOfCall(sid, callID string) (server, uri string) {
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return "", ""
	}
	st.RLock()
	defer st.RUnlock()
	tc := st.ToolCalls[callID]
	if tc == nil {
		return "", ""
	}
	name, _ := v1ShownTool(tc.Name, tc.Arguments)
	server, _ = toolname.SplitFQN(toolname.Canonicalize(name))
	if !isMCPModule(server) {
		return "", ""
	}
	uri, _ = tc.Screen["uri"].(string)
	return server, uri
}
