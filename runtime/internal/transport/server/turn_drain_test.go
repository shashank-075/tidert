package server

import (
	"context"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/policy/approval"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func drainDaemon(t *testing.T) *Daemon {
	old := turnDrainPoll
	turnDrainPoll = 5 * time.Millisecond
	t.Cleanup(func() { turnDrainPoll = old })
	return &Daemon{sessionRunner: newSessionRunner(nil, 0, nil)}
}

func TestDrainTurns_WaitsForARunningTurnToFinish(t *testing.T) {
	d := drainDaemon(t)
	_, cancel := context.WithCancelCause(context.Background())
	d.sessionRunner.registerCancel("s-1", cancel)
	go func() {
		time.Sleep(50 * time.Millisecond)
		d.sessionRunner.clearCancel("s-1")
	}()
	start := time.Now()
	if !d.drainTurns(5 * time.Second) {
		t.Fatal("the turn finished within the window")
	}
	if waited := time.Since(start); waited < 40*time.Millisecond || waited > 2*time.Second {
		t.Fatalf("waited %v, want about the turn's remaining time", waited)
	}
}

func TestDrainTurns_NeverWaitsPastItsWindow(t *testing.T) {
	d := drainDaemon(t)
	_, cancel := context.WithCancelCause(context.Background())
	d.sessionRunner.registerCancel("s-2", cancel)
	start := time.Now()
	if d.drainTurns(60 * time.Millisecond) {
		t.Fatal("a turn still running is reported")
	}
	if waited := time.Since(start); waited > time.Second {
		t.Fatalf("waited %v past a 60ms window", waited)
	}
}

func TestDrainTurns_IdleDaemonStopsAtOnce(t *testing.T) {
	d := drainDaemon(t)
	start := time.Now()
	if !d.drainTurns(time.Minute) || time.Since(start) > 50*time.Millisecond {
		t.Fatal("nothing running: no wait")
	}
}

func TestDrainTurns_DoesNotWaitForATurnThatWaitsForAPerson(t *testing.T) {
	old := turnDrainPoll
	turnDrainPoll = 5 * time.Millisecond
	t.Cleanup(func() { turnDrainPoll = old })
	h := sarahHarness(t)
	d := h.daemon
	d.sessionRunner = newSessionRunner(nil, 0, nil)
	d.approvalRegistry = approval.NewRegistry()
	ctx := context.Background()
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventSessionStarted, SessionID: "s-wait", AppID: "chat", UserID: "alice", Meta: &sessionstore.MetaPayload{Title: "t"}},
		{Type: sessionstore.EventApprovalRequest, SessionID: "s-wait", AppID: "chat", UserID: "alice", Approval: &sessionstore.ApprovalPayload{ID: "ap-1", Kind: "tool", ToolName: "filesystem.write"}},
	} {
		if _, err := d.sessionStore.AppendDurable(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	pending := d.approvalRegistry.Arm("ap-1")
	t.Cleanup(func() {
		d.approvalRegistry.Resolve("ap-1", approval.Resolution{Result: approval.ResultDenied})
		_ = pending
	})
	_, cancel := context.WithCancelCause(ctx)
	d.sessionRunner.registerCancel("s-wait", cancel)

	start := time.Now()
	if !d.drainTurns(time.Minute) {
		t.Fatal("a turn waiting for an approval does not hold the stop: it resumes after the restart")
	}
	if waited := time.Since(start); waited > time.Second {
		t.Fatalf("waited %v for a person who may answer in an hour", waited)
	}

	_, cancel2 := context.WithCancelCause(ctx)
	d.sessionRunner.registerCancel("s-busy", cancel2)
	if d.drainTurns(60 * time.Millisecond) {
		t.Fatal("a turn that is really working is still waited for")
	}
}

func TestDrainTurns_WaitsForAMessageAcceptedButNotStarted(t *testing.T) {
	d := drainDaemon(t)
	st := d.sessionRunner.lockState("s-accepted")
	st.running = true
	st.mu.Unlock()
	if d.drainTurns(40 * time.Millisecond) {
		t.Fatal("a message accepted whose turn has not started yet is work to wait for")
	}
	st.mu.Lock()
	st.running = false
	st.mu.Unlock()
	leave, ok := d.messages.enter()
	if !ok || d.drainTurns(40*time.Millisecond) {
		t.Fatal("a message being accepted is work to wait for")
	}
	leave()
	if !d.drainTurns(time.Second) {
		t.Fatal("nothing left: the daemon may stop")
	}
}

func TestMessageGate_RefusesOnceTheDaemonStops(t *testing.T) {
	g := &messageGate{}
	leave, ok := g.enter()
	if !ok || g.entering() != 1 {
		t.Fatal("open: a message enters")
	}
	g.close()
	if _, ok := g.enter(); ok || !g.isClosed() {
		t.Fatal("closed: no message enters")
	}
	leave()
	if g.entering() != 0 {
		t.Fatal("the message that had entered was handed over")
	}
}
