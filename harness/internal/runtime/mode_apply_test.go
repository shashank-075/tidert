package runtime

import (
	"context"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/turn"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

type fakeIndexContextBuilder struct {
	idx *index.ToolIndex
}

func (f *fakeIndexContextBuilder) BuildFor(ctx context.Context, in ContextRequest) (ContextResult, error) {
	return ContextResult{}, nil
}

func (f *fakeIndexContextBuilder) IndexFor(appID, agentID, _ string) *index.ToolIndex {
	return f.idx
}

func TestApplyTurnMode_DiscoveryModeActionAllowedViaIndex(t *testing.T) {
	universe := []policy.AvailableAction{
		{Module: "filesystem", Action: "read", Spec: &tool.Spec{Name: "read", RiskLevel: tool.RiskLow}},
		{Module: "filesystem", Action: "write", Spec: &tool.Spec{Name: "write", RiskLevel: tool.RiskLow}},
	}
	idx := index.NewBuilder().Build(true, nil, nil, universe)

	app := &appmgr.RuntimeApp{
		Definition: &schema.AppDefinition{
			Runtime: &schema.RuntimeBlock{
				DefaultMode: "plan",
				ModesOrder:  []string{"plan"},
				Modes: map[string]schema.ModeDef{
					"plan": {
						Label: "Plan",
						ToolGrants: []schema.CapabilityGrant{
							{Module: "filesystem", Tools: []string{"read", "glob", "grep"}},
							{Module: "context_builder", Tools: []string{"ask_user", "search_tools", "get_tool"}},
						},
					},
				},
			},
		},
	}

	e := &Engine{Context: &fakeIndexContextBuilder{idx: idx}}
	snap := &sessionstore.SessionSnapshot{ActiveMode: "plan"}
	in := TurnInput{AppID: "test-app", Mode: "plan"}
	tools := []llm.ToolSpec{
		{Name: "search_tools"}, {Name: "get_tool"}, {Name: "execute_tool"}, {Name: "ask_user"},
	}

	guard, _, _, _, _ := e.applyTurnMode(context.Background(), &turn.Turn{}, app, in, "agent1", snap, &tools)

	if guard == nil {
		t.Fatal("expected a guard since plan declares tool_grants")
	}
	if guard.blocks("filesystem.read") {
		t.Error("filesystem.read is granted in plan mode - execute_tool must be able to reach it")
	}
	if !guard.blocks("filesystem.write") {
		t.Error("filesystem.write is NOT granted in plan mode - it must stay blocked")
	}
}
