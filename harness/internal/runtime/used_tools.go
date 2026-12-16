package runtime

import (
	"slices"

	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
)

// usedTools lists the tools a conversation ran, most recent first, each once, by canonical name. A tool run through
// execute_tool counts as itself; the discovery tools do not count. It reads the session state in memory, which is
// rebuilt from the stored events, so a conversation keeps its tools across a restart.
func usedTools(calls map[string]*sessionstore.ToolCallState) []string {
	last := make(map[string]uint64, len(calls))
	for _, c := range calls {
		if c == nil {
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
