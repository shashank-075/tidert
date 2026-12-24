package runtime

import (
	"context"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/workdir"
)

type onePolicy[T any] struct{ p T }

func (o onePolicy[T]) PathPolicyFor(string, string) (T, bool) { return o.p, true }

func policyOf[T any](p T) onePolicy[T] { return onePolicy[T]{p: p} }

type oneApp struct{ app *appmgr.RuntimeApp }

func (o oneApp) Get(context.Context, string) (*appmgr.RuntimeApp, error) { return o.app, nil }

type seenDispatch struct {
	calls []string
	roots []string
}

func (s *seenDispatch) Dispatch(ctx context.Context, inv ToolInvocation) ToolOutcome {
	s.calls = append(s.calls, inv.Name)
	root := ""
	if pp, ok := workdir.PathPolicyFromContext(ctx); ok {
		root = pp.Root()
	}
	s.roots = append(s.roots, root)
	return ToolOutcome{Status: "completed"}
}

func TestHookDispatcher_RunsInTheSessionWorkspaceAndHonoursDeny(t *testing.T) {
	ws := t.TempDir()
	app := &appmgr.RuntimeApp{Definition: &schema.AppDefinition{Tools: &schema.ToolsBlock{
		Capabilities: &schema.CapabilitiesConfig{Deny: []schema.CapabilityGrant{{Module: "filesystem", Actions: []string{"glob"}}}},
	}}}
	e := &Engine{Apps: oneApp{app: app}, PathPolicies: policyOf(workdir.NewPolicy(workdir.Options{Root: ws}))}
	next := &seenDispatch{}
	h := HookDispatcher{Engine: e, Next: next}

	out := h.Dispatch(context.Background(), ToolInvocation{Name: "filesystem.read", AppID: "a1", SessionID: "s1"})
	if out.Status != "completed" || len(next.roots) != 1 {
		t.Fatalf("read from a hook: %+v", out)
	}
	if next.roots[0] == "" {
		t.Fatal("a hook's tool call runs with no workspace, so its relative paths resolve in the daemon's own directory")
	}

	out = h.Dispatch(context.Background(), ToolInvocation{Name: "filesystem.glob", AppID: "a1", SessionID: "s1"})
	if out.Status != "errored" || len(next.calls) != 1 {
		t.Fatalf("a hook ran an action the app denies: %+v, calls %v", out, next.calls)
	}
}
