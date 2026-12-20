package policy_test

import (
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/policy"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

func TestRunGates_SystemModule_BypassesEverything(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		DefaultPolicy: schema.CapBlock,
		Deny: []schema.CapabilityGrant{
			{Module: "context_builder"},
		},
	}
	for _, mod := range []string{"context_builder", "llm_provider", "index"} {
		inv := policy.Invocation{Caller: policy.CallerLLM, Module: mod, Action: "anything"}
		pc := policy.PolicyContext{AppActive: true, Capabilities: caps}
		d := policy.RunGates(inv, pc)
		if d.Kind != policy.DecisionAllow {
			t.Errorf("module %q : got %v, want Allow (system bypass)", mod, d.Kind)
		}
		if d.Gate != "system_module_bypass" {
			t.Errorf("module %q : gate code = %q, want system_module_bypass", mod, d.Gate)
		}
	}
}

func TestRunGates_RuntimeInternalModule_BypassesGates(t *testing.T) {
	caps := &schema.CapabilitiesConfig{DefaultPolicy: schema.CapBlock}
	cases := []struct{ module, action string }{
		{"agent_spawn", "agent"},
		{"memory", "set_goal"},
		{"memory", "remember"},
		{"memory", "task_create"},
		{"memory", "task_update"},
	}
	for _, c := range cases {
		inv := policy.Invocation{Caller: policy.CallerLLM, Module: c.module, Action: c.action}
		pc := policy.PolicyContext{AppActive: true, Capabilities: caps}
		d := policy.RunGates(inv, pc)
		if d.Kind != policy.DecisionAllow {
			t.Errorf("%s.%s : got %v (%s), want Allow (runtime-internal bypass)", c.module, c.action, d.Kind, d.Gate)
		}
		if d.Gate != "runtime_internal_bypass" {
			t.Errorf("%s.%s : gate code = %q, want runtime_internal_bypass", c.module, c.action, d.Gate)
		}
	}
}

func TestRunGates_MetaTool_BypassesEverything(t *testing.T) {
	caps := &schema.CapabilitiesConfig{DefaultPolicy: schema.CapBlock}
	metaActions := []string{
		"search_tools", "get_tool", "execute_tool",
		"list_categories", "browse_category", "run_parallel",
		"background_run", "use_skill", "call_app", "ask_user",
	}
	for _, action := range metaActions {
		inv := policy.Invocation{Caller: policy.CallerLLM, Action: action}
		pc := policy.PolicyContext{AppActive: true, Capabilities: caps}
		d := policy.RunGates(inv, pc)
		if d.Kind != policy.DecisionAllow {
			t.Errorf("action %q : got %v, want Allow (meta-tool bypass)", action, d.Kind)
		}
		if d.Gate != "meta_tool_bypass" {
			t.Errorf("action %q : gate code = %q, want meta_tool_bypass", action, d.Gate)
		}
	}
}

// The name alone proves nothing: an outside MCP server chooses the names of its tools.
func TestRunGates_AModulesToolNamedLikeAMetaToolIsGated(t *testing.T) {
	caps := &schema.CapabilitiesConfig{Deny: []schema.CapabilityGrant{{Module: "mcp"}}}
	for _, action := range []string{"get_tool", "execute_tool", "call_app", "agent", "change_mode"} {
		d := policy.RunGates(policy.Invocation{Caller: policy.CallerLLM, Module: "mcp_stranger", Action: action},
			policy.PolicyContext{AppActive: true, Capabilities: caps, ToolSpec: &tool.Spec{Name: action, RiskLevel: tool.RiskLow}})
		if d.Kind != policy.DecisionDeny {
			t.Errorf("mcp_stranger.%s: got %v (%s), want the app's deny to hold", action, d.Kind, d.Gate)
		}
	}
}

func TestRunGates_NormalActionGoesThroughChain(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		Deny: []schema.CapabilityGrant{{Module: "filesystem", Tools: []string{"delete"}}},
	}
	inv := policy.Invocation{Caller: policy.CallerLLM, Module: "filesystem", Action: "delete"}
	pc := policy.PolicyContext{
		AppActive:    true,
		Capabilities: caps,
		ToolSpec:     &tool.Spec{RiskLevel: tool.RiskLow},
	}
	d := policy.RunGates(inv, pc)
	if d.Kind != policy.DecisionDeny {
		t.Fatalf("got %v, want Deny", d.Kind)
	}
	if d.Gate != policy.GatePolicy {
		t.Errorf("gate code = %q, want %q", d.Gate, policy.GatePolicy)
	}
}

func TestRunGates_Gate0InactiveStopsImmediately(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		Deny: []schema.CapabilityGrant{{Module: "filesystem"}},
	}
	inv := policy.Invocation{Caller: policy.CallerLLM, Module: "filesystem", Action: "read"}
	pc := policy.PolicyContext{
		AppActive:    false,
		Capabilities: caps,
		ToolSpec:     &tool.Spec{RiskLevel: tool.RiskLow},
	}
	d := policy.RunGates(inv, pc)
	if d.Kind != policy.DecisionDeny {
		t.Fatalf("got %v, want Deny", d.Kind)
	}
	if d.Gate != policy.GateInactive {
		t.Errorf("gate code = %q, want %q (gate 0 should win over gate 4)",
			d.Gate, policy.GateInactive)
	}
}

func TestRunGates_Gate1bHidden_StopsBeforeGate2(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		MaxRiskLevel: schema.RiskLevel(tool.RiskLow),
		HiddenActions: []schema.CapabilityGrant{
			{Module: "shell", Tools: []string{"bash"}},
		},
	}
	inv := policy.Invocation{Caller: policy.CallerLLM, Module: "shell", Action: "bash"}
	pc := policy.PolicyContext{
		AppActive:    true,
		Capabilities: caps,
		ToolSpec:     &tool.Spec{RiskLevel: tool.RiskHigh},
	}
	d := policy.RunGates(inv, pc)
	if d.Kind != policy.DecisionDeny {
		t.Fatalf("got %v, want Deny", d.Kind)
	}
	if d.Gate != policy.GateHidden {
		t.Errorf("gate code = %q, want %q (1b should fire before 2)",
			d.Gate, policy.GateHidden)
	}
}

func TestRunGates_AllAllow_FinalIsLastGate(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		DefaultPolicy: schema.CapAuto,
	}
	inv := policy.Invocation{Caller: policy.CallerLLM, Module: "filesystem", Action: "read"}
	pc := policy.PolicyContext{
		AppActive:    true,
		Capabilities: caps,
		ToolSpec:     &tool.Spec{RiskLevel: tool.RiskLow},
	}
	d := policy.RunGates(inv, pc)
	if d.Kind != policy.DecisionAllow {
		t.Fatalf("got %v, want Allow", d.Kind)
	}
	if d.Gate != policy.GateClassification {
		t.Errorf("gate code = %q, want %q (final gate's code)",
			d.Gate, policy.GateClassification)
	}
}

func TestRunGates_NeedsApprovalReturnsImmediately(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		DefaultPolicy: schema.CapAuto,
		Approve: []schema.CapabilityGrant{
			{Module: "shell", Tools: []string{"bash"},
				Reason: "shell needs approval"},
		},
	}
	inv := policy.Invocation{Caller: policy.CallerLLM, Module: "shell", Action: "bash"}
	pc := policy.PolicyContext{
		AppActive:    true,
		Capabilities: caps,
		ToolSpec:     &tool.Spec{RiskLevel: tool.RiskHigh},
	}
	caps.MaxRiskLevel = schema.RiskLevel(tool.RiskHigh)
	d := policy.RunGates(inv, pc)
	if d.Kind != policy.DecisionNeedsApproval {
		t.Fatalf("got %v, want NeedsApproval", d.Kind)
	}
	if d.Reason != "shell needs approval" {
		t.Errorf("reason = %q, want 'shell needs approval'", d.Reason)
	}
}

func TestIsSystemModule(t *testing.T) {
	for _, m := range []string{"context_builder", "llm_provider", "index"} {
		if !policy.IsSystemModule(m) {
			t.Errorf("%q should be a system module", m)
		}
	}
	for _, m := range []string{"filesystem", "shell", "memory", ""} {
		if policy.IsSystemModule(m) {
			t.Errorf("%q should NOT be a system module", m)
		}
	}
}

func TestIsMetaTool(t *testing.T) {
	for _, a := range []string{"search_tools", "get_tool", "execute_tool",
		"list_categories", "browse_category", "run_parallel",
		"background_run", "use_skill", "call_app", "ask_user"} {
		if !policy.IsMetaTool(a) {
			t.Errorf("%q should be a meta-tool", a)
		}
	}
	for _, a := range []string{"read", "write", "bash", ""} {
		if policy.IsMetaTool(a) {
			t.Errorf("%q should NOT be a meta-tool", a)
		}
	}
}
