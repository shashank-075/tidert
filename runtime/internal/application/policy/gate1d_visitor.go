package policy

import (
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/toolname"
)

// Gate1dVisitor refuses a visitor every tool that the app did not list for them.
func Gate1dVisitor(inv Invocation, pc PolicyContext) Decision {
	if pc.Visitor && !VisitorMay(pc.Capabilities, inv.Module, inv.Action) {
		return deny(GateVisitor, inv.FQN()+" is not in capabilities.visitors.allow: it is not for the people who write to this user")
	}
	return allow(GateVisitor)
}

// VisitorMay reports whether a tool is run for a visitor. An app without the list sets no limit.
func VisitorMay(caps *schema.CapabilitiesConfig, module, action string) bool {
	if caps == nil || caps.Visitors == nil {
		return true
	}
	if fn, ok := toolname.FunctionToolName(module + "." + action); ok {
		return caps.Visitors.RunsFunction(fn)
	}
	return IsRuntimeTool(module, action) || lentToVisitor(caps, module, action)
}

func lentToVisitor(caps *schema.CapabilitiesConfig, module, action string) bool {
	for _, g := range caps.Visitors.Allow {
		if matchesGrant(g, module, action) {
			return true
		}
	}
	return false
}

// LentToVisitor reports whether a tool of an MCP server runs for a visitor with the credentials of the user they write
// to. With no tool, whether any tool of the server does.
func LentToVisitor(caps *schema.CapabilitiesConfig, server, action string) bool {
	if caps == nil || caps.Visitors == nil {
		return false
	}
	module := "mcp_" + server
	if action != "" {
		return lentToVisitor(caps, module, action)
	}
	for _, g := range caps.Visitors.Allow {
		if moduleMatches(g.Module, module) {
			return true
		}
	}
	return false
}
