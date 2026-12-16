package validate

import (
	"slices"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

func TestCheckContext_MemoryIsSessionOrShared(t *testing.T) {
	for _, tc := range []struct {
		memory schema.ContextMemory
		ok     bool
	}{{"", true}, {"session", true}, {"shared", true}, {"everyone", false}, {"Shared", false}} {
		def := &schema.AppDefinition{Runtime: &schema.RuntimeBlock{Context: &schema.ContextConfig{Memory: tc.memory}}}
		bad := slices.Contains(errPaths(runMode(def)), "runtime.context.memory")
		if bad == tc.ok {
			t.Errorf("memory %q: refused=%v, want refused=%v", tc.memory, bad, !tc.ok)
		}
	}
}

func TestCheckContext_OldResultsIsExcerptOrNote(t *testing.T) {
	for _, tc := range []struct {
		value schema.ObsOldResults
		ok    bool
	}{{"", true}, {"excerpt", true}, {"note", true}, {"notes", false}} {
		ctx := &schema.ContextConfig{ObsOldResults: tc.value}
		def := &schema.AppDefinition{
			Runtime: &schema.RuntimeBlock{Context: ctx},
			Agents:  []schema.Agent{{ID: "a", Brain: schema.Brain{Context: ctx}}},
		}
		paths := errPaths(runMode(def))
		for _, path := range []string{"runtime.context.obs_old_results", "agents.0.brain.context.obs_old_results"} {
			if bad := slices.Contains(paths, path); bad == tc.ok {
				t.Errorf("%s %q: refused=%v, want refused=%v", path, tc.value, bad, !tc.ok)
			}
		}
	}
}
