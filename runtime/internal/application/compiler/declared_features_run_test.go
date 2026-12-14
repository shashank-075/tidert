package compiler_test

import (
	"strings"
	"testing"
)

const runsHead = `schema_version: 1
app:
  app_id: runs
  name: Runs
  version: "0.1.0"
`

const runsAgent = `agents:
  - id: main
    role: worker
    system_prompt: hi
    brain: {provider: openai, backend: openai_compat, model: gpt-4.1, config: {api_key: x}}
`

func hasError(msgs []string, part string) bool {
	for _, m := range msgs {
		if strings.Contains(m, part) {
			return true
		}
	}
	return false
}

func TestCompile_RefusesWhatTheRuntimeNeverRuns(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{"a tool middleware declared on turns", runsHead + "runtime:\n  mode: conversation\n  middleware:\n    - name: retry\n" + runsAgent,
			`"retry" acts on tool calls, not on turns`},
		{"rag_inject, which never received a retriever", runsHead + "runtime:\n  mode: conversation\n  middleware:\n    - name: rag_inject\n" + runsAgent,
			`unknown middleware "rag_inject"`},
		{"a hook on an event never emitted", runsHead + "runtime:\n  mode: conversation\n  hooks:\n    - id: h\n      on: agent_spawn\n      condition: {type: always}\n      action: {type: log, message: x}\n" + runsAgent,
			`hook event "agent_spawn" is never emitted`},
		{"an agent module the app never declares, without any tools block", runsHead + "runtime:\n  mode: conversation\n" + runsAgent + "    modules: [filesystem]\n",
			`module "filesystem" is granted but never installed`},
	}
	for _, c := range cases {
		if msgs := compileYAMLBody(t, c.body); !hasError(msgs, c.want) {
			t.Errorf("%s: want an error containing %q, got %v", c.name, c.want, msgs)
		}
	}

	ok := runsHead + "runtime:\n  mode: conversation\n  middleware:\n    - name: content_filter\n      config: {block_patterns: [\"x\"]}\n" + runsAgent + "    modules: [filesystem]\ntools:\n  modules:\n    filesystem:\n      middleware:\n        - name: retry\n"
	if msgs := compileYAMLBody(t, ok); len(msgs) != 0 {
		t.Errorf("an app using what the runtime runs is refused: %v", msgs)
	}
}
