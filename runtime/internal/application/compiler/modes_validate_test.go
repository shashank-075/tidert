package compiler_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
)

func composerModeApp(modesBlock string) string {
	return `schema_version: 1
app:
  app_id: modeapp
  name: ModeApp
  version: "0.1.0"
agents:
  - id: main
    role: worker
    brain:
      provider: anthropic
      model: claude-sonnet-4-6
      config:
        api_key: "sk-ant-test"
    system_prompt: "hi"
    modules:
      - filesystem
tools:
  modules:
    filesystem:
      config:
        workspace: "."
  capabilities:
    default_policy: auto
runtime:
` + modesBlock
}

func compileModes(t *testing.T, modesBlock string) *diagnostic.Bag {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"),
		[]byte(composerModeApp(modesBlock)), 0o644); err != nil {
		t.Fatalf("write app.yaml: %v", err)
	}
	c := newCompilerForFixtures(t)
	res, err := c.Compile(dir)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return res.Diagnostics
}

func hasCode(diags []diagnostic.Diagnostic, code diagnostic.Code) bool {
	for _, d := range diags {
		if d.Code == code {
			return true
		}
	}
	return false
}

func TestComposerModes_BoundsAreErrors(t *testing.T) {
	bag := compileModes(t, `  modes:
    bad:
      label: Bad
      max_turns: 0
      timeout: 0
`)
	errs := bag.Errors()
	if !hasCode(errs, diagnostic.CodeOutOfRange) {
		t.Fatalf("expected TRT-E0103 (out of range) for max_turns:0 / timeout:0, got:\n%s",
			formatDiags(bag))
	}
	n := 0
	for _, d := range errs {
		if d.Code == diagnostic.CodeOutOfRange {
			n++
		}
	}
	if n != 2 {
		t.Errorf("expected 2 out-of-range errors (max_turns + timeout), got %d:\n%s",
			n, formatDiags(bag))
	}
}

func TestComposerModes_UnknownIconAccentAreWarnings(t *testing.T) {
	bag := compileModes(t, `  modes:
    ask:
      label: Ask
      icon: rocket
      accent: chartreuse
`)
	if bag.HasErrors() {
		t.Fatalf("unknown icon/accent must NOT be errors, got:\n%s", formatDiags(bag))
	}
	if !hasCode(bag.Warnings(), diagnostic.CodeUnknownEnumHint) {
		t.Fatalf("expected TRT-W0007 warnings for unknown icon/accent, got:\n%s",
			formatDiags(bag))
	}
	n := 0
	for _, d := range bag.Warnings() {
		if d.Code == diagnostic.CodeUnknownEnumHint {
			n++
		}
	}
	if n != 2 {
		t.Errorf("expected 2 enum-hint warnings (icon + accent), got %d:\n%s",
			n, formatDiags(bag))
	}
}

func appWithSecurity(block string) string {
	return `schema_version: 1
app:
  app_id: secapp
  name: SecApp
  version: "0.1.0"
agents:
  - id: main
    role: worker
    brain:
      provider: anthropic
      model: claude-sonnet-4-6
      config:
        api_key: "sk-ant-test"
    system_prompt: "hi"
    modules:
      - filesystem
tools:
  modules:
    filesystem:
      config:
        workspace: "."
  capabilities:
    default_policy: auto
security:
` + block
}

func compileSecurity(t *testing.T, block string) *diagnostic.Bag {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"),
		[]byte(appWithSecurity(block)), 0o644); err != nil {
		t.Fatalf("write app.yaml: %v", err)
	}
	c := newCompilerForFixtures(t)
	res, err := c.Compile(dir)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return res.Diagnostics
}

// An app that relied on the behavior engine to stop an action must not start without that protection and without a word.
func TestRemovedBehaviorEngine_IsRefusedWithWhatReplacesIt(t *testing.T) {
	for name, block := range map[string]string{
		"profile": "  behavior:\n    profile: coding\n",
		"rule":    "  behavior:\n    rule_definitions:\n      - {id: no_write, trigger: [filesystem.write], when: pre_tool, action: block}\n",
		"empty":   "  behavior: {}\n",
	} {
		bag := compileSecurity(t, block)
		if !hasCode(bag.Errors(), diagnostic.CodeRemovedField) || !strings.Contains(formatDiags(bag), "tools.capabilities") {
			t.Errorf("%s: want a TRT-E0111 error naming tools.capabilities, got:\n%s", name, formatDiags(bag))
		}
	}
	mode := compileSecurity(t, "  credentials_schema: {}\nruntime:\n  modes:\n    build: {label: Build, behavior_profile: coding}\n")
	if !strings.Contains(formatDiags(mode), "runtime.modes.build.behavior_profile") {
		t.Errorf("a mode's behavior_profile must be refused by its path, got:\n%s", formatDiags(mode))
	}
	if clean := compileSecurity(t, "  credentials_schema: {}\n"); hasCode(clean.Errors(), diagnostic.CodeRemovedField) {
		t.Errorf("an app without the engine is refused:\n%s", formatDiags(clean))
	}
}

func TestComposerModes_KnownValuesClean(t *testing.T) {
	bag := compileModes(t, `  modes:
    ask:
      label: Ask
      icon: lightbulb
      accent: cyan
      max_turns: 8
      timeout: 60
    plan:
      label: Plan
      icon: map
      accent: purple
`)
	if bag.HasErrors() {
		t.Fatalf("valid composer modes produced errors:\n%s", formatDiags(bag))
	}
	if hasCode(bag.Warnings(), diagnostic.CodeUnknownEnumHint) {
		t.Errorf("documented icon/accent must not warn:\n%s", formatDiags(bag))
	}
}

func TestRuntimeFlow_Rejected(t *testing.T) {
	bag := compileModes(t, `  flow:
    id: x
    entry: a
    nodes:
      - id: a
        type: terminal
`)
	errs := bag.Errors()
	if !hasCode(errs, diagnostic.CodeModeFieldMisuse) {
		t.Fatalf("expected TRT-E0403 rejecting runtime.flow, got:\n%s", formatDiags(bag))
	}
}

func TestPipelineMode_Rejected(t *testing.T) {
	bag := compileModes(t, `  mode: pipeline
  entry_agent: main
  pipeline:
    - app: other
      input: "{{input}}"
`)
	errs := bag.Errors()
	if !hasCode(errs, diagnostic.CodeModeFieldMisuse) {
		t.Fatalf("expected TRT-E0403 rejecting mode: pipeline, got:\n%s", formatDiags(bag))
	}
}
