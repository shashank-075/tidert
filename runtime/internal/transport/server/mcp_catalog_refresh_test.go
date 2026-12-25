package server

import (
	"context"
	"testing"
	"time"

	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/pkg/module"
)

func TestMCPCatalog_RefreshesStaleToolsInTheBackgroundAndReportsTheChange(t *testing.T) {
	fm := &fakeMCPModule{fakeModule: newFakeModule("mcp"), live: []tool.Spec{{Name: "mcp_acme__get_order", RiskLevel: tool.RiskLow}}}
	reg := module.NewRegistry()
	if err := reg.Register(func() domainmodule.Module { return fm }); err != nil {
		t.Fatal(err)
	}
	if err := reg.Start(context.Background(), "mcp"); err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(1_000_000, 0)
	mc := newMCPCatalog(reg, mcpAppMgr("app1"), nil, nil)
	mc.now = func() time.Time { return clock }
	changed := make(chan string, 1)
	mc.onChange = func(appID string) { changed <- appID }

	if got := len(mc.forApp("app1", "")); got != 1 {
		t.Fatalf("first read: %d actions, want 1", got)
	}
	fm.live = []tool.Spec{{Name: "mcp_acme__get_order", RiskLevel: tool.RiskLow}, {Name: "mcp_acme__delete_order", RiskLevel: tool.RiskHigh}}
	if got := len(mc.forApp("app1", "")); got != 1 {
		t.Fatalf("a fresh entry was refetched: %d actions", got)
	}

	clock = clock.Add(mcpCatalogFresh)
	if got := len(mc.forApp("app1", "")); got != 1 {
		t.Fatalf("a stale entry must be served at once while it refreshes: %d actions", got)
	}
	select {
	case app := <-changed:
		if app != "app1" {
			t.Fatalf("change reported for %q", app)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the new tool was never reported")
	}
	if got := len(mc.forApp("app1", "")); got != 2 {
		t.Fatalf("after the refresh: %d actions, want 2", got)
	}
}

// 2026-12-03 in production: 138 calls to one MCP tool in a turn were refused with « tool spec unavailable … (cannot
// assess risk_level) ». A refresh had found the server unreachable, stored an empty list over the good one, and every
// call of its tools was refused although the agent was still offered them.
func TestMCPCatalog_AServerThatDoesNotAnswerKeepsItsLastTools(t *testing.T) {
	fm := &fakeMCPModule{fakeModule: newFakeModule("mcp"), live: []tool.Spec{{Name: "mcp_acme__get_order", RiskLevel: tool.RiskLow}}}
	reg := module.NewRegistry()
	if err := reg.Register(func() domainmodule.Module { return fm }); err != nil {
		t.Fatal(err)
	}
	if err := reg.Start(context.Background(), "mcp"); err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(1_000_000, 0)
	mc := newMCPCatalog(reg, mcpAppMgr("app1"), nil, nil)
	mc.now = func() time.Time { return clock }
	mc.forApp("app1", "u1")

	fm.live = nil // the server does not answer the listing
	clock = clock.Add(mcpCatalogFresh)
	mc.refresh("app1", "u1", "app1\x00u1")
	if s := mc.lookupSpec("app1", "u1", "mcp_acme", "get_order"); s == nil {
		t.Fatal("one listing the server did not answer removed its tools: every call to them is refused")
	}

	clock = clock.Add(mcpKeepUnreachable + time.Minute) // still unreachable long after: its tools go
	mc.refresh("app1", "u1", "app1\x00u1")
	if s := mc.lookupSpec("app1", "u1", "mcp_acme", "get_order"); s != nil {
		t.Fatal("a server unreachable for long keeps its tools forever")
	}
}

func TestMCPCatalog_AToolMissingFromTheCacheIsLookedUpAgain(t *testing.T) {
	fm := &fakeMCPModule{fakeModule: newFakeModule("mcp")} // first listing: the server does not answer
	reg := module.NewRegistry()
	if err := reg.Register(func() domainmodule.Module { return fm }); err != nil {
		t.Fatal(err)
	}
	if err := reg.Start(context.Background(), "mcp"); err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(1_000_000, 0)
	mc := newMCPCatalog(reg, mcpAppMgr("app1"), nil, nil)
	mc.now = func() time.Time { return clock }
	mc.forApp("app1", "u1")

	fm.live = []tool.Spec{{Name: "mcp_acme__get_order", RiskLevel: tool.RiskLow}} // it answers again
	clock = clock.Add(mcpRelistAfter)
	if s := mc.lookupSpec("app1", "u1", "mcp_acme", "get_order"); s == nil {
		t.Fatal("a call to a tool the cache lacks waits up to two minutes for the background refresh, refused each time")
	}
}

func TestMCPCatalog_AnAnnouncedChangeIsReadAtOnce(t *testing.T) {
	fm := &fakeMCPModule{fakeModule: newFakeModule("mcp"), live: []tool.Spec{{Name: "mcp_acme__get_order", RiskLevel: tool.RiskLow}}}
	reg := module.NewRegistry()
	if err := reg.Register(func() domainmodule.Module { return fm }); err != nil {
		t.Fatal(err)
	}
	if err := reg.Start(context.Background(), "mcp"); err != nil {
		t.Fatal(err)
	}
	mc := newMCPCatalog(reg, mcpAppMgr("app1"), nil, nil)
	changed := make(chan string, 1)
	mc.onChange = func(appID string) { changed <- appID }

	mc.toolsChanged("app1", "nobody")
	mc.forApp("app1", "ada")
	fm.live = []tool.Spec{{Name: "mcp_acme__get_order", RiskLevel: tool.RiskLow}, {Name: "mcp_acme__refund", RiskLevel: tool.RiskHigh}}
	mc.toolsChanged("app1", "ada")
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("the announced change was not read")
	}
	if got := len(mc.forApp("app1", "ada")); got != 2 {
		t.Fatalf("%d actions, want 2", got)
	}
}
