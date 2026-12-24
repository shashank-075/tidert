package mcp

import (
	"testing"
	"time"
)

func TestCloseIdle_ClosesOnlyConnectionsUnusedPastTheTimeout(t *testing.T) {
	p := newPool(2)
	now := time.Now()
	p.now = func() time.Time { return now }
	old := now.Add(-time.Hour)
	for _, id := range []string{"s@d\x02app\x00idle", "s@d\x02app\x00active", "s"} {
		p.putEntry(&serverEntry{id: id, conn: &fakeConn{}, status: statusConnected, createdAt: old})
	}
	p.touch("s@d\x02app\x00active")

	closed := p.closeIdle(30 * time.Minute)

	if len(closed) != 1 || closed[0] != "s@d\x02app\x00idle" {
		t.Fatalf("closed %v, want only the idle per-user connection", closed)
	}
	if _, ok := p.get("s@d\x02app\x00active"); !ok {
		t.Fatal("a connection used recently stays open")
	}
	if _, ok := p.get("s"); !ok {
		t.Fatal("a connection opened at the app's start stays open")
	}
	if got := p.closeIdle(0); got != nil {
		t.Fatalf("idle_timeout 0 closes nothing, closed %v", got)
	}
}

func TestCloseIdle_LeavesAConnectionWithACallInProgress(t *testing.T) {
	p := newPool(2)
	now := time.Now()
	p.now = func() time.Time { return now }
	sc := share(&fakeConn{}).(*sharedConn)
	sc.hold()
	p.putEntry(&serverEntry{id: "s@d\x02app\x00u", conn: sc, status: statusConnected, createdAt: now.Add(-time.Hour)})
	if got := p.closeIdle(time.Minute); len(got) != 0 {
		t.Fatalf("a call in progress keeps its connection, closed %v", got)
	}
}

func TestEvictOldestUserConn_NoCapByDefault(t *testing.T) {
	p := newPool(2)
	for _, id := range []string{"s\x00u1", "s\x00u2", "s\x00u3"} {
		p.putEntry(&serverEntry{id: id, conn: &fakeConn{}, status: statusConnected, createdAt: time.Now()})
	}
	p.evictOldestUserConn(userKeySep, DefaultLimits.MaxLocalProcesses)
	if len(p.servers()) != 3 {
		t.Fatalf("no cap by default: %d connections left, want 3", len(p.servers()))
	}
}
