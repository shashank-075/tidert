package compiler_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func compileYAMLBody(t *testing.T, body string) []string {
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

const installHead = `schema_version: 1
app:
  app_id: install-shape
  name: Install Shape
  version: "0.1.0"
  description: probe
runtime:
  mode: conversation
  entry_agent: main
`

const installAgent = `agents:
  - id: main
    brain:
      provider: ollama
      model: qwen2.5:3b
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
`

func TestInstallShape_GrantWithoutInstallIsRefused(t *testing.T) {
	body := installHead + installAgent + `tools:
  modules:
    filesystem: {}
  capabilities:
    grant:
      - module: web
        tools: [search]
`
	msgs := compileYAMLBody(t, body)
	for _, m := range msgs {
		if strings.Contains(m, "granted but never installed") {
			return
		}
	}
	t.Fatalf("granting web without installing it leaves the agent with no tool, got: %v", msgs)
}

func TestInstallShape_AgentModuleWithoutInstallIsRefused(t *testing.T) {
	body := installHead + `agents:
  - id: main
    brain:
      provider: ollama
      model: qwen2.5:3b
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
    modules:
      web: ["search"]
tools:
  modules:
    filesystem: {}
`
	msgs := compileYAMLBody(t, body)
	for _, m := range msgs {
		if strings.Contains(m, "granted but never installed") {
			return
		}
	}
	t.Fatalf("an agent bound to an uninstalled module gets none of it, got: %v", msgs)
}

func TestInstallShape_SystemModulesNeedNoInstall(t *testing.T) {
	body := installHead + installAgent + `tools:
  modules:
    filesystem: {}
  capabilities:
    grant:
      - module: memory
        tools: ["*"]
      - module: context_builder
        tools: [ask_user]
`
	if msgs := compileYAMLBody(t, body); len(msgs) > 0 {
		t.Fatalf("the daemon always provides these, they need no tools.modules entry, got: %v", msgs)
	}
}

func TestInstallShape_FixedWorkdirNeedsAPath(t *testing.T) {
	body := strings.Replace(installHead, "  entry_agent: main\n", "  entry_agent: main\n  workdir_mode: fixed\n", 1) + installAgent
	msgs := compileYAMLBody(t, body)
	for _, m := range msgs {
		if strings.Contains(m, "runtime.workdir is empty") {
			return
		}
	}
	t.Fatalf("a fixed workdir with no path fails every session creation, got: %v", msgs)
}

func TestInstallShape_WorkingAppsStillCompile(t *testing.T) {
	body := installHead + installAgent + `tools:
  modules:
    filesystem: {}
    web: {}
  capabilities:
    grant:
      - module: web
        tools: [search]
`
	if msgs := compileYAMLBody(t, body); len(msgs) > 0 {
		t.Fatalf("a module that is installed and granted must compile, got: %v", msgs)
	}
}
