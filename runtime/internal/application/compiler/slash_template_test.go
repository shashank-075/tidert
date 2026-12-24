package compiler_test

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSlashCommandTemplatesKeepTheirArguments(t *testing.T) {
	dir := t.TempDir()
	app := brainShapeHead + "  - id: main\n" + workingBrain + `    system_prompt: Hello {{name}}.
dev:
  variables:
    name: "there"
ui:
  slash_commands:
    - command: /greet
      template: "Greet {{name}} about {{topic}}."
`
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(app), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := newCompilerForFixtures(t).Compile(dir)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if errs := res.Diagnostics.Errors(); len(errs) > 0 {
		t.Fatalf("compile errors: %v", errs[0].Message)
	}
	if got := res.Definition.UI.SlashCommands[0].Template; got != "Greet {{name}} about {{topic}}." {
		t.Fatalf("template = %q, want its arguments left for the interface", got)
	}
	if got := res.Definition.Agents[0].SystemPrompt; got != "Hello there." {
		t.Fatalf("system prompt = %q, variables elsewhere must still resolve", got)
	}
}
