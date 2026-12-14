package compiler_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const hookHead = `schema_version: 1
app:
  app_id: hook-shape
  name: Hook Shape
  version: "0.1.0"
  description: probe
runtime:
  mode: conversation
  entry_agent: main
  hooks:
`

func compileHook(t *testing.T, body string) []string {
	t.Helper()
	dir := t.TempDir()
	full := hookHead + body + "agents:\n  - id: main\n    brain:\n      provider: ollama\n      model: qwen2.5:3b\n      backend: openai_compat\n      config:\n        base_url: http://localhost:11434/v1\n        api_key: ollama\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(full), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := newCompilerForFixtures(t).Compile(dir)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	var msgs []string
	for _, d := range res.Diagnostics.Errors() {
		msgs = append(msgs, d.Message)
	}
	return msgs
}

func TestHook_RefusedWhenRequiredParamMissing(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"context_pressure condition with no threshold": {
			"    - id: h1\n      on: pre_tool_use\n      condition:\n        type: context_pressure\n      action:\n        type: log\n        message: hi\n",
			`has no "threshold"`,
		},
		"tool_name condition with no match": {
			"    - id: h1\n      on: pre_tool_use\n      condition:\n        type: tool_name\n      action:\n        type: log\n        message: hi\n",
			`has no "match"`,
		},
		"log action with no message": {
			"    - id: h1\n      on: pre_tool_use\n      condition:\n        type: always\n      action:\n        type: log\n",
			`has no "message"`,
		},
		"pipe action with no to": {
			"    - id: h1\n      on: pre_tool_use\n      condition:\n        type: always\n      action:\n        type: pipe\n",
			`has no "to"`,
		},
		"shell action with no command": {
			"    - id: h1\n      on: pre_tool_use\n      condition:\n        type: always\n      action:\n        type: shell\n",
			`has no "command"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			msgs := compileHook(t, tc.body)
			for _, m := range msgs {
				if strings.Contains(m, tc.want) {
					return
				}
			}
			t.Fatalf("expected an error containing %q, got: %v", tc.want, msgs)
		})
	}
}

func TestHook_RefusedWhenEnumInvalid(t *testing.T) {
	msgs := compileHook(t, "    - id: h1\n      on: pre_tool_use\n      condition:\n        type: always\n      action:\n        type: shell\n        command: ls\n        on_error: explode\n")
	for _, m := range msgs {
		if strings.Contains(m, `is not a valid value for "on_error"`) {
			return
		}
	}
	t.Fatalf("expected an error about on_error's value, got: %v", msgs)
}

func TestHook_WorkingHooksStillCompile(t *testing.T) {
	for name, body := range map[string]string{
		"context_pressure with threshold": "    - id: h1\n      on: pre_tool_use\n      condition:\n        type: context_pressure\n        threshold: 0.8\n      action:\n        type: log\n        message: pressure high\n",
		"tool_name with match":            "    - id: h1\n      on: pre_tool_use\n      condition:\n        type: tool_name\n        match: bash.exec\n      action:\n        type: log\n        message: bash called\n",
		"pipe with to":                    "    - id: h1\n      on: pre_tool_use\n      condition:\n        type: always\n      action:\n        type: pipe\n        to: h2\n",
		"always/log":                      "    - id: h1\n      on: pre_tool_use\n      condition:\n        type: always\n      action:\n        type: log\n        message: fired\n",
	} {
		t.Run(name, func(t *testing.T) {
			if msgs := compileHook(t, body); len(msgs) > 0 {
				t.Fatalf("a hook with every required param must still compile, got: %v", msgs)
			}
		})
	}
}
