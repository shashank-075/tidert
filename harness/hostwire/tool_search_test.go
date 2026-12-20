package hostwire

import (
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime/decision"
)

func TestDecisionReranker_OffUnlessEnabledWithAURL(t *testing.T) {
	if _, ok := decisionReranker(false, decisionModel{URL: "https://gw.example"}); ok {
		t.Fatal("the decision model must be off by default")
	}
	if _, ok := decisionReranker(true, decisionModel{}); ok {
		t.Fatal("enabled without a url must stay off")
	}
	t.Setenv("TEST_DECISION_KEY", "k-123")
	rr, ok := decisionReranker(true, decisionModel{URL: " https://gw.example/v1/decisions ", Model: "jev-1.13.0", Env: "TEST_DECISION_KEY"})
	if !ok {
		t.Fatal("enabled with a url must be on")
	}
	if m := rr.Model.(*decision.SystemOne); m.URL != "https://gw.example/v1/decisions" || m.Model != "jev-1.13.0" || m.APIKey != "k-123" {
		t.Fatalf("decision model = %+v", m)
	}
}

func TestNewGuard_WithoutAURLHasNoModel(t *testing.T) {
	if g := newGuard(decisionModel{Use: "guard"}, 0); g == nil || g.Model != nil {
		t.Fatalf("guard = %+v: it must exist so that guarded calls follow on_failure, and hold no model", g)
	}
	if g := newGuard(decisionModel{Use: "guard", URL: "https://gw.example"}, 0); g.Model == nil {
		t.Fatal("a url must give the guard its model")
	}
}
