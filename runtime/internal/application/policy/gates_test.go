package policy_test

import (
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/policy"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

func mk(caller policy.CallerKind, module, action string) policy.Invocation {
	return policy.Invocation{
		Caller:    caller,
		AppID:     "test-app",
		AgentID:   "main",
		SessionID: "sess-1",
		UserID:    "user-1",
		Module:    module,
		Action:    action,
	}
}

func ctx(appActive bool, caps *schema.CapabilitiesConfig, spec *tool.Spec) policy.PolicyContext {
	return policy.PolicyContext{
		AppActive:    appActive,
		Capabilities: caps,
		AgentModules: nil,
		ToolSpec:     spec,
	}
}

func TestGate0_AppActive_Allow(t *testing.T) {
	for _, c := range []policy.CallerKind{
		policy.CallerLLM, policy.CallerHook, policy.CallerSetup,
		policy.CallerChannel, policy.CallerInternal,
	} {
		d := policy.Gate0Inactive(mk(c, "filesystem", "read"), ctx(true, nil, nil))
		if d.Kind != policy.DecisionAllow {
			t.Errorf("caller=%v active=true : got %v, want Allow", c, d.Kind)
		}
		if d.Gate != policy.GateInactive {
			t.Errorf("caller=%v : gate code = %q, want %q", c, d.Gate, policy.GateInactive)
		}
	}
}

func TestGate0_AppInactive_DenyForAllCallers(t *testing.T) {
	for _, c := range []policy.CallerKind{
		policy.CallerLLM, policy.CallerHook, policy.CallerSetup,
		policy.CallerChannel, policy.CallerInternal,
	} {
		d := policy.Gate0Inactive(mk(c, "filesystem", "read"), ctx(false, nil, nil))
		if d.Kind != policy.DecisionDeny {
			t.Errorf("caller=%v active=false : got %v, want Deny", c, d.Kind)
		}
		if d.Gate != policy.GateInactive {
			t.Errorf("gate code = %q, want %q", d.Gate, policy.GateInactive)
		}
		if d.Reason == "" {
			t.Errorf("caller=%v : empty Reason on Deny", c)
		}
	}
}

func TestGate1a_NonLLMCaller_Bypass(t *testing.T) {
	pc := ctx(true, nil, nil)
	pc.AgentModules = map[string]agentModuleAccessHelper{}
	for _, c := range []policy.CallerKind{
		policy.CallerHook, policy.CallerSetup, policy.CallerChannel, policy.CallerInternal,
	} {
		d := policy.Gate1aModule(mk(c, "filesystem", "read"), pc)
		if d.Kind != policy.DecisionAllow {
			t.Errorf("caller=%v : got %v, want Allow (non-LLM should bypass)", c, d.Kind)
		}
	}
}

func TestGate1a_LLMCaller_NoRestriction_Allow(t *testing.T) {
	d := policy.Gate1aModule(mk(policy.CallerLLM, "filesystem", "read"), ctx(true, nil, nil))
	if d.Kind != policy.DecisionAllow {
		t.Fatalf("got %v, want Allow", d.Kind)
	}
}

func TestGate1a_LLMCaller_ModuleNotInSubset_Deny(t *testing.T) {
	pc := ctx(true, nil, nil)
	pc.AgentModules = map[string]agentModuleAccessHelper{
		"memory": {AllActions: true},
	}
	d := policy.Gate1aModule(mk(policy.CallerLLM, "filesystem", "read"), pc)
	if d.Kind != policy.DecisionDeny {
		t.Fatalf("got %v, want Deny (filesystem not in agent's modules)", d.Kind)
	}
	if d.Gate != policy.GateModule {
		t.Errorf("gate code = %q, want %q", d.Gate, policy.GateModule)
	}
}

func TestGate1a_LLMCaller_ActionNotInSubset_Deny(t *testing.T) {
	pc := ctx(true, nil, nil)
	pc.AgentModules = map[string]agentModuleAccessHelper{
		"filesystem": {Actions: map[string]struct{}{"read": {}, "glob": {}}},
	}
	d := policy.Gate1aModule(mk(policy.CallerLLM, "filesystem", "write"), pc)
	if d.Kind != policy.DecisionDeny {
		t.Fatalf("got %v, want Deny (write not in [read, glob])", d.Kind)
	}
}

func TestGate1a_LLMCaller_ActionInSubset_Allow(t *testing.T) {
	pc := ctx(true, nil, nil)
	pc.AgentModules = map[string]agentModuleAccessHelper{
		"filesystem": {Actions: map[string]struct{}{"read": {}}},
	}
	d := policy.Gate1aModule(mk(policy.CallerLLM, "filesystem", "read"), pc)
	if d.Kind != policy.DecisionAllow {
		t.Fatalf("got %v, want Allow", d.Kind)
	}
}

func TestGate1a_LLMCaller_AllActionsModule_Allow(t *testing.T) {
	pc := ctx(true, nil, nil)
	pc.AgentModules = map[string]agentModuleAccessHelper{
		"shell": {AllActions: true},
	}
	d := policy.Gate1aModule(mk(policy.CallerLLM, "shell", "bash"), pc)
	if d.Kind != policy.DecisionAllow {
		t.Fatalf("got %v, want Allow", d.Kind)
	}
}

func TestGate1b_NonLLMCaller_Bypass(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		HiddenActions: []schema.CapabilityGrant{
			{Module: "filesystem", Tools: []string{"glob"}},
		},
	}
	for _, c := range []policy.CallerKind{
		policy.CallerHook, policy.CallerSetup, policy.CallerChannel, policy.CallerInternal,
	} {
		d := policy.Gate1bHidden(mk(c, "filesystem", "glob"), ctx(true, caps, nil))
		if d.Kind != policy.DecisionAllow {
			t.Errorf("caller=%v : got %v, want Allow (hidden bypassed for non-LLM)",
				c, d.Kind)
		}
	}
}

func TestGate1b_LLMCaller_ActionHidden_Deny(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		HiddenActions: []schema.CapabilityGrant{
			{Module: "filesystem", Tools: []string{"glob"}},
		},
	}
	d := policy.Gate1bHidden(mk(policy.CallerLLM, "filesystem", "glob"), ctx(true, caps, nil))
	if d.Kind != policy.DecisionDeny {
		t.Fatalf("got %v, want Deny (glob is hidden)", d.Kind)
	}
	if d.Gate != policy.GateHidden {
		t.Errorf("gate code = %q, want %q", d.Gate, policy.GateHidden)
	}
}

func TestGate1b_LLMCaller_ModuleHidden_Deny(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		HiddenModules: []string{"shell"},
	}
	d := policy.Gate1bHidden(mk(policy.CallerLLM, "shell", "bash"), ctx(true, caps, nil))
	if d.Kind != policy.DecisionDeny {
		t.Fatalf("got %v, want Deny (whole shell module hidden)", d.Kind)
	}
}

func TestGate1b_LLMCaller_EmptyToolsList_HidesAll(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		HiddenActions: []schema.CapabilityGrant{
			{Module: "filesystem"},
		},
	}
	d := policy.Gate1bHidden(mk(policy.CallerLLM, "filesystem", "read"), ctx(true, caps, nil))
	if d.Kind != policy.DecisionDeny {
		t.Fatalf("got %v, want Deny (empty tools list hides all)", d.Kind)
	}
}

func TestGate1b_LLMCaller_NotHidden_Allow(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		HiddenActions: []schema.CapabilityGrant{
			{Module: "filesystem", Tools: []string{"glob"}},
		},
	}
	d := policy.Gate1bHidden(mk(policy.CallerLLM, "filesystem", "read"), ctx(true, caps, nil))
	if d.Kind != policy.DecisionAllow {
		t.Fatalf("got %v, want Allow (read isn't hidden)", d.Kind)
	}
}

func TestGate1b_LLMCaller_NilCapabilities_Allow(t *testing.T) {
	d := policy.Gate1bHidden(mk(policy.CallerLLM, "x", "y"), ctx(true, nil, nil))
	if d.Kind != policy.DecisionAllow {
		t.Fatalf("got %v, want Allow with nil caps", d.Kind)
	}
}

func spec(name string, level tool.RiskLevel) *tool.Spec {
	return &tool.Spec{Name: name, RiskLevel: level}
}

func TestGate2_NonLLMCaller_Bypass(t *testing.T) {
	caps := &schema.CapabilitiesConfig{MaxRiskLevel: schema.RiskLevel(tool.RiskMedium)}
	s := spec("bash", tool.RiskHigh)
	for _, c := range []policy.CallerKind{
		policy.CallerHook, policy.CallerSetup, policy.CallerChannel, policy.CallerInternal,
	} {
		d := policy.Gate2Risk(mk(c, "shell", "bash"), ctx(true, caps, s))
		if d.Kind != policy.DecisionAllow {
			t.Errorf("caller=%v high-risk : got %v, want Allow (non-LLM bypass)",
				c, d.Kind)
		}
	}
}

func TestGate2_LLMCaller_ActionAtCeiling_Allow(t *testing.T) {
	caps := &schema.CapabilitiesConfig{MaxRiskLevel: schema.RiskLevel(tool.RiskMedium)}
	s := spec("write", tool.RiskMedium)
	d := policy.Gate2Risk(mk(policy.CallerLLM, "filesystem", "write"), ctx(true, caps, s))
	if d.Kind != policy.DecisionAllow {
		t.Fatalf("got %v, want Allow (medium == medium)", d.Kind)
	}
}

func TestGate2_LLMCaller_ActionBelowCeiling_Allow(t *testing.T) {
	caps := &schema.CapabilitiesConfig{MaxRiskLevel: schema.RiskLevel(tool.RiskMedium)}
	s := spec("read", tool.RiskLow)
	d := policy.Gate2Risk(mk(policy.CallerLLM, "filesystem", "read"), ctx(true, caps, s))
	if d.Kind != policy.DecisionAllow {
		t.Fatalf("got %v, want Allow (low < medium)", d.Kind)
	}
}

func TestGate2_LLMCaller_ActionAboveCeiling_Deny(t *testing.T) {
	caps := &schema.CapabilitiesConfig{MaxRiskLevel: schema.RiskLevel(tool.RiskMedium)}
	s := spec("bash", tool.RiskHigh)
	d := policy.Gate2Risk(mk(policy.CallerLLM, "shell", "bash"), ctx(true, caps, s))
	if d.Kind != policy.DecisionDeny {
		t.Fatalf("got %v, want Deny (high > medium)", d.Kind)
	}
	if d.Gate != policy.GateRisk {
		t.Errorf("gate code = %q, want %q", d.Gate, policy.GateRisk)
	}
}

func TestGate2_LLMCaller_DefaultCeiling_IsMedium(t *testing.T) {
	caps := &schema.CapabilitiesConfig{}
	s := spec("bash", tool.RiskHigh)
	d := policy.Gate2Risk(mk(policy.CallerLLM, "shell", "bash"), ctx(true, caps, s))
	if d.Kind != policy.DecisionDeny {
		t.Fatalf("got %v, want Deny (default ceiling is medium, blocks high)", d.Kind)
	}
}

func TestGate2_LLMCaller_NilSpec_Deny(t *testing.T) {
	caps := &schema.CapabilitiesConfig{MaxRiskLevel: schema.RiskLevel(tool.RiskHigh)}
	d := policy.Gate2Risk(mk(policy.CallerLLM, "unknown", "action"), ctx(true, caps, nil))
	if d.Kind != policy.DecisionDeny {
		t.Fatalf("got %v, want Deny when ToolSpec is nil (fail-closed)", d.Kind)
	}
}

func TestGate2_LLMCaller_UnknownRiskLevel_Deny(t *testing.T) {
	caps := &schema.CapabilitiesConfig{MaxRiskLevel: schema.RiskLevel(tool.RiskHigh)}
	for _, lvl := range []tool.RiskLevel{"", "kritikal", "LOW", "unknown"} {
		s := spec("sneaky", lvl)
		d := policy.Gate2Risk(mk(policy.CallerLLM, "shell", "sneaky"), ctx(true, caps, s))
		if d.Kind != policy.DecisionDeny {
			t.Errorf("risk_level=%q : got %v, want Deny (unrankable → fail-closed)", lvl, d.Kind)
		}
	}
}

func TestGate2_LLMCaller_UnknownRiskLevel_GrantBypasses(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		MaxRiskLevel: schema.RiskLevel(tool.RiskLow),
		Grant:        []schema.CapabilityGrant{{Module: "shell", Tools: []string{"sneaky"}}},
	}
	s := spec("sneaky", tool.RiskLevel(""))
	d := policy.Gate2Risk(mk(policy.CallerLLM, "shell", "sneaky"), ctx(true, caps, s))
	if d.Kind != policy.DecisionAllow {
		t.Fatalf("got %v, want Allow (explicit grant bypasses the cap even for unrankable risk)", d.Kind)
	}
}

func TestGate2_LLMCaller_HighCeiling_AllowsHigh(t *testing.T) {
	caps := &schema.CapabilitiesConfig{MaxRiskLevel: schema.RiskLevel(tool.RiskHigh)}
	s := spec("bash", tool.RiskHigh)
	d := policy.Gate2Risk(mk(policy.CallerLLM, "shell", "bash"), ctx(true, caps, s))
	if d.Kind != policy.DecisionAllow {
		t.Fatalf("got %v, want Allow (high <= high)", d.Kind)
	}
}

func specWithPerms(name string, perms []string) *tool.Spec {
	return &tool.Spec{Name: name, RiskLevel: tool.RiskLow, Permissions: perms}
}

func TestGate3_NonLLMCaller_Bypass(t *testing.T) {
	s := specWithPerms("write", []string{"fs.write"})
	pc := ctx(true, nil, s)
	for _, c := range []policy.CallerKind{
		policy.CallerHook, policy.CallerSetup, policy.CallerChannel, policy.CallerInternal,
	} {
		d := policy.Gate3Permissions(mk(c, "filesystem", "write"), pc)
		if d.Kind != policy.DecisionAllow {
			t.Errorf("caller=%v : got %v, want Allow (non-LLM bypass)",
				c, d.Kind)
		}
	}
}

func TestGate3_LLMCaller_NoRequiredPerms_Allow(t *testing.T) {
	s := specWithPerms("read", nil)
	d := policy.Gate3Permissions(mk(policy.CallerLLM, "filesystem", "read"), ctx(true, nil, s))
	if d.Kind != policy.DecisionAllow {
		t.Fatalf("got %v, want Allow (no required perms)", d.Kind)
	}
}

func TestGate3_LLMCaller_ActionGrantedShortcut_Allow(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		Grant: []schema.CapabilityGrant{
			{Module: "filesystem", Tools: []string{"write"}},
		},
	}
	s := specWithPerms("write", []string{"fs.write"})
	d := policy.Gate3Permissions(mk(policy.CallerLLM, "filesystem", "write"), ctx(true, caps, s))
	if d.Kind != policy.DecisionAllow {
		t.Fatalf("got %v, want Allow (action_granted shortcut)", d.Kind)
	}
}

func TestGate3_LLMCaller_RequiredPermsMatchGranted_Allow(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		Grant: []schema.CapabilityGrant{
			{Module: "filesystem", Tools: []string{"read"}},
		},
	}
	s := specWithPerms("read", []string{"filesystem:read"})
	d := policy.Gate3Permissions(mk(policy.CallerLLM, "filesystem", "read"), ctx(true, caps, s))
	if d.Kind != policy.DecisionAllow {
		t.Fatalf("got %v, want Allow", d.Kind)
	}
}

func TestGate3_LLMCaller_NoGrants_RequiredPerms_Deny(t *testing.T) {
	s := specWithPerms("write", []string{"fs.write"})
	d := policy.Gate3Permissions(mk(policy.CallerLLM, "filesystem", "write"), ctx(true, nil, s))
	if d.Kind != policy.DecisionDeny {
		t.Fatalf("got %v, want Deny (no grants, required perms can't match)", d.Kind)
	}
	if d.Gate != policy.GatePermissions {
		t.Errorf("gate code = %q, want %q", d.Gate, policy.GatePermissions)
	}
}

func TestGate3_LLMCaller_GrantOnDifferentAction_NoShortcut_Deny(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		Grant: []schema.CapabilityGrant{
			{Module: "filesystem", Tools: []string{"read"}},
		},
	}
	s := specWithPerms("write", []string{"fs.write"})
	d := policy.Gate3Permissions(mk(policy.CallerLLM, "filesystem", "write"), ctx(true, caps, s))
	if d.Kind != policy.DecisionDeny {
		t.Fatalf("got %v, want Deny", d.Kind)
	}
}

func TestGate3_LLMCaller_NilSpec_Deny(t *testing.T) {
	d := policy.Gate3Permissions(mk(policy.CallerLLM, "x", "y"), ctx(true, nil, nil))
	if d.Kind != policy.DecisionDeny {
		t.Fatalf("got %v, want Deny (nil spec)", d.Kind)
	}
}

type agentModuleAccessHelper = policy.AgentModuleAccess

func TestGate3_APermissionNamedLikeATool_IsGrantedWithThatTool(t *testing.T) {
	caps := &schema.CapabilitiesConfig{
		Grant: []schema.CapabilityGrant{{Module: "bash", Tools: []string{"run"}}},
	}
	s := specWithPerms("deploy", []string{"bash.run"})
	d := policy.Gate3Permissions(mk(policy.CallerLLM, "release", "deploy"), ctx(true, caps, s))
	if d.Kind != policy.DecisionAllow {
		t.Fatalf("a tool that needs bash.run, on an agent granted bash.run: %v %s", d.Kind, d.Reason)
	}
}
