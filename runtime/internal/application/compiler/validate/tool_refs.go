package validate

import (
	"fmt"
	"path/filepath"
	"regexp"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/position"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

// Built-in tools an agent only gets when the app grants them by name. A
// prompt that tells the agent to call one it does not have makes the model
// fake the call in plain text: nothing happens and the user sees noise.
var optInTools = []string{"ask_user", "request_connection", "request_secret", "report_problem"}

var optInToolRe = regexp.MustCompile(`\b(ask_user|request_connection|request_secret|report_problem)\b`)

// CheckPromptToolReferences warns when an agent's instructions name an opt-in
// built-in tool the app does not grant (same rule as the runtime).
func CheckPromptToolReferences(bundleRoot string, def *schema.AppDefinition, bag *diagnostic.Bag) {
	if def == nil {
		return
	}
	granted := grantedOptInTools(def)
	if len(granted) == len(optInTools) {
		return
	}
	report := func(where, text string, pos position.Pos) {
		seen := map[string]bool{}
		for _, m := range optInToolRe.FindAllString(text, -1) {
			if granted[m] || seen[m] {
				continue
			}
			seen[m] = true
			bag.Add(diagnostic.Warningf(diagnostic.CodeToolNotGranted, pos,
				"%s tells the agent to use %s, but the app does not grant it: the agent cannot call it (the model fakes the call in plain text). "+
					"Add `- { module: context_builder, tools: [%s] }` under tools.capabilities.grant (and context_builder in the agent's modules: list if it has one), or remove the instruction",
				where, m, m))
		}
	}
	// The prompts are already resolved here ({{prompt.x}} → the file's text).
	for _, a := range def.Agents {
		report(fmt.Sprintf("agent %q instructions", a.ID), a.SystemPrompt, position.Pos{File: filepath.Join(bundleRoot, "app.yaml")})
	}
}

// grantedOptInTools mirrors the runtime: ask_user is on with any context_builder
// grant that lists it or lists nothing; the others must be named.
func grantedOptInTools(def *schema.AppDefinition) map[string]bool {
	out := map[string]bool{}
	if def.Tools == nil || def.Tools.Capabilities == nil {
		return out
	}
	for _, g := range def.Tools.Capabilities.Grant {
		if g.Module != "context_builder" {
			continue
		}
		tools := g.EffectiveTools()
		if len(tools) == 0 {
			out["ask_user"] = true
		}
		for _, t := range tools {
			out[t] = true
		}
	}
	return out
}
