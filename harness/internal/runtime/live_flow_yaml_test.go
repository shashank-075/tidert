//go:build live

package runtime_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	dgruntime "github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/catalog"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/compiler"
	_ "github.com/tidert/tidert/runtime/pkg/harness/harnesstest/filesystem"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/module"
)

func compileFlowYAML(t *testing.T, yaml string) *schema.AppDefinition {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatalf("write app.yaml: %v", err)
	}
	c := compiler.New().WithSources(catalog.RegistrySource{Registry: module.Default})
	res, err := c.Compile(dir)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if !res.OK() {
		t.Fatalf("YAML must compile clean; diagnostics:\n%v", res.Diagnostics)
	}
	return res.Definition
}

func TestLiveFlowYAML_EndToEnd(t *testing.T) {
	const yaml = `schema_version: 1
app:
  app_id: live-flow-yaml
  name: Live Flow YAML
  version: "1.0"
  category: "coding"

agents:
  - id: triage
    role: worker
    brain:
      provider: openai
      model: gpt-4o-mini
      config:
        api_key: "{{env.OPENAI_API_KEY}}"
    system_prompt: "Classify the user request as refund, tech, or other."

tools:
  modules:
    filesystem: {}
  capabilities:
    default_policy: auto
    max_risk_level: high

flow:
  id: support
  entry: triage_node
  max_iterations: 50
  nodes:
    - id: triage_node
      type: agent
      agent: triage
      params:
        task: "Classify and respond with ONLY JSON {\"category\":\"<refund|tech|other>\"}. Request: {{event.payload.message}}"
      routes:
        - { when: "category == 'refund'", to: write_node }
        - { default: true, to: end }

    - id: write_node
      type: tool
      tool: filesystem.write
      params:
        path: "refund_marker.txt"
        content: "refund requested"
      on_error:
        - { default: true, to: end }
      routes:
        - { to: end }
`

	def := compileFlowYAML(t, yaml)

	f := liveSetup(t)

	liveBrain := f.app.Definition.Agents[0].Brain
	for i := range def.Agents {
		def.Agents[i].Brain = liveBrain
	}
	f.app.Definition = def

	f.injectUser(t, "I want my money back for a defective item")
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if _, err := f.engine.Run(ctx, dgruntime.TurnInput{
		AppID: "live-app", SessionID: "live-sess", UserID: "test-user", UserJWT: f.userJWT,
	}); err != nil {
		t.Fatalf("flow run: %v", err)
	}

	if !flowNodeRan(f, "write_node") {
		t.Error("expected the tool write_node to run for a refund request")
		dumpFlowNodes(t, f)
	}
	marker := filepath.Join(f.workspace, "refund_marker.txt")
	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("expected the flow tool node to write %s: %v", marker, err)
	}
	if string(data) != "refund requested" {
		t.Errorf("tool wrote unexpected content: %q", string(data))
	}
}
