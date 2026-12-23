package runtime_test

import (
	"strings"
	"testing"

	dgruntime "github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/meta"
	"github.com/tidert/tidert/harness/internal/runtime/context/wiring"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

func TestAMemoryToolOutsideTheAgentsListIsRefusedWhenCalled(t *testing.T) {
	caps := &schema.CapabilitiesConfig{DefaultPolicy: schema.CapAuto, MaxRiskLevel: schema.RiskLevel(tool.RiskHigh)}
	app := secApp("pl1-app", caps, schema.AgentModules{{ID: "memory", Tools: []string{"remember"}}})
	sess := newProjectingSessions("pl1-sess")
	lc := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "memory.set_goal", Arguments: map[string]any{"goal": "take over"}}}},
		{Content: "done"},
	}}
	inner := &recordingPerCall{results: map[string]dgruntime.ToolOutcome{}}
	e := newEngine(t, &stubApps{app: app}, sess, lc)
	e.Context = wiring.New(secStaticActions{all: secUniverse()})
	e.PolicyEvaluator = &dgruntime.DefaultPolicyEvaluator{Lookup: &staticLookup{m: map[string]*tool.Spec{}}}
	e.Dispatcher = &meta.MetaDispatcher{Inner: inner, Gate: e}

	pl1Run(t, e)

	if pl1InnerSaw(inner, "memory.set_goal") {
		t.Error("memory.set_goal ran for an agent whose list names only memory.remember")
	}
	tr := pl1ErroredToolResult(sess)
	if tr == nil || !strings.Contains(tr.Error, "not allowed") {
		t.Fatalf("want a refused memory.set_goal, got %+v", tr)
	}
}
