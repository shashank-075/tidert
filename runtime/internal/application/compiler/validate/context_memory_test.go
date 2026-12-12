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
