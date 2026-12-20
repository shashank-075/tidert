package server

import (
	"context"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

func TestVisitorModelChoice_OnlyAModelTheV1SurfaceCheckedAndTheAgentOffers(t *testing.T) {
	def := &schema.AppDefinition{Agents: []schema.Agent{{ID: "main", Brain: schema.Brain{Model: "cheap", Models: []string{"cheap", "premium"}}}}}
	d := &Daemon{appMgr: &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"shop": {Definition: def}}}}
	plain := context.Background()
	checked := withCheckedModel(plain)
	if got := d.visitorModelChoice(plain, "shop", "premium"); got != "" {
		t.Fatalf("a widget visitor chose the model %q", got)
	}
	if got := d.visitorModelChoice(checked, "shop", "premium"); got != "premium" {
		t.Fatalf("a model the v1 surface checked was dropped: %q", got)
	}
	if got := d.visitorModelChoice(checked, "shop", "not-offered"); got != "" {
		t.Fatalf("a model the agent does not offer was kept: %q", got)
	}
}
