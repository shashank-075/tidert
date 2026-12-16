package server

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/policy"
	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/mcpservers"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/pkg/module"
)

type fakeMCPModule struct {
	*fakeModule
	live []tool.Spec
}

func (f *fakeMCPModule) LiveTools(context.Context) []tool.Spec { return f.live }

// spyMCPModule records exactly what fetch() handed the real "mcp" module -
// the config it merged and the identity it stamped - so a test can assert on
// the glue itself without re-testing resolveFromManaged (already covered by
// internal/infrastructure/modules/mcp/resolve_managed_test.go).
type spyMCPModule struct {
	*fakeModule
	gotConfig   map[string]any
	gotIdentity tool.Identity
}

func (f *spyMCPModule) LiveTools(ctx context.Context) []tool.Spec {
	f.gotConfig = module.ModuleConfigFrom(ctx)
	f.gotIdentity, _ = tool.IdentityFromContext(ctx)
	return nil
}

func mcpAppMgr(appID string) *fakeAppMgr {
	return &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{
		appID: {
			Meta: &appmgr.App{AppID: appID, Enabled: true},
			Definition: &schema.AppDefinition{
				App: schema.AppMeta{AppID: appID, Name: appID, Version: "1.0"},
				Tools: &schema.ToolsBlock{Modules: map[string]schema.ModuleBlock{
					"mcp": {Config: map[string]any{"servers": map[string]any{}}},
				}},
			},
		},
	}}
}

func mcpRegistry(t *testing.T, live []tool.Spec) *module.Registry {
	t.Helper()
	reg := module.NewRegistry()
	fm := &fakeMCPModule{fakeModule: newFakeModule("mcp"), live: live}
	if err := reg.Register(func() domainmodule.Module { return fm }); err != nil {
		t.Fatalf("register mcp: %v", err)
	}
	if err := reg.Start(context.Background(), "mcp"); err != nil {
		t.Fatalf("start mcp: %v", err)
	}
	return reg
}

func TestMCPCatalog_MaterializesNativeActions(t *testing.T) {
	live := []tool.Spec{
		{Name: "mcp_github__create_issue", RiskLevel: tool.RiskHigh, Tags: []string{"mcp", "github"}},
		{Name: "mcp_github__list_issues", RiskLevel: tool.RiskLow},
		{Name: "mcp_google_calendar__list_events", RiskLevel: tool.RiskLow},
	}
	mc := newMCPCatalog(mcpRegistry(t, live), mcpAppMgr("app1"), nil, nil)

	actions := mc.forApp("app1", "")
	got := map[string]tool.RiskLevel{}
	for _, a := range actions {
		if a.Spec == nil {
			t.Fatalf("action %s/%s has nil spec", a.Module, a.Action)
		}
		got[a.Module+"|"+a.Action+"|"+a.Spec.Name] = a.Spec.RiskLevel
	}

	want := map[string]tool.RiskLevel{
		"mcp_github|create_issue|mcp_github.create_issue":                 tool.RiskHigh,
		"mcp_github|list_issues|mcp_github.list_issues":                   tool.RiskLow,
		"mcp_google_calendar|list_events|mcp_google_calendar.list_events": tool.RiskLow,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d actions, want %d: %v", len(got), len(want), got)
	}
	for k, risk := range want {
		if got[k] != risk {
			t.Errorf("%s: risk %q, want %q", k, got[k], risk)
		}
	}
}

func TestMCPCatalog_LookupSpecForGates(t *testing.T) {
	live := []tool.Spec{{Name: "mcp_github__delete_repo", RiskLevel: tool.RiskHigh, Irreversible: true}}
	mc := newMCPCatalog(mcpRegistry(t, live), mcpAppMgr("app1"), nil, nil)
	mc.forApp("app1", "")

	spec := mc.lookupSpec("app1", "", "mcp_github", "delete_repo")
	if spec == nil {
		t.Fatal("lookupSpec must resolve an MCP tool spec (else gates fail closed)")
	}
	if spec.RiskLevel != tool.RiskHigh || !spec.Irreversible {
		t.Errorf("spec wrong: %+v", spec)
	}
	if mc.lookupSpec("app1", "", "mcp_github", "ghost") != nil {
		t.Error("unknown action must return nil")
	}
}

func TestMCPCatalog_NoMCPDeclared(t *testing.T) {
	live := []tool.Spec{{Name: "mcp_github__list", RiskLevel: tool.RiskLow}}
	mc := newMCPCatalog(mcpRegistry(t, live), &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{
		"app2": appWithModules("app2", "filesystem"),
	}}, nil, nil)
	if a := mc.forApp("app2", ""); len(a) != 0 {
		t.Fatalf("app without mcp must get no MCP actions, got %v", a)
	}
}

func newTestManagedStore(t *testing.T) *mcpservers.Store {
	t.Helper()
	gdb, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "mcp.sqlite")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(gdb); err != nil {
		t.Fatal(err)
	}
	return mcpservers.NewStore(gdb, nil)
}

// Regression: fetch() used to build tool.Identity without UserID, so
// mcp.Module.resolveFromManaged (gated on callerUserID(ctx) != "") could
// never fire even for a bare-referenced server id - the per-user managed
// vault lookup was dead code from the discovery path. Also proves a
// managed server absent from the app's own static config now reaches the
// module as a bare entry, the exact shape resolveServer treats as "try the
// caller's vault first".
func TestMCPCatalog_MergesManagedServersAndStampsUserID(t *testing.T) {
	const userID = "e2e-user"
	store := newTestManagedStore(t)
	if _, err := store.Install(t.Context(), userID, mcpservers.Spec{
		ServerID: "my-notion", Transport: "stdio", Command: "notion-mcp",
	}); err != nil {
		t.Fatalf("install managed server: %v", err)
	}

	reg := module.NewRegistry()
	spy := &spyMCPModule{fakeModule: newFakeModule("mcp")}
	if err := reg.Register(func() domainmodule.Module { return spy }); err != nil {
		t.Fatalf("register mcp: %v", err)
	}
	if err := reg.Start(context.Background(), "mcp"); err != nil {
		t.Fatalf("start mcp: %v", err)
	}

	mc := newMCPCatalog(reg, mcpAppMgr("app1"), nil, store)
	mc.forApp("app1", userID)

	if spy.gotIdentity.UserID != userID {
		t.Fatalf("identity.UserID = %q, want %q - resolveFromManaged can never fire without this", spy.gotIdentity.UserID, userID)
	}
	servers, ok := spy.gotConfig["servers"].(map[string]any)
	if !ok {
		t.Fatalf("cfg[servers] = %#v, want a map", spy.gotConfig["servers"])
	}
	sc, ok := servers["my-notion"]
	if !ok {
		t.Fatalf("servers = %+v, want the managed server merged in under its id", servers)
	}
	bare, ok := sc.(map[string]any)
	if !ok || len(bare) != 0 {
		t.Fatalf("servers[my-notion] = %#v, want a bare {} entry (so resolveServer tries the managed vault)", sc)
	}
}

// A server the app.yaml already declares explicitly must never be
// silently overridden by a same-id managed install - the developer's own
// connection details win.
func TestMCPCatalog_StaticDeclarationWinsOverManaged(t *testing.T) {
	const userID = "e2e-user"
	store := newTestManagedStore(t)
	if _, err := store.Install(t.Context(), userID, mcpservers.Spec{
		ServerID: "github", Transport: "stdio", Command: "user-own-github-server",
	}); err != nil {
		t.Fatalf("install managed server: %v", err)
	}

	reg := module.NewRegistry()
	spy := &spyMCPModule{fakeModule: newFakeModule("mcp")}
	if err := reg.Register(func() domainmodule.Module { return spy }); err != nil {
		t.Fatalf("register mcp: %v", err)
	}
	if err := reg.Start(context.Background(), "mcp"); err != nil {
		t.Fatalf("start mcp: %v", err)
	}

	appMgr := &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{
		"app1": {
			Meta: &appmgr.App{AppID: "app1", Enabled: true},
			Definition: &schema.AppDefinition{
				App: schema.AppMeta{AppID: "app1", Name: "app1", Version: "1.0"},
				Tools: &schema.ToolsBlock{Modules: map[string]schema.ModuleBlock{
					"mcp": {Config: map[string]any{"servers": map[string]any{
						"github": map[string]any{"command": "app-declared-github-server"},
					}}},
				}},
			},
		},
	}}

	mc := newMCPCatalog(reg, appMgr, nil, store)
	mc.forApp("app1", userID)

	servers, ok := spy.gotConfig["servers"].(map[string]any)
	if !ok {
		t.Fatalf("cfg[servers] = %#v, want a map", spy.gotConfig["servers"])
	}
	sc, ok := servers["github"].(map[string]any)
	if !ok {
		t.Fatalf("servers[github] = %#v, want the app's own declaration", servers["github"])
	}
	if sc["command"] != "app-declared-github-server" {
		t.Fatalf("servers[github].command = %v, want the app's own command untouched by the managed install", sc["command"])
	}
}

// Without a userID (e.g. an unauthenticated discovery call) managed servers
// must never leak in, and the cache must never mix results across users.
func TestMCPCatalog_NoUserIDNeverMergesManaged(t *testing.T) {
	store := newTestManagedStore(t)
	if _, err := store.Install(t.Context(), "some-user", mcpservers.Spec{
		ServerID: "my-notion", Transport: "stdio", Command: "notion-mcp",
	}); err != nil {
		t.Fatalf("install managed server: %v", err)
	}

	reg := module.NewRegistry()
	spy := &spyMCPModule{fakeModule: newFakeModule("mcp")}
	if err := reg.Register(func() domainmodule.Module { return spy }); err != nil {
		t.Fatalf("register mcp: %v", err)
	}
	if err := reg.Start(context.Background(), "mcp"); err != nil {
		t.Fatalf("start mcp: %v", err)
	}

	mc := newMCPCatalog(reg, mcpAppMgr("app1"), nil, store)
	mc.forApp("app1", "")

	if spy.gotConfig != nil {
		if servers, ok := spy.gotConfig["servers"].(map[string]any); ok {
			if _, leaked := servers["my-notion"]; leaked {
				t.Fatal("a managed server must never appear for an anonymous/no-userID discovery call")
			}
		}
	}
}

// The per-app/per-user cache must not let one user's managed servers leak
// into another user's view of the same app.
func TestMCPCatalog_CacheDoesNotLeakBetweenUsers(t *testing.T) {
	store := newTestManagedStore(t)
	if _, err := store.Install(t.Context(), "user-a", mcpservers.Spec{
		ServerID: "my-notion", Transport: "stdio", Command: "notion-mcp",
	}); err != nil {
		t.Fatalf("install managed server: %v", err)
	}

	reg := module.NewRegistry()
	spy := &spyMCPModule{fakeModule: newFakeModule("mcp")}
	if err := reg.Register(func() domainmodule.Module { return spy }); err != nil {
		t.Fatalf("register mcp: %v", err)
	}
	if err := reg.Start(context.Background(), "mcp"); err != nil {
		t.Fatalf("start mcp: %v", err)
	}

	mc := newMCPCatalog(reg, mcpAppMgr("app1"), nil, store)
	mc.forApp("app1", "user-a")
	aServers, _ := spy.gotConfig["servers"].(map[string]any)
	if _, ok := aServers["my-notion"]; !ok {
		t.Fatal("user-a must see their own managed server")
	}

	mc.forApp("app1", "user-b")
	bServers, _ := spy.gotConfig["servers"].(map[string]any)
	if _, leaked := bServers["my-notion"]; leaked {
		t.Fatal("user-b must never see user-a's managed server via a shared cache entry")
	}
}

func TestMCPCatalog_AnotherAppDoesNotDecideTheRiskOfATool(t *testing.T) {
	mc := newMCPCatalog(nil, nil, nil, nil)
	for app, risk := range map[string]tool.RiskLevel{"app1": tool.RiskHigh, "app2": tool.RiskLow} {
		mc.store(app+"\x00anna", []policy.AvailableAction{{Module: "mcp_host", Action: "pay", Spec: &tool.Spec{Name: "mcp_host.pay", RiskLevel: risk}}})
	}
	mc.registry = mcpRegistry(t, nil)
	if got := mc.lookupSpec("app1", "anna", "mcp_host", "pay"); got == nil || got.RiskLevel != tool.RiskHigh {
		t.Errorf("app1's tool keeps its own risk: %+v", got)
	}
	if got := mc.lookupSpec("app2", "anna", "mcp_host", "pay"); got == nil || got.RiskLevel != tool.RiskLow {
		t.Errorf("app2's tool keeps its own risk: %+v", got)
	}
}
