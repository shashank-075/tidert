package wiring_test

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/wiring"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
)

func offeredRuntimeTools(t *testing.T, role string, mods schema.AgentModules) []string {
	t.Helper()
	app := approvalBotApp()
	app.Definition.Agents[0].Role = role
	app.Definition.Agents[0].Modules = mods
	b := wiring.New(&staticActions{byApp: map[string][]policy.AvailableAction{"approval-bot": sampleUniverse()}})
	res, err := b.BuildFor(context.Background(), runtime.ContextRequest{
		App: app, Agent: &app.Definition.Agents[0],
		MemoryEnabled: true, AgentEnabled: true,
	})
	if err != nil {
		t.Fatalf("BuildFor: %v", err)
	}
	var names []string
	for _, s := range res.Tools {
		n := s.Canonical
		if n == "" {
			n = toolname.Canonicalize(s.Name)
		}
		if strings.HasPrefix(n, "memory.") || strings.HasPrefix(n, "agent_spawn.") {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

func TestAnAgentWithoutAModulesListKeepsEveryMemoryTool(t *testing.T) {
	got := strings.Join(offeredRuntimeTools(t, "assistant", nil), ",")
	want := "memory.remember,memory.set_goal,memory.task_create,memory.task_update"
	if got != want {
		t.Fatalf("offered %s, want %s", got, want)
	}
}

func TestAnAgentGetsOnlyTheMemoryToolsItsListNames(t *testing.T) {
	got := strings.Join(offeredRuntimeTools(t, "assistant", schema.AgentModules{{ID: "memory", Tools: []string{"remember"}}}), ",")
	if got != "memory.remember" {
		t.Fatalf("offered %s, want memory.remember only", got)
	}
}

func TestAnAgentWhoseListLeavesMemoryOutGetsNoMemoryTool(t *testing.T) {
	if got := offeredRuntimeTools(t, "assistant", schema.AgentModules{{ID: "filesystem", Tools: []string{"read"}}}); len(got) != 0 {
		t.Fatalf("offered %v, want no memory tool", got)
	}
}

func TestOnlyACoordinatorIsOfferedTheAgentTool(t *testing.T) {
	for role, want := range map[string]bool{"coordinator": true, "specialist": false, "assistant": false} {
		has := false
		for _, n := range offeredRuntimeTools(t, role, nil) {
			if n == "agent_spawn.agent" {
				has = true
			}
		}
		if has != want {
			t.Errorf("role %s: agent tool offered = %v, want %v", role, has, want)
		}
	}
}
