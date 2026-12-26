package runtime

import "github.com/tidert/tidert/runtime/pkg/module"

// toolEndsTurn says whether a tool of the step ends the turn. A failure beside it keeps the turn open: the agent has not
// read it yet.
func toolEndsTurn(outcomes []ToolOutcome) bool {
	ends := false
	for _, out := range outcomes {
		if out.Status == "errored" {
			return false
		}
		said, _ := out.Metadata[module.EndsTurn].(bool)
		ends = ends || said
	}
	return ends
}
