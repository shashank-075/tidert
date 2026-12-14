package compiler_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const flowShapeHead = `schema_version: 1
app:
  app_id: flow-shape
  name: Flow Shape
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
flow:
  entry: step
  nodes:
`

func compileFlow(t *testing.T, nodes string) []string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(flowShapeHead+nodes), 0o644); err != nil {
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

func mustReject(t *testing.T, name, nodes, want string) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		msgs := compileFlow(t, nodes)
		for _, m := range msgs {
			if strings.Contains(m, want) {
				return
			}
		}
		t.Fatalf("expected an error mentioning %q, got: %v", want, msgs)
	})
}

// Each of these compiled clean and then failed on the app's first run, which is
// the worst moment to learn about it: the deploy said yes.
func TestFlowNodeShape_RefusedAtCompile(t *testing.T) {
	mustReject(t, "agent step with no agent",
		"    - id: step\n      type: agent\n",
		"agent step with no agent")

	mustReject(t, "tool step with no tool",
		"    - id: step\n      type: tool\n",
		"tool step with no tool")

	mustReject(t, "parallel step with no branches",
		"    - id: step\n      type: parallel\n",
		"no branches")

	mustReject(t, "type the runtime cannot execute",
		"    - id: step\n      type: teleport\n",
		"does not execute")

	mustReject(t, "node with no type at all",
		"    - id: step\n      agent: main\n",
		"has no type")
}

func TestFlowNodeShape_ValidFlowsStillCompile(t *testing.T) {
	cases := map[string]string{
		"agent then terminal": "" +
			"    - id: step\n      type: agent\n      agent: main\n      routes:\n        - to: done\n" +
			"    - id: done\n      type: terminal\n",
		"tool step": "" +
			"    - id: step\n      type: tool\n      tool: web.search\n      params:\n        query: hi\n      routes:\n        - to: done\n" +
			"    - id: done\n      type: terminal\n",
		"parallel with two branches": "" +
			"    - id: step\n      type: parallel\n      branches:\n        - a\n        - b\n      routes:\n        - to: done\n" +
			"    - id: a\n      type: agent\n      agent: main\n" +
			"    - id: b\n      type: agent\n      agent: main\n" +
			"    - id: done\n      type: terminal\n",
		"approval step": "" +
			"    - id: step\n      type: approval\n      params:\n        message: ok?\n      routes:\n        - to: done\n" +
			"    - id: done\n      type: terminal\n",
	}
	for name, nodes := range cases {
		t.Run(name, func(t *testing.T) {
			if msgs := compileFlow(t, nodes); len(msgs) > 0 {
				t.Fatalf("a working flow must still compile, got: %v", msgs)
			}
		})
	}
}

// A typo should point at the type the author meant.
func TestFlowNodeShape_SuggestsTheNearestType(t *testing.T) {
	dir := t.TempDir()
	body := flowShapeHead + "    - id: step\n      type: agnet\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := newCompilerForFixtures(t).Compile(dir)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	for _, d := range res.Diagnostics.Errors() {
		if d.Suggestion != nil && d.Suggestion.Replacement == "agent" {
			return
		}
	}
	t.Fatal(`"agnet" must suggest "agent"`)
}

// A tool node naming something the daemon cannot resolve installs cleanly and
// then dies on the first turn with "tool spec unavailable", which reaches the
// user as nothing at all.
func TestFlowToolName_RefusedWhenNothingCanResolveIt(t *testing.T) {
	mustReject(t, "typo in the tool name",
		"    - id: step\n      type: tool\n      tool: web.serach\n",
		"has no tool")

	mustReject(t, "module that does not exist",
		"    - id: step\n      type: tool\n      tool: wibble.search\n",
		"no module")

	mustReject(t, "bare name nothing provides",
		"    - id: step\n      type: tool\n      tool: teleport_me\n",
		"not a tool the daemon knows")
}

func TestFlowToolName_NamesTheRuntimeResolvesAreLeftAlone(t *testing.T) {
	cases := map[string]string{
		"qualified name":                     "    - id: step\n      type: tool\n      tool: web.search\n      params:\n        query: hi\n",
		"double underscore form":             "    - id: step\n      type: tool\n      tool: web__search\n      params:\n        query: hi\n",
		"double colon form":                  "    - id: step\n      type: tool\n      tool: web::search\n      params:\n        query: hi\n",
		"internal alias":                     "    - id: step\n      type: tool\n      tool: remember\n      params:\n        content: a durable fact\n",
		"bare name only one module provides": "    - id: step\n      type: tool\n      tool: search_tools\n      params:\n        query: hi\n",
		"mcp tool discovered at runtime":     "    - id: step\n      type: tool\n      tool: mcp_github.create_issue\n",
	}
	for name, nodes := range cases {
		t.Run(name, func(t *testing.T) {
			if msgs := compileFlow(t, nodes); len(msgs) > 0 {
				t.Fatalf("a name the runtime resolves must compile, got: %v", msgs)
			}
		})
	}
}

// An app wiring MCP servers gets tool names the compiler cannot know.
func TestFlowToolName_MCPAppsKeepTheirUnknownNames(t *testing.T) {
	dir := t.TempDir()
	body := flowShapeHead +
		"    - id: step\n      type: tool\n      tool: some_server_tool\n" +
		"tools:\n  modules:\n    mcp:\n      config:\n        servers:\n          github:\n            command: npx\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := newCompilerForFixtures(t).Compile(dir)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	for _, d := range res.Diagnostics.Errors() {
		if strings.Contains(d.Message, "not a tool") {
			t.Fatalf("an MCP app must keep names the compiler cannot know: %s", d.Message)
		}
	}
}

// A flow.tool node that resolves cleanly but omits a required param installs
// clean and then either errors deep in a turn or silently misbehaves -
// exactly the "compiles clean, breaks later" shape checkFlowToolName already
// guards the tool NAME against; this guards its PARAMS the same way.
func TestFlowToolParams_RefusedWhenRequiredParamMissing(t *testing.T) {
	mustReject(t, "filesystem.write with no path",
		"    - id: step\n      type: tool\n      tool: filesystem.write\n      params:\n        content: hi\n",
		`no "path"`,
	)
	mustReject(t, "web.search with no query",
		"    - id: step\n      type: tool\n      tool: web.search\n",
		`no "query"`,
	)
}

func TestFlowToolParams_WorkingCallsStillCompile(t *testing.T) {
	cases := map[string]string{
		"filesystem.write with path": "    - id: step\n      type: tool\n      tool: filesystem.write\n      params:\n        path: out.txt\n        content: hi\n",
		"web.search with query":      "    - id: step\n      type: tool\n      tool: web.search\n      params:\n        query: hi\n",
		"templated required param":   "    - id: step\n      type: tool\n      tool: web.search\n      params:\n        query: \"{{event.payload.message}}\"\n",
	}
	for name, nodes := range cases {
		t.Run(name, func(t *testing.T) {
			if msgs := compileFlow(t, nodes); len(msgs) > 0 {
				t.Fatalf("a call with every required param must still compile, got: %v", msgs)
			}
		})
	}
}
