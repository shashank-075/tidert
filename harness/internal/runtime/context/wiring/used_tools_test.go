package wiring_test

import (
	"context"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/wiring"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
)

// A focused agent gets back, on every later turn, the tools its conversation already ran: it does not search for
// them again. Tools the user may no longer reach stay out, and the focus budget still holds.
func TestBuildFor_FocusedOffersAgainTheToolsTheConversationUsed(t *testing.T) {
	mk := func(name string) policy.AvailableAction {
		return policy.AvailableAction{Module: "billing", Action: name, Spec: &tool.Spec{
			Name: "billing." + name, Description: "Use when the user asks for " + name, RiskLevel: tool.RiskLow,
		}}
	}
	all := []policy.AvailableAction{mk("list_invoices"), mk("void_invoice"), mk("record_payment")}
	b := wiring.New(perUserActions{"owner": all, "member": all[:1]})
	focusApp := func(budget int) *appmgr.RuntimeApp {
		app := approvalBotApp()
		app.Definition.Runtime = &schema.RuntimeBlock{ToolInjection: "focused", ToolFocus: &schema.ToolFocus{Core: []string{"billing.list_invoices"}, Budget: budget}}
		return app
	}
	offered := func(app *appmgr.RuntimeApp, user string, used ...string) (map[string]bool, []string) {
		t.Helper()
		res, err := b.BuildFor(context.Background(), runtime.ContextRequest{App: app, Agent: &app.Definition.Agents[0], UserID: user, UsedTools: used})
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]bool{}
		for _, s := range res.Tools {
			names[toolname.Canonicalize(s.Name)] = true
		}
		return names, res.UnknownFocus
	}

	if got, _ := offered(focusApp(10000), "owner"); got["billing.void_invoice"] {
		t.Fatal("a tool nobody used must be one search away, not offered")
	}
	got, unknown := offered(focusApp(10000), "owner", "billing.void_invoice", "billing.removed_tool")
	if !got["billing.void_invoice"] || !got["billing.list_invoices"] || got["billing.record_payment"] {
		t.Fatalf("offered %v: want the core tool and the one already used", got)
	}
	if len(unknown) != 0 {
		t.Errorf("a tool that no longer exists is dropped without a report, got %v", unknown)
	}
	if got, _ := offered(focusApp(10000), "member", "billing.void_invoice"); got["billing.void_invoice"] {
		t.Fatal("a used tool the user may no longer reach came back")
	}
	if got, _ := offered(focusApp(1), "owner", "billing.void_invoice"); got["billing.void_invoice"] || !got["billing.list_invoices"] {
		t.Fatal("the focus budget bounds the kept tools, never the core ones")
	}
}
