package refs

import (
	"fmt"
	"slices"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/compiler/suggest"
	"github.com/tidert/tidert/runtime/internal/application/policy"
)

// checkGuard refuses a guard rule whose tools or agents do not exist: it would never apply, and nobody would know.
func (c *checker) checkGuard() {
	if c.def.Security == nil || c.def.Security.Guard == nil {
		return
	}
	for i, r := range c.def.Security.Guard.Rules {
		for j, pattern := range r.Tools {
			c.checkGuardTool(fmt.Sprintf("security.guard.rules.%d.tools.%d", i, j), pattern)
		}
		for j, id := range r.Agents {
			if _, ok := c.ids[id]; !ok {
				s, _ := suggest.Closest(id, mapKeys(c.ids), 2)
				c.emit(diagnostic.CodeUnknownAgent, fmt.Sprintf("security.guard.rules.%d.agents.%d", i, j),
					fmt.Sprintf("unknown agent %q", id), s)
			}
		}
	}
}

func (c *checker) checkGuardTool(at, pattern string) {
	if strings.HasPrefix(pattern, "*") {
		return
	}
	module, tool, ok := strings.Cut(pattern, ".")
	if !ok {
		c.emit(diagnostic.CodeUnknownTool, at, fmt.Sprintf("%q is not a tool: write module.tool, or module.* for all its tools", pattern), "")
		return
	}
	if policy.IsRuntimeTool(module, tool) {
		c.emit(diagnostic.CodeUnknownTool, at, fmt.Sprintf("%s is a tool of the runtime itself, which the guard never judges: "+
			"list the app's tools, they are judged even when they are called through it", pattern), "")
		return
	}
	// MCP and connector tools are only known once the app runs.
	if strings.Contains(module, "*") || runtimeToolModule(module) {
		return
	}
	if !c.cat.HasModule(module) {
		s, _ := suggest.Closest(module, c.cat.ModuleIDs(), 2)
		c.emit(diagnostic.CodeUnknownModule, at, fmt.Sprintf("unknown module %q", module), s)
		return
	}
	names := c.cat.ToolsFor(module)
	if slices.ContainsFunc(names, func(n string) bool { return schema.GuardPatternMatches(tool, n) }) || c.cat.HasTool(module, tool) {
		return
	}
	s, _ := suggest.Closest(tool, names, 2)
	c.emit(diagnostic.CodeUnknownTool, at, fmt.Sprintf("module %q has no tool %q", module, tool), s)
}
