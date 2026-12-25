package runtime

import (
	"context"

	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
)

// idleSearches counts the tool searches of a turn since the agent last called a tool they found. It lives in the turn's
// memory only. A tool the agent already had does not count as found: it needed no search.
type idleSearches struct {
	count int
	found map[string]bool
}

// step counts one round of calls. Running a found tool, directly or through execute_tool, starts the count again.
func (s *idleSearches) step(calls []llm.ChatToolCall, outcomes []ToolOutcome) {
	for _, call := range calls {
		name := toolname.Canonicalize(call.Name)
		if name == "context_builder.execute_tool" {
			target, _ := call.Arguments["name"].(string)
			name = toolname.Canonicalize(target)
		}
		if s.found[name] {
			s.count, s.found = 0, nil
			break
		}
	}
	for i, call := range calls {
		if toolname.Canonicalize(call.Name) != "context_builder.search_tools" {
			continue
		}
		s.count++
		if i >= len(outcomes) {
			continue
		}
		for _, name := range foundNames(outcomes[i].Parts) {
			if s.found == nil {
				s.found = map[string]bool{}
			}
			s.found[toolname.Canonicalize(name)] = true
		}
	}
}

type searchesStoppedKey struct{}

// WithSearchesStopped tells the dispatcher that the turn has used up its idle searches, and how many it made.
func WithSearchesStopped(ctx context.Context, searches int) context.Context {
	return context.WithValue(ctx, searchesStoppedKey{}, searches)
}

// SearchesStopped is how many idle searches the turn made when it has used them up, else 0.
func SearchesStopped(ctx context.Context) int {
	n, _ := ctx.Value(searchesStoppedKey{}).(int)
	return n
}
