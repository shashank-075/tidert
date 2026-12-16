package runtime

import (
	"slices"

	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
)

// usedTools lists the tools a conversation ran, most recent first, each once, by canonical name. A tool run through
// execute_tool counts as itself; the discovery tools do not count. It reads the session state in memory, which is
// rebuilt from the stored events, so a conversation keeps its tools across a restart.
func usedTools(calls map[string]*sessionstore.ToolCallState) []string {
	return usedToolsUntil(calls, 0)
}

// usedToolsInList is usedTools as the tool list may hold them. With tool_focus.add_used: at_compaction, only the tools
// run before the last compaction: the list then changes only where the prompt start is rewritten anyway, and the
// provider's cache of the conversation survives the turn.
func usedToolsInList(snap sessionstore.SessionSnapshot, rt *schema.RuntimeBlock, agent *schema.Agent) []string {
	if schema.AddUsedOf(rt, agent) != schema.AddUsedAtCompaction {
		return usedTools(snap.ToolCalls)
	}
	if snap.ContextCompaction == nil || snap.ContextCompaction.CutoffSeq == 0 {
		return nil
	}
	return usedToolsUntil(snap.ToolCalls, snap.ContextCompaction.CutoffSeq)
}

// usedToolsUntil is usedTools for the calls started at or before seq; 0 takes them all.
func usedToolsUntil(calls map[string]*sessionstore.ToolCallState, until uint64) []string {
	last := make(map[string]uint64, len(calls))
	for _, c := range calls {
		if c == nil || (until > 0 && c.StartedSeq > until) {
			continue
		}
		name := toolname.Canonicalize(c.Name)
		if name == "context_builder.execute_tool" {
			target, _ := c.Arguments["name"].(string)
			name = toolname.Canonicalize(target)
		}
		if name == "" || isDiscoveryTool(name) {
			continue
		}
		if seq, seen := last[name]; !seen || c.StartedSeq > seq {
			last[name] = c.StartedSeq
		}
	}
	names := make([]string, 0, len(last))
	for name := range last {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		switch {
		case last[a] > last[b]:
			return -1
		case last[a] < last[b]:
			return 1
		case a < b:
			return -1
		}
		return 1
	})
	return names
}

func isDiscoveryTool(name string) bool {
	switch name {
	case "context_builder.search_tools", "context_builder.get_tool", "context_builder.execute_tool":
		return true
	}
	return false
}

func appRuntime(app *appmgr.RuntimeApp) *schema.RuntimeBlock {
	if app == nil || app.Definition == nil {
		return nil
	}
	return app.Definition.Runtime
}

// promotesFoundTools reports whether a tool found or run indirectly joins the tool list at the next step of the turn.
func promotesFoundTools(app *appmgr.RuntimeApp, agent *schema.Agent) bool {
	return schema.AddUsedOf(appRuntime(app), agent) != schema.AddUsedAtCompaction
}
