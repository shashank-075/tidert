package runtime

import (
	"testing"
	"time"
)

func TestGrantOnce_AllowsTheExactActionOnlyOnce(t *testing.T) {
	e := &Engine{}
	params := map[string]any{"command": "mkdir -p dossier"}
	e.GrantOnce("s1", "bash.run", params)
	if e.consumeOnce("s1", "bash", "run", map[string]any{"command": "rm -rf /"}) {
		t.Fatal("a different command must not be granted")
	}
	if e.consumeOnce("s2", "bash", "run", params) {
		t.Fatal("another session must not be granted")
	}
	if !e.consumeOnce("s1", "bash", "run", params) {
		t.Fatal("the approved action must be granted")
	}
	if e.consumeOnce("s1", "bash", "run", params) {
		t.Fatal("the grant must be used only once")
	}
}

// Most tools have no command or path: approving one invoice must not let the agent void another.
func TestGrantOnce_CoversTheArgumentsToo(t *testing.T) {
	e := &Engine{}
	e.GrantOnce("s1", "crm.void_invoice", map[string]any{"invoice_id": "A", "amount": 10})
	if e.consumeOnce("s1", "crm", "void_invoice", map[string]any{"invoice_id": "B", "amount": 10}) {
		t.Fatal("the approval of invoice A let invoice B through")
	}
	if !e.consumeOnce("s1", "crm", "void_invoice", map[string]any{"amount": float64(10), "invoice_id": "A"}) {
		t.Fatal("the approved call, read back from the session, must go through")
	}
}

func TestGrantOnce_AnUnusedGrantExpiresAndIsFreed(t *testing.T) {
	e := &Engine{}
	old, _ := onceKey("s1", "a", "b", nil)
	e.onceGrants.Store(old, time.Now().Add(-2*onceGrantLife))
	if e.consumeOnce("s1", "a", "b", nil) {
		t.Fatal("an old approval must not be usable")
	}
	e.onceGrants.Store(old, time.Now().Add(-2*onceGrantLife))
	e.GrantOnce("s2", "a.b", nil)
	if _, still := e.onceGrants.Load(old); still {
		t.Fatal("an old approval must be freed")
	}
}
