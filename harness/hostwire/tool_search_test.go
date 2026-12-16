package hostwire

import "testing"

func TestDecisionReranker_OffUnlessEnabledWithAURL(t *testing.T) {
	if _, ok := decisionReranker(decisionSettings{}); ok {
		t.Fatal("the decision model must be off by default")
	}
	if _, ok := decisionReranker(decisionSettings{Enabled: true}); ok {
		t.Fatal("enabled without a url must stay off")
	}
	t.Setenv("TEST_DECISION_KEY", "k-123")
	rr, ok := decisionReranker(decisionSettings{Enabled: true, URL: " https://gw.example/v1/decisions ", Model: "jev-1.13.0", Env: "TEST_DECISION_KEY"})
	if !ok || rr.URL != "https://gw.example/v1/decisions" || rr.Model != "jev-1.13.0" || rr.APIKey != "k-123" {
		t.Fatalf("reranker = %+v", rr)
	}
}
