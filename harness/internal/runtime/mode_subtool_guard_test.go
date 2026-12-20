package runtime

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
)

type appLookupStub struct{ app *appmgr.RuntimeApp }

func (a appLookupStub) Get(context.Context, string) (*appmgr.RuntimeApp, error) {
	return a.app, nil
}

func TestGateSubTool_EnforcesModeAllowList(t *testing.T) {
	e := &Engine{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	guard := &modeGuard{
		allowed:     map[string]struct{}{"filesystem.read": {}},
		label:       "Ask",
		allowedList: "filesystem.read",
	}
	ctx := withModeGuard(context.Background(), guard)

	if out := e.GateSubTool(ctx, ToolInvocation{Name: "filesystem.write", AppID: "a", SessionID: "s"}); out == nil ||
		out.Status != "errored" || !strings.Contains(out.Error, "blocked in mode") {
		t.Fatalf("filesystem.write must be blocked via the meta chokepoint in Ask mode, got %+v", out)
	}

	if out := e.GateSubTool(ctx, ToolInvocation{Name: "filesystem__write", AppID: "a", SessionID: "s"}); out == nil ||
		!strings.Contains(out.Error, "blocked in mode") {
		t.Fatalf("filesystem__write (wire form) must also be blocked, got %+v", out)
	}

	if out := e.GateSubTool(ctx, ToolInvocation{Name: "filesystem.read", AppID: "a", SessionID: "s"}); out != nil {
		t.Errorf("filesystem.read is in Ask mode, must pass, got %+v", out)
	}

	if out := e.GateSubTool(context.Background(), ToolInvocation{Name: "filesystem.write", AppID: "a", SessionID: "s"}); out != nil {
		t.Errorf("no mode guard → no mode block, got %+v", out)
	}
}
