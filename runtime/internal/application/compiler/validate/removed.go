package validate

import (
	"fmt"

	"gopkg.in/yaml.v3"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/parse"
)

// checkRemoved refuses the settings of the behavior engine, which no longer exists. They are an error and not an unknown
// key to pass over: an app could rely on one of its rules to stop an action, and must not lose that without a word.
func (v *validator) checkRemoved() {
	const instead = "the behavior engine was removed. Use tools.capabilities to deny a tool or ask before it runs, or a " +
		"tool_start hook with a gate to refuse some shell commands"
	if _, security, ok := parse.FindKey(v.doc, "security"); ok && parse.IsMapping(security) {
		if _, _, ok := parse.FindKey(security, "behavior"); ok {
			v.errf(diagnostic.CodeRemovedField, "security.behavior", "security.behavior: %s", instead)
		}
	}
	_, runtime, ok := parse.FindKey(v.doc, "runtime")
	if !ok || !parse.IsMapping(runtime) {
		return
	}
	_, modes, ok := parse.FindKey(runtime, "modes")
	if !ok || modes.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(modes.Content); i += 2 {
		if !parse.IsMapping(modes.Content[i+1]) {
			continue
		}
		if _, _, ok := parse.FindKey(modes.Content[i+1], "behavior_profile"); ok {
			path := fmt.Sprintf("runtime.modes.%s.behavior_profile", modes.Content[i].Value)
			v.errf(diagnostic.CodeRemovedField, path, "%s: %s", path, instead)
		}
	}
}
