package quota

import (
	"context"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/db/dbtest"
)

func TestOpenSessions_AConversationOpenOnOneInstanceHoldsItsPlaceOnTheOthers(t *testing.T) {
	pool, ctx := dbtest.Open(t)
	reg := NewRegistry(pool, time.Hour, time.Hour)
	reg.plansLoaded = time.Now()
	seedUser(reg, "u1", "one", &Definition{ConcurrentSessions: ptrInt(1)})
	a, b := NewEngine(pool, reg), NewEngine(pool, reg)
	admit := func(e *Engine, sid string) (*BlockInfo, func()) {
		block, _, release := e.Admit(WithSessionID(context.Background(), sid), "u1")
		return block, release
	}
	sync := func() {
		for _, e := range []*Engine{a, b} {
			if err := e.syncSessions(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	block, release := admit(a, "x")
	if block != nil {
		t.Fatalf("x: %+v", block)
	}
	sync()
	if block, _ := admit(b, "y"); block == nil {
		t.Fatal("x, in flight on a, holds the only place on b too")
	}
	release()
	sync()
	if block, _ := admit(b, "y"); block == nil {
		t.Fatal("x is still open on a for its idle time after its last call")
	}
	if block, release := admit(b, "x"); block != nil {
		t.Fatalf("x moving to b is the same conversation: %+v", block)
	} else {
		release()
	}
	if _, err := pool.Exec(ctx, `UPDATE gateway_open_sessions SET open_until_ns = $1`, time.Now().Add(-time.Second).UnixNano()); err != nil {
		t.Fatal(err)
	}
	sh := b.shard("u1")
	sh.mu.Lock()
	delete(sh.sessions["u1"], "x")
	sh.mu.Unlock()
	if err := b.syncSessions(ctx); err != nil {
		t.Fatal(err)
	}
	if block, release := admit(b, "y"); block != nil {
		t.Fatalf("once x has closed everywhere, y gets the place: %+v", block)
	} else {
		release()
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM gateway_open_sessions WHERE session_id = 'x'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("closed conversations are removed, %d rows left", left)
	}
}
