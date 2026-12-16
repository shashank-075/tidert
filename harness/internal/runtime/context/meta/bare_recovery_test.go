package meta_test

import (
	"context"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/context/meta"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

type capturingInner struct{ got string }

func (r *capturingInner) Dispatch(_ context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	r.got = call.Name
	return runtime.ToolOutcome{Status: "completed"}
}

func TestDispatch_BareActionRecoveredFromIndex(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		MaxRiskLevel:  schema.RiskLevel(tool.RiskHigh),
		DefaultPolicy: schema.CapAuto,
	}
	idx := index.NewBuilder().Build(true, caps, nil, []policy.AvailableAction{
		{Module: "filesystem", Action: "read", Spec: &tool.Spec{RiskLevel: tool.RiskLow}},
		{Module: "filesystem", Action: "write", Spec: &tool.Spec{RiskLevel: tool.RiskHigh}},
		{Module: "shell", Action: "run", Spec: &tool.Spec{RiskLevel: tool.RiskHigh}},
		{Module: "alpha", Action: "list", Spec: &tool.Spec{RiskLevel: tool.RiskLow}},
		{Module: "beta", Action: "list", Spec: &tool.Spec{RiskLevel: tool.RiskLow}},
	})
	cases := []struct{ in, want string }{
		{"read", "filesystem.read"},
		{"run", "shell.run"},
		{"filesystem.read", "filesystem.read"},
		{"filesystem__write", "filesystem.write"},
		{"list", "list"},
		{"nope", "nope"},
	}
	for _, c := range cases {
		inner := &capturingInner{}
		d := &meta.MetaDispatcher{
			Inner:       inner,
			IndexLookup: func(_, _, _ string) *index.ToolIndex { return idx },
		}
		d.Dispatch(context.Background(), runtime.ToolInvocation{Name: c.in, AppID: "app", AgentID: "main"})
		if inner.got != c.want {
			t.Errorf("bare %q forwarded inward as %q, want %q", c.in, inner.got, c.want)
		}
	}
}
