package server

import "testing"

// The workspace-isolation invariant is the spine of inter-agent messaging: a
// message may only flow between two identical, non-empty principals. Anything
// else must fail closed. This guards against the worst failure mode — an agent
// in one workspace reaching a session in another.
func TestAgentMsgIsolationOK(t *testing.T) {
	cases := []struct {
		name           string
		caller, target string
		want           bool
	}{
		{"same principal", "user_a", "user_a", true},
		{"different principal", "user_a", "user_b", false},
		{"empty caller", "", "user_b", false},
		{"empty target", "user_a", "", false},
		{"both empty", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := agentMsgIsolationOK(c.caller, c.target); got != c.want {
				t.Fatalf("agentMsgIsolationOK(%q,%q)=%v, want %v", c.caller, c.target, got, c.want)
			}
		})
	}
}

// A cross-workspace pair must never be allowed, regardless of ordering.
func TestAgentMsgIsolationSymmetry(t *testing.T) {
	if agentMsgIsolationOK("w1", "w2") || agentMsgIsolationOK("w2", "w1") {
		t.Fatal("cross-workspace messaging must be refused in both directions")
	}
}
