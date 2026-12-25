package server

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
)

func TestV1Connectors_ATokenDepositedByTheServerConnectsAndDisconnects(t *testing.T) {
	x := newV1Harness(t)
	if err := x.d.gdb.AutoMigrate(&models.Credential{}); err != nil {
		t.Fatal(err)
	}
	sealer, err := mcpoauth.NewSealer(filepath.Join(t.TempDir(), "key"))
	if err != nil {
		t.Fatal(err)
	}
	x.d.mcpOAuth = mcpoauth.NewService(x.d.gdb, sealer)
	def := &schema.AppDefinition{Tools: &schema.ToolsBlock{Modules: map[string]schema.ModuleBlock{"mcp": {Config: map[string]any{
		"servers": map[string]any{"crm": map[string]any{"url": "https://crm.example.com/mcp", "auth": map[string]any{"type": schema.MCPAuthHostToken}}},
	}}}}}
	apps := skillApps{&fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"shop": {Definition: def}}}}
	x.d.appMgr = apps
	x.d.mcpCatalog = newMCPCatalog(nil, apps, x.d.mcpOAuth, nil)

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)
	if rec, out := x.do(t, "PUT", "/v1/users/claire", map[string]string{"Authorization": "Bearer " + sk}, `{}`); rec.Code != http.StatusCreated {
		t.Fatalf("user: %d %v", rec.Code, out)
	}
	server := map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "claire"}

	rec, out := x.do(t, "GET", "/v1/agents/shop/connectors", server, "")
	data, _ := out["data"].([]any)
	if rec.Code != http.StatusOK || len(data) != 1 || data[0].(map[string]any)["status"] != "disconnected" || data[0].(map[string]any)["mode"] != "token_deposit" {
		t.Fatalf("list before: %d %v", rec.Code, out)
	}
	if rec, out = x.do(t, "POST", "/v1/agents/shop/connectors/crm/connect", server, `{}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a token_deposit connector without a token: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "POST", "/v1/agents/shop/connectors/crm/connect", server, `{"access_token":"crm-token-claire","expires_in":3600}`)
	if rec.Code != http.StatusOK || out["status"] != "connected" {
		t.Fatalf("deposit: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "GET", "/v1/agents/shop/connectors", server, "")
	if data, _ = out["data"].([]any); rec.Code != http.StatusOK || data[0].(map[string]any)["status"] != "connected" {
		t.Fatalf("list after: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "DELETE", "/v1/agents/shop/connectors/crm", server, "")
	if rec.Code != http.StatusOK || out["status"] != "disconnected" || out["deleted"] != true {
		t.Fatalf("disconnect: %d %v", rec.Code, out)
	}
}
