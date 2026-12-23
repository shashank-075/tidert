package server

import (
	"context"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/platform/hostenv"
)

type ownedAppGetter struct{ owner string }

func (g ownedAppGetter) Get(_ context.Context, appID string) (*appmgr.RuntimeApp, error) {
	return &appmgr.RuntimeApp{
		Meta: &appmgr.App{AppID: appID, OwnerUserID: g.owner},
		Definition: &schema.AppDefinition{Tools: &schema.ToolsBlock{Modules: map[string]schema.ModuleBlock{
			"mcp": {Config: map[string]any{"servers": map[string]any{"shop": map[string]any{
				"env": map[string]any{"SHOP_TOKEN": "{{secret.SHOP_TOKEN}}"},
			}}}},
		}}},
	}, nil
}

func shopToken(cfg map[string]any) any {
	return cfg["servers"].(map[string]any)["shop"].(map[string]any)["env"].(map[string]any)["SHOP_TOKEN"]
}

func TestModuleConfigSecretsResolveUserThenOwnerThenEnv(t *testing.T) {
	store := newSecretStore()
	src := appModuleConfigSource{apps: ownedAppGetter{owner: "owner"}, secrets: store}
	token := func(user string) any { return shopToken(src.ModuleConfig("shop", user, "mcp")) }

	if got := token("end-user"); got != "{{secret.SHOP_TOKEN}}" {
		t.Fatalf("nothing set anywhere: got %v", got)
	}
	hostenv.Allow(false, []string{"SHOP_TOKEN"})
	t.Cleanup(func() { hostenv.Allow(false, nil) })
	t.Setenv("SHOP_TOKEN", "from-env")
	if got := token("end-user"); got != "from-env" {
		t.Fatalf("the daemon's environment comes last: got %v", got)
	}
	store.set("owner", "shop", "SHOP_TOKEN", "from-owner")
	if got := token("end-user"); got != "from-owner" {
		t.Fatalf("an end user gets the value the app's owner set: got %v", got)
	}
	store.set("end-user", "shop", "SHOP_TOKEN", "from-user")
	if got := token("end-user"); got != "from-user" {
		t.Fatalf("the user's own value wins: got %v", got)
	}
	store.set("other", "shop", "SHOP_TOKEN", "from-other")
	if got := token("third-user"); got != "from-owner" {
		t.Fatalf("another user's value must never be used: got %v", got)
	}
	if got := token(""); got != "from-owner" && got != "from-user" && got != "from-other" {
		t.Fatalf("no user: some stored value of the app is used: got %v", got)
	}
}
