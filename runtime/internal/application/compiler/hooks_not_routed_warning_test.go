package compiler_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/pkg/module"

	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/filesystem"
)

const notRoutedApp = `schema_version: 1

app:
  app_id: hooks-not-routed
  name: Hooks Not Routed
  version: "1.0.0"

runtime:
  hooks:
    - id: routed_ok
      "on": session_start
      condition: { type: always }
      action: { type: log, message: "session up" }
    - id: dead_hook
      "on": agent_spawn
      condition: { type: always }
      action: { type: log, message: "spawned" }

agents:
  - id: main
    role: assistant
    brain:
      provider: openai
      model: gpt-4o-mini
      config:
        api_key: "{{env.OPENAI_API_KEY}}"
    system_prompt: "Test agent."
    modules: [filesystem]

tools:
  modules:
    filesystem:
      config: { workspace: "." }
  capabilities:
    default_policy: auto
    grant:
      - module: filesystem
        tools: [read, write, glob, grep]
`

func TestHooks_NotRoutedEventIsRefused(t *testing.T) {
	dir := t.TempDir()
	appDir := filepath.Join(dir, "hooks-not-routed")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "app.yaml"), []byte(notRoutedApp), 0o644); err != nil {
		t.Fatal(err)
	}
	c := compiler.New().WithSources(catalog.RegistrySource{Registry: module.Default})
	res, err := c.Compile(appDir)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	var refused int
	for _, d := range res.Diagnostics.Errors() {
		if d.Code == diagnostic.CodeHookEventNotRouted {
			refused++
		}
	}
	if refused != 1 || res.OK() {
		t.Fatalf("a hook on agent_spawn, which never fires, must be refused once: %d errors, ok=%v", refused, res.OK())
	}
}
