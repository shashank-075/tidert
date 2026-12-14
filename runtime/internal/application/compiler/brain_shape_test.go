package compiler_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const brainShapeHead = `schema_version: 1
app:
  app_id: brain-shape
  name: Brain Shape
  version: "0.1.0"
  description: probe
runtime:
  mode: conversation
  entry_agent: main
agents:
`

func compileBrain(t *testing.T, agents string) []string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(brainShapeHead+agents), 0o644); err != nil {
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

const workingBrain = `    brain:
      provider: ollama
      model: qwen2.5:3b
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
`

// Both of these installed clean, opened a session, accepted the message and
// then never answered: the provider refuses the call with "model is required"
// and the turn is retried eleven times before dying quietly.
func TestBrainShape_RefusedWhenItCouldNeverAnswer(t *testing.T) {
	for name, tc := range map[string]struct{ agents, want string }{
		"agent with no brain at all": {
			"  - id: main\n",
			"has no brain",
		},
		"brain with no model": {
			"  - id: main\n    brain:\n      provider: ollama\n      backend: openai_compat\n      config:\n        base_url: http://localhost:11434/v1\n        api_key: ollama\n",
			"has no model",
		},
		"fallback with no model": {
			"  - id: main\n" + workingBrain + "      fallback:\n        provider: deepseek\n        backend: openai_compat\n        config:\n          api_key: k\n",
			"has no model",
		},
	} {
		t.Run(name, func(t *testing.T) {
			msgs := compileBrain(t, tc.agents)
			for _, m := range msgs {
				if strings.Contains(m, tc.want) {
					return
				}
			}
			t.Fatalf("expected an error mentioning %q, got: %v", tc.want, msgs)
		})
	}
}

func TestBrainShape_AgentsThatCanAnswerStillCompile(t *testing.T) {
	for name, agents := range map[string]string{
		"one agent": "  - id: main\n" + workingBrain,
		"two agents": "  - id: main\n" + workingBrain +
			"  - id: helper\n    brain:\n      provider: ollama\n      model: qwen2.5:1.5b\n      backend: openai_compat\n      config:\n        base_url: http://localhost:11434/v1\n        api_key: ollama\n",
		"brain with a fallback that has its own model": "  - id: main\n" + workingBrain +
			"      fallback:\n        provider: deepseek\n        model: deepseek-chat\n        backend: openai_compat\n        config:\n          api_key: k\n",
	} {
		t.Run(name, func(t *testing.T) {
			if msgs := compileBrain(t, agents); len(msgs) > 0 {
				t.Fatalf("an agent that can answer must still compile, got: %v", msgs)
			}
		})
	}
}

// An agent with nothing to go on still runs: the runtime builds a full system
// prompt without it. It is a gap worth naming, not a refusal.
func TestAgentInstructions_WarnsWithoutRefusing(t *testing.T) {
	dir := t.TempDir()
	body := brainShapeHead + "  - id: main\n" + workingBrain
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := newCompilerForFixtures(t).Compile(dir)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if len(res.Diagnostics.Errors()) > 0 {
		t.Fatalf("a silent agent must still compile: %v", res.Diagnostics.Errors())
	}
	for _, d := range res.Diagnostics.Warnings() {
		if strings.Contains(d.Message, "nothing telling it what to do") {
			return
		}
	}
	t.Fatal("an agent with no prompt, role or specialty must be flagged")
}

func TestAgentInstructions_QuietWhenTheAgentHasCharacter(t *testing.T) {
	for name, agent := range map[string]string{
		"a system prompt": "  - id: main\n    system_prompt: be useful\n" + workingBrain,
		"a role":          "  - id: main\n    role: assistant\n" + workingBrain,
		"a specialty":     "  - id: main\n    specialty: competitive research\n" + workingBrain,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(brainShapeHead+agent), 0o644); err != nil {
				t.Fatal(err)
			}
			res, err := newCompilerForFixtures(t).Compile(dir)
			if err != nil {
				t.Fatalf("compile: %v", err)
			}
			for _, d := range res.Diagnostics.Warnings() {
				if strings.Contains(d.Message, "nothing telling it what to do") {
					t.Fatalf("%s already tells the agent what to do", name)
				}
			}
		})
	}
}
