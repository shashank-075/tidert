package policy_test

import (
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/policy"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

func TestRunGates_RateLimitAppliesToActionsThatNeedApproval(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		DefaultPolicy: schema.CapAuto,
		MaxRiskLevel:  "high",
		Approve:       []schema.CapabilityGrant{{Module: "bash", Actions: []string{"run"}}},
		RateLimits:    map[string]int{"bash.run": 1},
	}
	pc := policy.PolicyContext{
		AppActive:    true,
		Capabilities: caps,
		ToolSpec:     &tool.Spec{RiskLevel: tool.RiskHigh},
		RateLimiter:  policy.NewRateLimiter(caps.RateLimits),
	}
	inv := policy.Invocation{Caller: policy.CallerLLM, Module: "bash", Action: "run"}
	if d := policy.RunGates(inv, pc); d.Kind != policy.DecisionNeedsApproval {
		t.Fatalf("first call: %v, want an approval", d.Kind)
	}
	if d := policy.RunGates(inv, pc); d.Kind != policy.DecisionDeny || d.Gate != policy.GateRateLimit {
		t.Fatalf("second call within the minute: %v at %q, want denied by the rate limit", d.Kind, d.Gate)
	}
}
