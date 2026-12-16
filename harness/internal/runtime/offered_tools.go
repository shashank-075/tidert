package runtime

import (
	"context"

	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
)

type offeredToolsKey struct{}

// WithOfferedTools tells the dispatcher which tools the model had in its list when it made these calls.
func WithOfferedTools(ctx context.Context, tools []llm.ToolSpec) context.Context {
	names := make(map[string]bool, len(tools))
	for i := range tools {
		names[toolname.Canonicalize(tools[i].Name)] = true
		if tools[i].Canonical != "" {
			names[tools[i].Canonical] = true
		}
	}
	return context.WithValue(ctx, offeredToolsKey{}, names)
}

// ToolOffered reports whether the model already has this tool, by full name, in its list.
func ToolOffered(ctx context.Context, fqn string) bool {
	names, _ := ctx.Value(offeredToolsKey{}).(map[string]bool)
	return names[fqn]
}
