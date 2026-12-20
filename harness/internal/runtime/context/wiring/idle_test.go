package wiring_test

import (
	"context"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/wiring"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

// Toolsets nobody uses any more leave memory; the ones in use stay, and a dropped one comes back on the next turn.
func TestBuildFor_IdleToolsetsAreFreed(t *testing.T) {
	old := wiring.EntryIdle
	wiring.EntryIdle = 40 * time.Millisecond
	t.Cleanup(func() { wiring.EntryIdle = old })
	only := func(name string) []policy.AvailableAction {
		return []policy.AvailableAction{{Module: "filesystem", Action: name, Spec: &tool.Spec{Name: "filesystem." + name, Description: name, RiskLevel: tool.RiskLow}}}
	}
	b := wiring.New(perUserActions{"gone": only("read"), "active": only("write"), "new": only("list")})
	app := approvalBotApp()
	turn := func(user string) {
		t.Helper()
		if _, err := b.BuildFor(context.Background(), runtime.ContextRequest{App: app, Agent: &app.Definition.Agents[0], UserID: user}); err != nil {
			t.Fatal(err)
		}
	}
	turn("gone")
	turn("active")
	time.Sleep(60 * time.Millisecond)
	turn("active")
	turn("new")
	if b.IndexFor("approval-bot", "main", "gone") != nil {
		t.Error("a toolset idle past EntryIdle must leave memory")
	}
	if b.IndexFor("approval-bot", "main", "active") == nil || b.IndexFor("approval-bot", "main", "new") == nil {
		t.Error("toolsets in use must stay")
	}
	turn("gone")
	if b.IndexFor("approval-bot", "main", "gone") == nil {
		t.Error("a freed toolset must be built again on the user's next turn")
	}
}
