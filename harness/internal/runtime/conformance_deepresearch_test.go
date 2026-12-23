package runtime_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

func locateDeepResearch(t *testing.T) string {
	t.Helper()
	rel := filepath.Join("packages", "tide", "builtins", "tide-deepresearch", "app.yaml")
	var candidates []string
	if d := os.Getenv("TIDE_BRIDGE_DIR"); d != "" {
		candidates = append(candidates, filepath.Join(d, rel))
	}
	candidates = append(candidates,
		filepath.Join("..", "..", "..", "..", "tide-bridge", rel),
	)
	if home := os.Getenv("USERPROFILE"); home != "" {
		candidates = append(candidates, filepath.Join(home, "Documents", "tide-bridge", rel))
	}
	if home := os.Getenv("HOME"); home != "" {
		candidates = append(candidates, filepath.Join(home, "Documents", "tide-bridge", rel))
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	t.Skip("old-daemon tide-deepresearch app.yaml not found; set TIDE_BRIDGE_DIR to run this conformance test")
	return ""
}

func offeredToolsForConformance(t *testing.T, tb *schema.ToolsBlock, role ...string) []llm.ToolSpec {
	t.Helper()
	app := realDispatchApp()
	app.Definition.Tools = tb
	if len(role) > 0 {
		app.Definition.Agents[0].Role = role[0]
	}

	apps := &stubApps{app: app}
	sess := newProjectingSessions("sess-conf")
	lc := &stubLLM{responses: []*llm.ChatResponse{{Content: "done"}}}

	cb, disp := buildRealBus(t, t.TempDir())
	e := newEngine(t, apps, sess, lc)
	e.Context = cb
	e.Dispatcher = disp

	if _, err := e.Run(context.Background(), runtime.TurnInput{
		AppID: "rt3-app", SessionID: "sess-conf", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if lc.got == nil {
		t.Fatal("LLM was never called")
	}
	return lc.got.Tools
}

func confHasTool(tools []llm.ToolSpec, name string) bool {
	for _, ts := range tools {
		if ts.Name == name {
			return true
		}
	}
	return false
}

func TestConformance_DeepResearch_RealApp_ActivatesDocCanonicalTools(t *testing.T) {
	path := locateDeepResearch(t)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read real app.yaml: %v", err)
	}

	var parsed struct {
		Tools *schema.ToolsBlock `yaml:"tools"`
	}
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("parse real tools block: %v", err)
	}
	if parsed.Tools == nil {
		t.Fatal("real app has no tools block — fixture drift")
	}

	if _, ok := parsed.Tools.Modules["memory"]; !ok {
		t.Fatal("fixture drift: real app no longer declares tools.modules.memory")
	}
	if _, ok := parsed.Tools.Modules["agent_spawn"]; !ok {
		t.Fatal("fixture drift: real app no longer declares tools.modules.agent_spawn")
	}

	offered := offeredToolsForConformance(t, parsed.Tools)

	want := []string{
		"memory__set_goal",
		"memory__remember",
		"memory__task_create",
		"memory__task_update",
		"agent_spawn__agent",
	}
	for _, n := range want {
		if !confHasTool(offered, n) {
			t.Errorf("real app declares the owning module but %q was NOT offered to the LLM — gating not conform to the documented contract", n)
		}
	}

	for _, n := range []string{"context_builder__run_parallel", "context_builder__background_run"} {
		if !confHasTool(offered, n) {
			t.Errorf("execution primitive %q missing (should be present with domain tools)", n)
		}
	}

	for _, n := range []string{"context_builder__call_app", "context_builder__ask_user"} {
		if confHasTool(offered, n) {
			t.Errorf("primitive %q offered but its bridge is not wired — must be gated", n)
		}
	}

	for _, gone := range []string{"context_builder__agent", "context_builder__set_goal", "context_builder__remember", "context_builder__task_create", "context_builder__task_update"} {
		if confHasTool(offered, gone) {
			t.Errorf("stale non-doc tool %q is still offered — the rename is incomplete", gone)
		}
	}
}

func TestConformance_NoModules_OffersNeither(t *testing.T) {
	tb := &schema.ToolsBlock{
		Capabilities: &schema.CapabilitiesConfig{
			DefaultPolicy: schema.CapAuto,
			MaxRiskLevel:  schema.RiskLevel(tool.RiskHigh),
		},
	}
	offered := offeredToolsForConformance(t, tb)
	for _, n := range []string{
		"memory__set_goal", "memory__remember", "memory__task_create", "memory__task_update",
		"agent_spawn__agent",
	} {
		if confHasTool(offered, n) {
			t.Errorf("app that declares no memory/agent_spawn must NOT be offered %q (gating leaks)", n)
		}
	}

	if !confHasTool(offered, "context_builder__run_parallel") {
		t.Error("execution primitive run_parallel must be offered when the agent has domain tools")
	}
}

func TestConformance_Memory_PresenceActivates_NoConfigFlag(t *testing.T) {
	tb := &schema.ToolsBlock{
		Modules: map[string]schema.ModuleBlock{"memory": {}},
		Capabilities: &schema.CapabilitiesConfig{
			DefaultPolicy: schema.CapAuto,
			MaxRiskLevel:  schema.RiskLevel(tool.RiskHigh),
		},
	}
	offered := offeredToolsForConformance(t, tb)
	if !confHasTool(offered, "memory__set_goal") {
		t.Error("declaring tools.modules.memory (empty block) must activate the memory tools — the gate must NOT require a config flag")
	}
}

func TestConformance_AgentSpawn_GrantOnlyLoadsModule(t *testing.T) {
	tb := &schema.ToolsBlock{
		Capabilities: &schema.CapabilitiesConfig{
			DefaultPolicy: schema.CapAuto,
			MaxRiskLevel:  schema.RiskLevel(tool.RiskHigh),
			Grant:         []schema.CapabilityGrant{{Module: "agent_spawn"}},
		},
	}
	offered := offeredToolsForConformance(t, tb, "coordinator")
	if !confHasTool(offered, "agent_spawn__agent") {
		t.Error("granting {module: agent_spawn} must load the module and offer agent_spawn.agent to a coordinator")
	}
}
