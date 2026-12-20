package wiring

import (
	"fmt"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

func toolset(n int, change func(i int, a *policy.AvailableAction)) []policy.AvailableAction {
	out := make([]policy.AvailableAction, n)
	for i := range out {
		name := fmt.Sprintf("tool_%d", i)
		out[i] = policy.AvailableAction{Module: "app", Action: name, Spec: &tool.Spec{Name: "app." + name, Description: "Does " + name, RiskLevel: tool.RiskLow,
			Params: []tool.ParamSpec{{Name: "id", Description: "The id"}}}}
		if change != nil {
			change(i, &out[i])
		}
	}
	return out
}

func TestToolsetFingerprint_TellsEveryDifferenceAndIgnoresTheOrder(t *testing.T) {
	base := toolsetFingerprint(toolset(6, nil))
	if toolsetFingerprint(toolset(6, nil)) != base {
		t.Fatal("the same tools must give the same fingerprint")
	}
	reversed := toolset(6, nil)
	for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
		reversed[i], reversed[j] = reversed[j], reversed[i]
	}
	if toolsetFingerprint(reversed) != base {
		t.Error("the order the servers answered in must not matter")
	}
	for name, change := range map[string]func(a *policy.AvailableAction){
		"name":        func(a *policy.AvailableAction) { a.Action = "other" },
		"module":      func(a *policy.AvailableAction) { a.Module = "ap" },
		"discovery":   func(a *policy.AvailableAction) { a.DiscoveryOnly = true },
		"risk":        func(a *policy.AvailableAction) { a.Spec.RiskLevel = tool.RiskHigh },
		"description": func(a *policy.AvailableAction) { a.Spec.Description += "!" },
		"parameter":   func(a *policy.AvailableAction) { a.Spec.Params[0].Description = "The id of the user" },
		"digest":      func(a *policy.AvailableAction) { a.Spec.Digest = "d" },
	} {
		got := toolsetFingerprint(toolset(6, func(i int, a *policy.AvailableAction) {
			if i == 3 {
				change(a)
			}
		}))
		if got == base {
			t.Errorf("a different %s gives the same fingerprint: two users would share an index", name)
		}
	}
	if toolsetFingerprint(toolset(5, nil)) == base || toolsetFingerprint(nil) == base {
		t.Error("one tool fewer must change the fingerprint")
	}
}

// It runs on every turn and every tool call of every user.
func TestToolsetFingerprint_AllocatesNothing(t *testing.T) {
	u := toolset(300, nil)
	if n := testing.AllocsPerRun(50, func() { toolsetFingerprint(u) }); n != 0 {
		t.Fatalf("%.0f allocations", n)
	}
}

func BenchmarkToolsetFingerprint(b *testing.B) {
	u := toolset(300, func(_ int, a *policy.AvailableAction) { a.Spec.Digest = "0123456789abcdef0123456789abcdef" })
	b.ReportAllocs()
	for b.Loop() {
		toolsetFingerprint(u)
	}
}
