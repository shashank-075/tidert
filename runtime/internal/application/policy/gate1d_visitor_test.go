package policy_test

import (
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/policy"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

func TestAVisitorGetsOnlyTheToolsListedForThem(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		DefaultPolicy: schema.CapAuto,
		Visitors:      &schema.VisitorTools{Allow: []schema.CapabilityGrant{grant("mcp", "free_slots"), grant("web")}, Functions: []string{"quote"}},
	}
	for _, c := range []struct {
		module, action string
		visitor        bool
		want           policy.DecisionKind
	}{
		{"mcp_shop", "free_slots", true, policy.DecisionAllow},
		{"web", "fetch", true, policy.DecisionAllow},
		{"mcp_shop", "refund", true, policy.DecisionDeny},
		{"connector", "gmail_send", true, policy.DecisionDeny},
		{"mcp_shop", "refund", false, policy.DecisionAllow},
		{"context_builder", "ask_user", true, policy.DecisionAllow},
		{"context_builder", "fn_quote", true, policy.DecisionAllow},
		{"context_builder", "fn_payout", true, policy.DecisionDeny},
		{"context_builder", "fn_payout", false, policy.DecisionAllow},
		{"", "search_tools", true, policy.DecisionAllow},
	} {
		got := policy.RunGates(policy.Invocation{Caller: policy.CallerLLM, Module: c.module, Action: c.action}, policy.PolicyContext{AppActive: true, Capabilities: caps, Visitor: c.visitor, ToolSpec: &tool.Spec{RiskLevel: tool.RiskLow}})
		if got.Kind != c.want {
			t.Errorf("%+v: %+v", c, got)
		}
	}
	// An empty list is a list: nothing is run for a visitor. No list is no limit, and lends nothing.
	none := &schema.CapabilitiesConfig{DefaultPolicy: schema.CapAuto, Visitors: &schema.VisitorTools{}}
	if policy.VisitorMay(none, "web", "fetch") || !policy.VisitorMay(&schema.CapabilitiesConfig{}, "web", "fetch") {
		t.Error("an empty list and no list are not the same")
	}
	for _, c := range []struct {
		caps         *schema.CapabilitiesConfig
		server, tool string
		want         bool
	}{
		{caps, "shop", "free_slots", true}, {caps, "shop", "refund", false}, {caps, "shop", "", true},
		{none, "shop", "", false}, {&schema.CapabilitiesConfig{}, "shop", "free_slots", false}, {nil, "shop", "", false},
	} {
		if got := policy.LentToVisitor(c.caps, c.server, c.tool); got != c.want {
			t.Errorf("lent %s.%s: %v", c.server, c.tool, got)
		}
	}
}
