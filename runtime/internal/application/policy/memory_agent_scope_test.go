package policy

import (
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

func memoryDecision(mods schema.AgentModules, action string) Decision {
	return RunGates(Invocation{Caller: CallerLLM, Module: "memory", Action: action},
		PolicyContext{AgentModules: ResolveAgentModules(mods)})
}

func TestAMemoryToolOutsideTheAgentsListIsRefused(t *testing.T) {
	d := memoryDecision(schema.AgentModules{{ID: "filesystem", Tools: []string{"read"}}}, "remember")
	if d.Kind != DecisionDeny || d.Gate != GateModule {
		t.Fatalf("got %+v, want a %s denial", d, GateModule)
	}
}

func TestAMemoryToolTheAgentsListNamesRuns(t *testing.T) {
	if d := memoryDecision(schema.AgentModules{{ID: "memory", Tools: []string{"remember"}}}, "remember"); d.Kind != DecisionAllow {
		t.Fatalf("remember: got %+v, want allowed", d)
	}
	if d := memoryDecision(schema.AgentModules{{ID: "memory", Tools: []string{"remember"}}}, "set_goal"); d.Kind != DecisionDeny {
		t.Fatalf("set_goal: got %+v, want refused", d)
	}
}

func TestMemoryRunsForAnAgentWithoutAList(t *testing.T) {
	if d := memoryDecision(nil, "task_create"); d.Kind != DecisionAllow {
		t.Fatalf("got %+v, want allowed", d)
	}
}

func TestHistoryRecallIsNotScopedByTheAgentsList(t *testing.T) {
	if d := memoryDecision(schema.AgentModules{{ID: "filesystem"}}, "search_history"); d.Kind != DecisionAllow {
		t.Fatalf("got %+v, want allowed", d)
	}
}
