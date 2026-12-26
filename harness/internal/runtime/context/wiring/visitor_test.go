package wiring_test

import (
	"context"
	"strings"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/wiring"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
)

func TestBuildFor_AVisitorSeesOnlyTheFunctionsListedForThem(t *testing.T) {
	b := wiring.New(&staticActions{byApp: map[string][]policy.AvailableAction{}})
	b.AppFunctions = func(string, string) []llm.ToolSpec {
		return []llm.ToolSpec{{Name: "context_builder__fn_quote"}, {Name: "context_builder__fn_payout"}}
	}
	b.Visitor = func(userID string) bool { return userID == "eu_stranger" }
	app := &appmgr.RuntimeApp{
		Meta: &appmgr.App{AppID: "shop", Enabled: true}, BundleDir: "/bundle",
		Definition: &schema.AppDefinition{Tools: &schema.ToolsBlock{Capabilities: &schema.CapabilitiesConfig{DefaultPolicy: schema.CapAuto}}},
	}
	names := func(user string) string {
		t.Helper()
		res, err := b.BuildFor(context.Background(), runtime.ContextRequest{App: app, Agent: &schema.Agent{ID: "main"}, UserID: user})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, s := range res.Tools {
			out = append(out, s.Name)
		}
		return strings.Join(out, " ")
	}
	if got := names("eu_stranger"); !strings.Contains(got, "fn_payout") {
		t.Fatalf("without a list nothing changes: %s", got)
	}
	app.Definition.Tools.Capabilities.Visitors = &schema.VisitorTools{Functions: []string{"quote"}}
	if got := names("eu_stranger"); !strings.Contains(got, "fn_quote") || strings.Contains(got, "fn_payout") {
		t.Fatalf("a visitor's agent sees %s", got)
	}
	if got := names("eu_ana"); !strings.Contains(got, "fn_payout") {
		t.Fatalf("the user's own agent sees %s", got)
	}
}
