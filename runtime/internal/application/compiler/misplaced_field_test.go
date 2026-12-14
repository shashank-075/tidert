package compiler_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const misplacedHead = `schema_version: 1
app:
  app_id: misplaced
  name: Misplaced
  version: "0.1.0"
  description: probe
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    brain:
      provider: ollama
      model: qwen2.5:3b
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
`

func compileMisplaced(t *testing.T, body string) []string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o644); err != nil {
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

// A key written at the wrong level used to get "unknown field" and, worse, a
// nearest-neighbour guess: top-level hooks was told to become tools.
func TestMisplacedField_NamesWhereItActuallyLives(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"hooks at the top": {
			misplacedHead + "hooks:\n  - event: session_start\n",
			"agents[].hooks",
		},
		"brain at the top": {
			misplacedHead + "brain:\n  provider: ollama\n",
			"agents[].brain",
		},
		"workdir at the top": {
			misplacedHead + "workdir: /tmp/x\n",
			"runtime.workdir",
		},
		"system_prompt at the top": {
			misplacedHead + "system_prompt: be useful\n",
			"agents[].system_prompt",
		},
		"a runtime field written on an agent": {
			strings.Replace(misplacedHead, "  - id: main\n", "  - id: main\n    workdir: /tmp\n", 1),
			"runtime.workdir",
		},
	} {
		t.Run(name, func(t *testing.T) {
			msgs := compileMisplaced(t, tc.body)
			for _, m := range msgs {
				if strings.Contains(m, tc.want) {
					return
				}
			}
			t.Fatalf("expected the error to name %q, got: %v", tc.want, msgs)
		})
	}
}

func TestMisplacedField_KeepsSayingUnknownWhenItIsUnknown(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"a key the schema has nowhere": {
			misplacedHead + "vraiment_inconnu: 3\n",
			`unknown field "vraiment_inconnu"`,
		},
		"a typo on a real sibling": {
			misplacedHead + "agentss: []\n",
			`unknown field "agentss"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			msgs := compileMisplaced(t, tc.body)
			for _, m := range msgs {
				if strings.Contains(m, tc.want) {
					return
				}
			}
			t.Fatalf("expected %q, got: %v", tc.want, msgs)
		})
	}
}

func TestMisplacedField_TypoStillSuggestsTheSibling(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(misplacedHead+"agentss: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := newCompilerForFixtures(t).Compile(dir)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	for _, d := range res.Diagnostics.Errors() {
		if d.Suggestion != nil && d.Suggestion.Replacement == "agents" {
			return
		}
	}
	t.Fatal(`"agentss" must still suggest "agents"`)
}
