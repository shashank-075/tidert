package runtime

import (
	"context"
	"strings"

	"github.com/tidert/tidert/runtime/pkg/harness/workdir"
)

type HookDispatcher struct {
	Engine *Engine
	Next   ToolDispatcher
}

func (h HookDispatcher) Dispatch(ctx context.Context, inv ToolInvocation) ToolOutcome {
	e := h.Engine
	if e != nil && e.PathPolicies != nil {
		if pp, ok := e.PathPolicies.PathPolicyFor(inv.AppID, inv.SessionID); ok {
			ctx = workdir.WithPathPolicy(ctx, pp)
		}
	}
	if reason := e.deniedToHooks(ctx, inv); reason != "" {
		return ToolOutcome{Status: "errored", Error: "denied by capabilities.deny: " + reason}
	}
	if h.Next == nil {
		return NoopDispatcher{}.Dispatch(ctx, inv)
	}
	return h.Next.Dispatch(ctx, inv)
}

func (e *Engine) deniedToHooks(ctx context.Context, inv ToolInvocation) string {
	if e == nil || e.Apps == nil || inv.AppID == "" {
		return ""
	}
	app, err := e.Apps.Get(ctx, inv.AppID)
	if err != nil || app == nil || app.Definition == nil || app.Definition.Tools == nil || app.Definition.Tools.Capabilities == nil {
		return ""
	}
	module, action := splitToolName(inv.Name)
	for _, g := range app.Definition.Tools.Capabilities.Deny {
		if g.Module != module && !(g.Module == "mcp" && strings.HasPrefix(module, "mcp_")) {
			continue
		}
		tools := g.EffectiveTools()
		hit := len(tools) == 0
		for _, t := range tools {
			if t == action {
				hit = true
			}
		}
		if !hit {
			continue
		}
		if g.Reason != "" {
			return g.Reason
		}
		return module + "." + action
	}
	return ""
}
