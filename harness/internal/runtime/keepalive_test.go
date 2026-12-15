package runtime

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestKeepaliveTicker_PingsUntilStop(t *testing.T) {
	var pings int64
	ctx := WithTurnKeepalive(context.Background(), func() { atomic.AddInt64(&pings, 1) })
	stop := make(chan struct{})
	go keepaliveEvery(ctx, stop, 2*time.Millisecond)

	time.Sleep(40 * time.Millisecond)
	close(stop)
	if got := atomic.LoadInt64(&pings); got < 3 {
		t.Fatalf("expected the ticker to ping the watchdog repeatedly during the wait, got %d", got)
	}

	time.Sleep(20 * time.Millisecond)
	settled := atomic.LoadInt64(&pings)
	time.Sleep(30 * time.Millisecond)
	if final := atomic.LoadInt64(&pings); final != settled {
		t.Fatalf("ticker kept pinging after stop: %d -> %d", settled, final)
	}
}

func TestKeepalive_PingInvokesAttachedCallback(t *testing.T) {

	PingTurnKeepalive(context.Background())

	var pings int
	ctx := WithTurnKeepalive(context.Background(), func() { pings++ })
	PingTurnKeepalive(ctx)
	PingTurnKeepalive(ctx)
	if pings != 2 {
		t.Fatalf("expected 2 pings, got %d", pings)
	}

	if got := WithTurnKeepalive(context.Background(), nil); got == nil {
		t.Fatal("WithTurnKeepalive(nil) returned a nil context")
	}
}

func TestIsLongRunningTool(t *testing.T) {
	exempt := []string{
		"ask_user", "context_builder.ask_user",
		"run_parallel", "use_skill", "call_app",
		"agent_spawn.spawn", "agent_spawn.delegate",
	}
	for _, n := range exempt {
		if !isLongRunningTool(n) {
			t.Errorf("%q should be exempt from the per-tool timeout", n)
		}
	}
	bounded := []string{
		"filesystem.read", "filesystem.grep", "bash.run",
		"execute_tool", "search_tools", "background_run",
		"database.query", "agent_spawnish.x",
	}
	for _, n := range bounded {
		if isLongRunningTool(n) {
			t.Errorf("%q must stay bounded by the per-tool timeout", n)
		}
	}
}
