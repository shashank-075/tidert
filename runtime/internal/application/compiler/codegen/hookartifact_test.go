package codegen

import (
	"bytes"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

// Reproduces the real .frc write/read path (Encode/Decode, not just plain
// json.Marshal) that install.go and lookups.go.loadFromDisk use for every
// installed app. Built manually rather than via Build() to avoid an
// unrelated nil-catalog panic in VersionHash - irrelevant to what this test
// checks (hook Params surviving the artifact round-trip).
func TestEncodeDecode_HookActionParamsSurvive(t *testing.T) {
	def := &schema.AppDefinition{
		SchemaVersion: 1,
		App: schema.AppMeta{
			AppID:   "hook-stress-h20",
			Name:    "Hook Stress h20",
			Version: "0.1.0",
		},
		Runtime: &schema.RuntimeBlock{
			Hooks: []schema.Hook{{
				ID: "h20-bare-action-name",
				On: schema.HookEventTurnEnd,
				Condition: schema.HookCondition{
					Type: schema.CondAlways,
				},
				Action: schema.HookAction{
					Type: schema.ActionModuleAction,
					Params: map[string]any{
						"action": "web.search",
						"params": map[string]any{"query": "tide status"},
					},
				},
			}},
		},
	}
	a := &Artifact{
		Header: Header{
			Magic:           [4]byte{FileMagic[0], FileMagic[1], FileMagic[2], FileMagic[3]},
			Format:          FormatVersion,
			CompilerVersion: CompilerVersion,
			CompiledAt:      1700000000,
			VersionHash:     "deadbeef",
		},
		Definition: def,
	}

	var buf bytes.Buffer
	if err := Encode(&buf, a); err != nil {
		t.Fatalf("Encode: %v", err)
	}
	got, err := Decode(&buf)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got.Definition == nil || got.Definition.Runtime == nil || len(got.Definition.Runtime.Hooks) != 1 {
		t.Fatalf("decoded hooks = %+v, want 1 hook", got.Definition)
	}
	action := got.Definition.Runtime.Hooks[0].Action
	if action.Params["action"] != "web.search" {
		t.Errorf("Action.Params[action] = %v, want %q (.frc round-trip dropped the param)",
			action.Params["action"], "web.search")
	}
}
