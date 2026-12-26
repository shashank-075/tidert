package policy

import "github.com/tidert/tidert/runtime/internal/application/compiler/schema"

var SystemModules = map[string]struct{}{
	"context_builder": {},
	"llm_provider":    {},
	"index":           {},
}

var MetaTools = map[string]struct{}{
	"search_tools":    {},
	"get_tool":        {},
	"execute_tool":    {},
	"list_categories": {},
	"browse_category": {},
	"run_parallel":    {},
	"background_run":  {},
	"use_skill":       {},
	"call_app":        {},
	"ask_user":        {},
	// change_mode must never be blocked by the active mode's tool filter -
	// otherwise a read-only mode (e.g. Plan, which grants no write tools) would
	// also strip the very tool that lets the agent leave it, trapping the agent
	// in that mode forever. Like the other meta-tools, it is dispatched by the
	// runtime and gated by its own user-confirm step, not by capability grants.
	"change_mode": {},
	"agent":       {},
}

var RuntimeInternalModules = map[string]struct{}{
	"memory":      {},
	"agent_spawn": {},
	// knowledge.search is dispatcher-intercepted (resolves the caller's granted
	// KBs server-side, workspace-isolated) — not a grantable app module.
	"knowledge": {},
}

var agentScopedActions = map[string]map[string]struct{}{
	"memory": {"set_goal": {}, "remember": {}, "task_create": {}, "task_update": {}},
}

func agentScoped(module, action string) bool {
	_, ok := agentScopedActions[module][action]
	return ok
}

func AgentAllows(mods schema.AgentModules, module, action string) bool {
	if !agentScoped(module, action) {
		return true
	}
	return PolicyContext{AgentModules: ResolveAgentModules(mods)}.CanAgentCall(module, action)
}

func IsSystemModule(module string) bool {
	_, ok := SystemModules[module]
	return ok
}

func IsRuntimeInternalModule(module string) bool {
	_, ok := RuntimeInternalModules[module]
	return ok
}

func IsMetaTool(action string) bool {
	_, ok := MetaTools[action]
	return ok
}

// IsRuntimeTool reports whether a tool is the runtime's own: searching for tools, running several at once, asking the
// user, remembering. It does nothing by itself; the app's tool it runs, if any, goes through the gates on its own. A tool
// of an app's module that happens to share such a name is not one.
func IsRuntimeTool(module, action string) bool {
	return IsSystemModule(module) || IsRuntimeInternalModule(module) || (module == "" && IsMetaTool(action))
}

func RunGates(inv Invocation, pc PolicyContext) Decision {
	// Before the bypasses: an app's own functions are under a system module.
	if d := Gate1dVisitor(inv, pc); d.IsBlocking() {
		return d
	}
	if IsSystemModule(inv.Module) {
		return Decision{Kind: DecisionAllow, Gate: "system_module_bypass",
			Reason: "module " + inv.Module + " is a trusted system module"}
	}
	if IsRuntimeInternalModule(inv.Module) {
		if agentScoped(inv.Module, inv.Action) && inv.Caller.IsLLM() && !pc.CanAgentCall(inv.Module, inv.Action) {
			return deny(GateModule, moduleDenial(inv))
		}
		return Decision{Kind: DecisionAllow, Gate: "runtime_internal_bypass",
			Reason: "module " + inv.Module + " is a runtime-internal subsystem (dispatcher-intercepted)"}
	}
	// Only a bare name is the runtime's: a tool of a module, or of an outside MCP server, that takes a meta-tool's name is
	// gated like any other.
	if inv.Module == "" && IsMetaTool(inv.Action) {
		return Decision{Kind: DecisionAllow, Gate: "meta_tool_bypass",
			Reason: "action " + inv.Action + " is a meta-tool dispatched by the runtime"}
	}

	var last Decision
	for _, g := range gateChain {
		d := g(inv, pc)
		if d.Kind == DecisionNeedsApproval && pc.RateLimiter != nil {
			if reason := pc.RateLimiter.Check(inv.Module, inv.Action); reason != "" {
				return deny(GateRateLimit, reason)
			}
		}
		if d.IsBlocking() {
			return d
		}
		last = d
	}

	if pc.RateLimiter != nil {
		if reason := pc.RateLimiter.Check(inv.Module, inv.Action); reason != "" {
			return deny(GateRateLimit, reason)
		}
	}
	return last
}
