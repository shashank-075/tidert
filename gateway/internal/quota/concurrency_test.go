package quota

import (
	"context"
	"testing"
	"time"
)

func ptrInt(n int) *int { return &n }

func admitIn(e *Engine, sid string) (*BlockInfo, func()) {
	b, _, release := e.Admit(WithSessionID(context.Background(), sid), "u1")
	return b, release
}

func TestOpenSessions_ANewConversationOverTheCapIsRefusedAndAnOpenOneNeverIs(t *testing.T) {
	e := syncTestEngine(&Definition{ConcurrentSessions: ptrInt(2)})
	for _, sid := range []string{"a", "b"} {
		b, release := admitIn(e, sid)
		if b != nil {
			t.Fatalf("%s: %+v", sid, b)
		}
		release()
	}
	b, _ := admitIn(e, "c")
	if b == nil || b.Metric != "concurrent_sessions" || b.Window != "open" || b.Limit != 2 || b.Actual != 2 {
		t.Fatalf("a third conversation must be refused: %+v", b)
	}
	if left := time.Until(b.BlockedUntil); left < 290*time.Second || left > 300*time.Second {
		t.Fatalf("a place frees when the oldest idle conversation passes its 300 s, got %s", left)
	}
	for range 5 {
		if b, release := admitIn(e, "a"); b != nil {
			t.Fatalf("an open conversation must never be cut off: %+v", b)
		} else {
			release()
		}
	}
	if e.CheckBlock("u1") != nil {
		t.Fatal("a refused conversation must not block the user's other calls")
	}
}

func TestOpenSessions_AConversationClosesAfterItsIdleTimeNotBefore(t *testing.T) {
	e := syncTestEngine(&Definition{ConcurrentSessions: ptrInt(1), SessionIdleSecs: ptrInt(60)})
	_, release := admitIn(e, "a")
	release()
	if b, _ := admitIn(e, "b"); b == nil {
		t.Fatal("b must wait while a is within its 60 s")
	}
	sh := e.shard("u1")
	sh.mu.Lock()
	sh.sessions["u1"]["a"].lastEnd = time.Now().Add(-61 * time.Second)
	sh.mu.Unlock()
	if b, release := admitIn(e, "b"); b != nil {
		t.Fatalf("a closed 61 s after its last call, b must be served: %+v", b)
	} else {
		release()
	}
}

func TestOpenSessions_ACallInFlightKeepsItsConversationOpenPastTheIdleTime(t *testing.T) {
	e := syncTestEngine(&Definition{ConcurrentSessions: ptrInt(1), SessionIdleSecs: ptrInt(1)})
	_, release := admitIn(e, "a")
	sh := e.shard("u1")
	sh.mu.Lock()
	sh.sessions["u1"]["a"].lastEnd = time.Now().Add(-time.Hour)
	sh.mu.Unlock()
	if b, _ := admitIn(e, "b"); b == nil {
		t.Fatal("a has a call in flight: it is open whatever its idle time")
	}
	release()
}

func TestOpenSessions_ACallRefusedByAnotherLimitOpensNoConversation(t *testing.T) {
	e := syncTestEngine(&Definition{ConcurrentSessions: ptrInt(1), Requests: &Metric{PerDay: &Rule{Limit: 1}}})
	e.Record("u1", []Increment{{Metric: "requests", Delta: 1}})
	if b, _ := admitIn(e, "a"); b == nil || b.Metric != "requests" {
		t.Fatalf("the request limit refuses first: %+v", b)
	}
	sh := e.shard("u1")
	sh.mu.RLock()
	_, kept := sh.sessions["u1"]["a"]
	sh.mu.RUnlock()
	if kept {
		t.Fatal("a refused call must not hold a place")
	}
}

func TestOpenSessions_ConversationsOpenOnAnotherInstanceCount(t *testing.T) {
	e := syncTestEngine(&Definition{ConcurrentSessions: ptrInt(1)})
	sh := e.shard("u1")
	sh.mu.Lock()
	sh.peerSessions["u1"] = map[string]time.Time{"elsewhere": time.Now().Add(time.Minute)}
	sh.mu.Unlock()
	if b, _ := admitIn(e, "a"); b == nil {
		t.Fatal("the conversation open on another instance holds the only place")
	}
	if b, release := admitIn(e, "elsewhere"); b != nil {
		t.Fatalf("the same conversation reaching this instance is served: %+v", b)
	} else {
		release()
	}
}

func TestOpenSessions_WithoutASessionIDOrACapNothingIsCounted(t *testing.T) {
	e := syncTestEngine(&Definition{ConcurrentSessions: ptrInt(1)})
	for range 3 {
		b, _, release := e.Admit(context.Background(), "u1")
		if b != nil {
			t.Fatalf("a call without a session id is not a conversation: %+v", b)
		}
		release()
	}
	e = syncTestEngine(&Definition{})
	for _, sid := range []string{"a", "b", "c"} {
		if b, release := admitIn(e, sid); b != nil {
			t.Fatalf("no cap: %+v", b)
		} else {
			release()
		}
	}
}
