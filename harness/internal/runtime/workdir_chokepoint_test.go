package runtime

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
	"github.com/tidert/tidert/runtime/pkg/harness/workdir"
)

type wdNoSessions struct{ SessionAccess }

func (wdNoSessions) State(string) (*sessionstore.SessionState, error) { return nil, nil }

func (wdNoSessions) AppendDurable(context.Context, sessionstore.Event) (uint64, error) {
	return 0, nil
}

func (wdNoSessions) Append(context.Context, sessionstore.Event) (uint64, error) {
	return 0, nil
}

func wdTestEngine() *Engine {
	return &Engine{
		Sessions:        wdNoSessions{},
		PolicyEvaluator: &DefaultPolicyEvaluator{Lookup: wdLookup{}},
	}
}

type wdLookup struct{}

func (wdLookup) LookupToolSpec(_, _, module, action string) *tool.Spec {
	if module == "filesystem" && action == "read" {
		return &tool.Spec{
			Name:      "filesystem.read",
			RiskLevel: tool.RiskLow,
			Params:    []tool.ParamSpec{{Name: "path", Type: "string", Path: true}},
		}
	}
	return nil
}

func wdActiveApp() *appmgr.RuntimeApp {
	return &appmgr.RuntimeApp{
		Meta: &appmgr.App{AppID: "a", Enabled: true},
		Definition: &schema.AppDefinition{
			App: schema.AppMeta{AppID: "a"},
			Tools: &schema.ToolsBlock{
				Capabilities: &schema.CapabilitiesConfig{
					DefaultPolicy: schema.CapAuto,
					Grant:         []schema.CapabilityGrant{{Module: "filesystem", Tools: []string{"read"}}},
				},
			},
		},
	}
}

func TestEnforceGate_WorkdirConfinesPathArgs(t *testing.T) {
	e := wdTestEngine()
	app := wdActiveApp()
	wd := t.TempDir()
	pp := workdir.NewPolicy(workdir.Options{Root: wd, Home: t.TempDir()})
	ctx := workdir.WithPathPolicy(context.Background(), pp)

	args := map[string]any{"path": "notes/todo.txt"}
	if out := e.enforceGate(ctx, "s", "a", "u", "c", app, nil, "filesystem.read", "call-1", args, nil, nil); out != nil {
		t.Fatalf("valid path must pass the chokepoint, got %+v", out)
	}
	want := filepath.Join(pp.Root(), "notes", "todo.txt")
	if args["path"] != want {
		t.Errorf("path arg not rewritten to enforced abs: got %v want %q", args["path"], want)
	}

	esc := map[string]any{"path": "../../../../etc/passwd"}
	out := e.enforceGate(ctx, "s", "a", "u", "c", app, nil, "filesystem.read", "call-1", esc, nil, nil)
	if out == nil || out.Status != "errored" || !strings.Contains(out.Error, "workdir") {
		t.Fatalf("escaping path must be blocked by the workdir policy, got %+v", out)
	}
}

func TestEnforceGate_NoPolicy_NoConfinement(t *testing.T) {
	e := wdTestEngine()
	app := wdActiveApp()
	args := map[string]any{"path": "../../etc/passwd"}
	out := e.enforceGate(context.Background(), "s", "a", "u", "c", app, nil, "filesystem.read", "call-1", args, nil, nil)
	if out != nil && strings.Contains(out.Error, "workdir") {
		t.Fatalf("without a policy there must be no workdir rejection, got %+v", out)
	}
}
