package compiler_test

import (
	"os"
	"path/filepath"
	"testing"
)

// The Studio's normal shape for anything non-trivial: system_prompt lives in
// agents/<id>.yaml (a fragment merged straight into the definition), pointing
// at prompts/<id>.md via {{prompt.X}}. That merge bypassed the expression
// engine entirely - the model received the literal, unresolved string
// "{{prompt.main}}" instead of the file's content.
func TestAgentFragment_PromptPlaceholderResolves(t *testing.T) {
	dir := t.TempDir()
	must := func(rel, body string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must("app.yaml", `schema_version: 1
app:
  app_id: frag-prompt
  name: Frag Prompt
  version: "0.1.0"
  description: probe
runtime:
  mode: conversation
  entry_agent: main
`)
	must("agents/main.yaml", `id: main
role: assistant
brain:
  provider: openai
  backend: openai_compat
  model: gpt-test
  config:
    api_key: placeholder
    base_url: https://api.openai.com/v1
system_prompt: "{{prompt.main}}"
`)
	must("prompts/main.md", "Tu classes le message d'un client dans une categorie.\n")

	res, err := newCompilerForFixtures(t).Compile(dir)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	for _, d := range res.Diagnostics.Errors() {
		t.Fatalf("unexpected compile error: %s", d.Message)
	}
	if len(res.Definition.Agents) != 1 {
		t.Fatalf("expected 1 agent, got %d", len(res.Definition.Agents))
	}
	got := res.Definition.Agents[0].SystemPrompt
	if got == "{{prompt.main}}" {
		t.Fatalf("system_prompt was never resolved, still the literal placeholder: %q", got)
	}
	want := "Tu classes le message d'un client dans une categorie.\n"
	if got != want {
		t.Fatalf("system_prompt = %q, want %q", got, want)
	}
}
