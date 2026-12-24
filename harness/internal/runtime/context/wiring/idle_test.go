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
	if n := len(b.CacheDebug()); n != 2 {
		t.Errorf("a toolset idle past EntryIdle must leave memory: %d kept, want 2", n)
	}
	if b.IndexFor("approval-bot", "main", "active") == nil || b.IndexFor("approval-bot", "main", "new") == nil {
		t.Error("toolsets in use must stay")
	}
	turn("gone")
	if b.IndexFor("approval-bot", "main", "gone") == nil {
		t.Error("a freed toolset must be built again on the user's next turn")
	}
}

// A user's MCP server that lists other tools while a turn runs changes the user's toolset. The agent must still find
// its tools in that same turn, the new ones included, and never another user's.
func TestIndexFor_ToolsetChangedDuringATurn(t *testing.T) {
	tools := func(names ...string) []policy.AvailableAction {
		out := make([]policy.AvailableAction, 0, len(names))
		for _, name := range names {
			out = append(out, policy.AvailableAction{Module: "filesystem", Action: name, Spec: &tool.Spec{Name: "filesystem." + name, Description: name, RiskLevel: tool.RiskLow}})
		}
		return out
	}
	actions := perUserActions{"ana": tools("read"), "bob": tools("list")}
	b := wiring.New(actions)
	app := approvalBotApp()
	for _, user := range []string{"ana", "bob"} {
		if _, err := b.BuildFor(context.Background(), runtime.ContextRequest{App: app, Agent: &app.Definition.Agents[0], UserID: user}); err != nil {
			t.Fatal(err)
		}
	}
	actions["ana"] = tools("read", "write")
	idx := b.IndexFor("approval-bot", "main", "ana")
	if idx == nil {
		t.Fatal("the agent lost its tool index because the user's tools changed during the turn")
	}
	if _, ok := idx.Tools["filesystem.write"]; !ok {
		t.Error("the tool that appeared during the turn is not in the index")
	}
	if _, ok := idx.Tools["filesystem.list"]; ok {
		t.Error("another user's tool is in the index")
	}
	builds := b.ArtifactBuilds()
	if b.IndexFor("approval-bot", "main", "ana") != idx || b.ArtifactBuilds() != builds {
		t.Error("the changed toolset must be built once")
	}
}
