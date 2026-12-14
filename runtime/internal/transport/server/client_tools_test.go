package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/policy/approval"
)

type clientToolApps struct {
	appmgr.Manager
	tools []schema.ClientTool
}

func (a clientToolApps) Get(context.Context, string) (*appmgr.RuntimeApp, error) {
	return &appmgr.RuntimeApp{Definition: &schema.AppDefinition{UI: &schema.UIBlock{ClientTools: a.tools}}}, nil
}

func TestClientToolBridge(t *testing.T) {
	bus, _ := newCompactorTestBusWithPaths(t)
	reg := approval.NewRegistry()
	b := &clientToolBridge{store: bus, reg: reg, apps: clientToolApps{tools: []schema.ClientTool{
		{Name: "add_to_cart", Description: "Add to cart", Timeout: 1},
		{Name: "show_products", Description: "Show products", Display: true},
	}}}
	ctx := context.Background()

	if _, err := b.RunClientTool(ctx, harness.ClientToolRequest{SessionID: "s1", AppID: "a", Name: "wipe_everything"}); err == nil {
		t.Fatal("an undeclared tool must be refused")
	}

	res, err := b.RunClientTool(ctx, harness.ClientToolRequest{SessionID: "s1", AppID: "a", Name: "show_products"})
	if err != nil || !res.Shown {
		t.Fatalf("display tool must return at once: %+v %v", res, err)
	}

	// The app answers: the request lands on the ROOT conversation of a sub-agent.
	answer := func(sid string, approve bool, reason string) {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if st, err := bus.State(sid); err == nil && st != nil {
				st.RLock()
				var id string
				for k, ap := range st.Approvals {
					if ap.Kind == "client_tool" && ap.Status == "pending" {
						id = k
						if ap.ToolName != "add_to_cart" {
							t.Errorf("the interface is told which tool to run, got %q", ap.ToolName)
						}
						if sid == "root-1" && ap.ToolParams["sku"] != "X" {
							t.Errorf("the interface gets the tool's parameters, got %v", ap.ToolParams)
						}
					}
				}
				st.RUnlock()
				if id != "" {
					r := approval.ResultApproved
					if !approve {
						r = approval.ResultDenied
					}
					reg.Resolve(id, approval.Resolution{Result: r, Reason: reason})
					return
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Errorf("no client_tool request on %s", sid)
	}

	go answer("root-1", true, `{"cart":3}`)
	res, err = b.RunClientTool(ctx, harness.ClientToolRequest{SessionID: "root-1::agent::helper#1", AppID: "a", Name: "add_to_cart", Args: map[string]any{"sku": "X"}})
	if err != nil || res.Failed || res.Output != `{"cart":3}` {
		t.Fatalf("approved result: %+v %v", res, err)
	}

	go answer("s2", false, "out of stock")
	res, err = b.RunClientTool(ctx, harness.ClientToolRequest{SessionID: "s2", AppID: "a", Name: "add_to_cart"})
	if err != nil || !res.Failed || res.Output != "out of stock" {
		t.Fatalf("denied result: %+v %v", res, err)
	}

	res, err = b.RunClientTool(ctx, harness.ClientToolRequest{SessionID: "s3", AppID: "a", Name: "add_to_cart"})
	if err != nil || !res.Failed || !strings.Contains(res.Output, "did not answer") {
		t.Fatalf("timeout result: %+v %v", res, err)
	}
}
