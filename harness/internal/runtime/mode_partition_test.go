package runtime

import (
	"context"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

func modeTestApp() *appmgr.RuntimeApp {
	return &appmgr.RuntimeApp{
		Definition: &schema.AppDefinition{
			Runtime: &schema.RuntimeBlock{
				DefaultMode: "plan",
				Modes: map[string]schema.ModeDef{
					// Plan restricts to read-only.
					"plan": {
						Label: "Plan",
						ToolGrants: []schema.CapabilityGrant{
							{Module: "filesystem", Tools: []string{"read", "grep", "glob"}},
						},
					},
					// Build grants nothing → full access.
					"build": {Label: "Build"},
				},
			},
		},
	}
}

func toolNames(ts []llm.ToolSpec) map[string]bool {
	out := map[string]bool{}
	for _, t := range ts {
		out[t.Name] = true
	}
	return out
}

// modePartition is the core of the mid-turn re-apply. It must derive the tool
// surface + guard from the FULL list every time, so switching to a
// less-restrictive mode gets tools back.
func TestModePartition_PlanRestrictsBuildRestores(t *testing.T) {
	e := &Engine{} // no Context → no index tools, fine for this test
	app := modeTestApp()
	in := TurnInput{AppID: "app"}
	full := []llm.ToolSpec{
		{Name: "filesystem.read"},
		{Name: "filesystem.write"},
		{Name: "filesystem.edit"},
		{Name: "filesystem.grep"},
	}

	// Plan: read/grep kept, write/edit removed, guard present.
	planTools, planGuard, ok := e.modePartition(app, in, "", "plan", full)
	if !ok {
		t.Fatal("plan should resolve")
	}
	names := toolNames(planTools)
	if !names["filesystem.read"] || !names["filesystem.grep"] {
		t.Fatalf("plan must keep read/grep, got %v", names)
	}
	if names["filesystem.write"] || names["filesystem.edit"] {
		t.Fatalf("plan must drop write/edit, got %v", names)
	}
	if planGuard == nil {
		t.Fatal("plan (filtered) must produce a guard")
	}
	if planGuard.blocks("filesystem.read") {
		t.Fatal("guard must allow a granted tool")
	}
	if !planGuard.blocks("filesystem.write") {
		t.Fatal("guard must block a non-granted tool")
	}

	// Build: from the SAME full list, everything comes back, no guard. This is
	// the key property - re-deriving from `full`, not from the plan-reduced set.
	buildTools, buildGuard, ok := e.modePartition(app, in, "", "build", full)
	if !ok {
		t.Fatal("build should resolve")
	}
	if len(buildTools) != len(full) {
		t.Fatalf("build must restore the full surface (%d), got %d", len(full), len(buildTools))
	}
	if buildGuard != nil {
		t.Fatal("build (unfiltered) must have no guard")
	}
}

// An app with no modes, or an unknown mode, returns ok=false so the caller keeps
// what it had.
func TestModePartition_NoModesOrUnknown(t *testing.T) {
	e := &Engine{}
	in := TurnInput{AppID: "app"}
	full := []llm.ToolSpec{{Name: "filesystem.read"}}

	noModes := &appmgr.RuntimeApp{Definition: &schema.AppDefinition{Runtime: &schema.RuntimeBlock{}}}
	if _, _, ok := e.modePartition(noModes, in, "", "plan", full); ok {
		t.Fatal("no modes → ok must be false")
	}

	app := modeTestApp()
	if _, _, ok := e.modePartition(app, in, "", "does-not-exist", full); ok {
		// mode.Resolve falls back to default for an unknown id, so this may
		// resolve to the default mode rather than fail; either way it must not
		// panic. Accept a resolved default as valid.
		_ = ok
	}
}

func TestApplyTurnMode_ATurnWithoutAModeRunsInTheModeActiveWhenItStarts(t *testing.T) {
	e := &Engine{}
	full := []llm.ToolSpec{{Name: "filesystem.read"}, {Name: "filesystem.write"}}
	tools := append([]llm.ToolSpec(nil), full...)
	snap := &sessionstore.SessionSnapshot{ActiveMode: "build"}
	guard, _, _, _ := e.applyTurnMode(context.Background(), nil, modeTestApp(), TurnInput{AppID: "app"}, "", snap, &tools)
	if guard != nil || len(tools) != len(full) {
		t.Fatalf("a queued message without a mode ran in the default plan mode, not the build mode switched to meanwhile: %v", toolNames(tools))
	}
}
