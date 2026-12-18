package server

import (
	"context"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/platform/config"
)

func TestOperatorOwner_AnAgentWithoutOwnerRunsAsLocalOnlyWithoutAuthentication(t *testing.T) {
	apps := &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"bundled": {Meta: &appmgr.App{AppID: "bundled"}}}}
	cfg := &config.Config{}
	d := &Daemon{appMgr: apps, cfg: cfg}
	if got := d.operatorOwner(context.Background(), []string{"bundled"}); got != "local" {
		t.Fatalf("without authentication an ownerless agent runs for the single local user, got %q", got)
	}
	cfg.Auth.Enabled = true
	if got := d.operatorOwner(context.Background(), []string{"bundled"}); got != "" {
		t.Fatalf("with authentication an ownerless agent must be refused, got owner %q", got)
	}
}
