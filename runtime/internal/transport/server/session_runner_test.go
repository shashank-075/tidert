package server

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/tidert/tidert/runtime/internal/application/bgtask"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

type bgInstantDispatcher struct{}

func (bgInstantDispatcher) Dispatch(_ context.Context, _ harness.ToolInvocation) harness.ToolOutcome {
	return harness.ToolOutcome{
		Status: "completed",
		Parts:  []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: "ok"}},
	}
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func waitUntil(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("condition not met within timeout: %s", what)
}

func runnerIdle(r *sessionRunner, sid string) bool {
	v, ok := r.states.Load(sid)
	if !ok {
		return true
	}
	st := v.(*sessionRunState)
	st.mu.Lock()
	defer st.mu.Unlock()
	return !st.running && len(st.queue) == 0
}

func TestSessionRunner_ProactiveWakeReusesCachedJWT(t *testing.T) {
	seen := make(chan string, 4)
	exec := func(_ context.Context, in harness.TurnInput) error {
		seen <- in.UserJWT
		return nil
	}
	r := newSessionRunner(exec, time.Minute, testLogger())
	const sid = "s1"

	r.WakeTurn(harness.TurnInput{AppID: "a", SessionID: sid, UserID: "u", UserJWT: "JWT-123"})
	waitUntil(t, func() bool { return runnerIdle(r, sid) }, "user turn done")
	r.WakeSession("a", sid, "u")
	waitUntil(t, func() bool { return runnerIdle(r, sid) }, "wake turn done")

	got1, got2 := <-seen, <-seen
	if got1 != "JWT-123" {
		t.Fatalf("user turn JWT = %q, want JWT-123", got1)
	}
	if got2 != "JWT-123" {
		t.Fatalf("proactive wake JWT = %q — it did not reuse the cached credential (gateway would reject it)", got2)
	}
}

func TestSessionRunner_AbortCancelsInFlightTurn(t *testing.T) {
	started := make(chan struct{})
	var ctxErr atomic.Value
	exec := func(ctx context.Context, _ harness.TurnInput) error {
		close(started)
		<-ctx.Done()
		ctxErr.Store(ctx.Err())
		return ctx.Err()
	}
	r := newSessionRunner(exec, time.Minute, testLogger())
	r.WakeTurn(harness.TurnInput{AppID: "app", SessionID: "s1", UserID: "u"})

	<-started
	if !r.Abort("s1") {
		t.Fatal("Abort returned false while a turn was in flight")
	}
	waitUntil(t, func() bool { return ctxErr.Load() != nil }, "turn observed cancellation")
	if err, _ := ctxErr.Load().(error); err != context.Canceled {
		t.Errorf("turn ctx err = %v, want context.Canceled", err)
	}
	waitUntil(t, func() bool { return runnerIdle(r, "s1") }, "runner returns to idle after abort")

	if r.Abort("s1") {
		t.Error("Abort should return false when no turn is in flight")
	}
}

func TestSessionRunner_AbortDropsQueuedFollowup(t *testing.T) {
	var execCount atomic.Int32
	started := make(chan struct{}, 1)
	exec := func(ctx context.Context, _ harness.TurnInput) error {
		if execCount.Add(1) == 1 {
			select {
			case started <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	r := newSessionRunner(exec, time.Minute, testLogger())
	const sid = "s1"

	r.WakeTurn(harness.TurnInput{AppID: "a", SessionID: sid, UserID: "u"})
	<-started
	r.WakeSession("a", sid, "u")
	if !r.Abort(sid) {
		t.Fatal("Abort returned false while a turn was in flight")
	}
	waitUntil(t, func() bool { return runnerIdle(r, sid) }, "runner returns to idle after abort")

	if n := execCount.Load(); n != 1 {
		t.Fatalf("execCount = %d, want 1 — abort must DROP the pending proactive wake, not run it", n)
	}
}

func TestSessionRunner_AbortKeepsQueuedUserMessages(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	started := make(chan struct{}, 1)
	block := make(chan struct{})

	exec := func(ctx context.Context, in harness.TurnInput) error {
		mu.Lock()
		ran = append(ran, in.Skill)
		mu.Unlock()
		if in.Skill == "first" {
			select {
			case started <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}

	r := newSessionRunner(exec, time.Minute, testLogger())
	const sid = "s1"

	r.WakeTurn(harness.TurnInput{AppID: "a", SessionID: sid, UserID: "u", Skill: "first"})
	<-started
	r.WakeTurn(harness.TurnInput{AppID: "a", SessionID: sid, UserID: "u", Skill: "second"})
	r.WakeTurn(harness.TurnInput{AppID: "a", SessionID: sid, UserID: "u", Skill: "third"})

	if !r.Abort(sid) {
		t.Fatal("Abort returned false while a turn was in flight")
	}
	close(block)
	waitUntil(t, func() bool { return runnerIdle(r, sid) }, "runner idle after abort")

	mu.Lock()
	defer mu.Unlock()
	want := []string{"first", "second", "third"}
	if len(ran) != len(want) {
		t.Fatalf("ran = %v, want %v — abort dropped queued user messages", ran, want)
	}
	for i := range want {
		if ran[i] != want[i] {
			t.Fatalf("ran = %v, want %v (order)", ran, want)
		}
	}
}

func TestSessionRunner_SerializesAndCoalesces(t *testing.T) {
	var concurrent atomic.Int32
	var maxConcurrent atomic.Int32
	var execCount atomic.Int32
	release := make(chan struct{})

	exec := func(_ context.Context, _ harness.TurnInput) error {
		n := concurrent.Add(1)
		for {
			m := maxConcurrent.Load()
			if n <= m || maxConcurrent.CompareAndSwap(m, n) {
				break
			}
		}
		execCount.Add(1)
		<-release
		concurrent.Add(-1)
		return nil
	}

	r := newSessionRunner(exec, time.Minute, testLogger())
	in := harness.TurnInput{AppID: "app", SessionID: "sess", UserID: "u"}

	const wakes = 20
	for i := 0; i < wakes; i++ {
		r.WakeSession(in.AppID, in.SessionID, in.UserID)
	}

	waitUntil(t, func() bool { return execCount.Load() >= 1 }, "first turn started")
	if got := maxConcurrent.Load(); got != 1 {
		t.Fatalf("max concurrent turns = %d, want 1 (serialization broken)", got)
	}

	close(release)

	waitUntil(t, func() bool { return runnerIdle(r, "sess") }, "runner idle")
	if got := execCount.Load(); got != 2 {
		t.Errorf("total turns = %d, want 2 (1 initial + 1 coalesced for %d wakes)", got, wakes)
	}
	if got := maxConcurrent.Load(); got != 1 {
		t.Errorf("max concurrent turns = %d, want 1", got)
	}
}

func TestSessionRunner_DistinctSessionsRunInParallel(t *testing.T) {
	var concurrent atomic.Int32
	var maxConcurrent atomic.Int32
	release := make(chan struct{})

	exec := func(_ context.Context, _ harness.TurnInput) error {
		n := concurrent.Add(1)
		for {
			m := maxConcurrent.Load()
			if n <= m || maxConcurrent.CompareAndSwap(m, n) {
				break
			}
		}
		<-release
		concurrent.Add(-1)
		return nil
	}

	r := newSessionRunner(exec, time.Minute, testLogger())
	const sessions = 8
	for i := 0; i < sessions; i++ {
		r.WakeTurn(harness.TurnInput{AppID: "app", SessionID: string(rune('A' + i)), UserID: "u"})
	}

	waitUntil(t, func() bool { return concurrent.Load() == sessions }, "all sessions running")
	if got := maxConcurrent.Load(); got != sessions {
		t.Errorf("max concurrent = %d, want %d (distinct sessions must parallelize)", got, sessions)
	}
	close(release)
}

func TestSessionRunner_PanicIsolated(t *testing.T) {
	var calls atomic.Int32
	exec := func(_ context.Context, _ harness.TurnInput) error {
		if calls.Add(1) == 1 {
			panic("boom in turn")
		}
		return nil
	}
	r := newSessionRunner(exec, time.Minute, testLogger())
	in := harness.TurnInput{AppID: "app", SessionID: "sess", UserID: "u"}

	r.WakeTurn(in)
	waitUntil(t, func() bool { return runnerIdle(r, "sess") }, "first (panicking) turn settled")

	r.WakeTurn(in)
	waitUntil(t, func() bool { return calls.Load() >= 2 }, "second turn ran after panic")
}

func TestSessionRunner_Forget(t *testing.T) {
	r := newSessionRunner(func(_ context.Context, _ harness.TurnInput) error { return nil }, time.Minute, testLogger())
	in := harness.TurnInput{AppID: "app", SessionID: "sess", UserID: "u"}
	r.WakeTurn(in)
	waitUntil(t, func() bool { return runnerIdle(r, "sess") }, "turn settled")
	r.Forget("sess")
	if _, ok := r.states.Load("sess"); ok {
		t.Error("Forget did not drop the idle session state")
	}
}

func TestSessionRunner_ProactiveWakeFromBackground(t *testing.T) {
	var ran atomic.Int32
	var lastSession atomic.Value
	r := newSessionRunner(func(_ context.Context, in harness.TurnInput) error {
		lastSession.Store(in.SessionID)
		ran.Add(1)
		return nil
	}, time.Minute, testLogger())

	mgr := bgtask.New()
	mgr.AttachDispatcher(bgInstantDispatcher{})
	mgr.AttachWaker(r)

	_, err := mgr.Launch(context.Background(), harness.LaunchRequest{
		SessionID: "sess-x", AppID: "app-x", UserID: "u", Tool: "database.sql",
	})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}

	waitUntil(t, func() bool { return ran.Load() >= 1 }, "proactive turn ran")
	if got, _ := lastSession.Load().(string); got != "sess-x" {
		t.Errorf("proactive turn ran for session %q, want sess-x", got)
	}
}

func TestSessionRunner_IdleWatchdogResetsOnProgress(t *testing.T) {
	const window = 80 * time.Millisecond
	var cancelled atomic.Bool
	exec := func(ctx context.Context, _ harness.TurnInput) error {
		deadline := time.Now().Add(5 * window)
		for time.Now().Before(deadline) {
			harness.PingTurnKeepalive(ctx)
			select {
			case <-ctx.Done():
				cancelled.Store(true)
				return ctx.Err()
			case <-time.After(window / 3):
			}
		}
		return nil
	}
	r := newSessionRunner(exec, window, testLogger())
	r.WakeTurn(harness.TurnInput{AppID: "app", SessionID: "sess", UserID: "u"})
	waitUntil(t, func() bool { return runnerIdle(r, "sess") }, "progressing turn settled")
	if cancelled.Load() {
		t.Fatal("a turn that keeps making progress was killed by the idle watchdog")
	}
}

func TestSessionRunner_IdleWatchdogKillsStall(t *testing.T) {
	const window = 60 * time.Millisecond
	gotCause := make(chan error, 1)
	exec := func(ctx context.Context, _ harness.TurnInput) error {
		<-ctx.Done()
		gotCause <- context.Cause(ctx)
		return ctx.Err()
	}
	r := newSessionRunner(exec, window, testLogger())
	start := time.Now()
	r.WakeTurn(harness.TurnInput{AppID: "app", SessionID: "sess", UserID: "u"})

	select {
	case cause := <-gotCause:
		if cause != harness.ErrTurnSafetyCutoff {
			t.Fatalf("stall cancelled with cause %v, want ErrTurnSafetyCutoff", cause)
		}
		if elapsed := time.Since(start); elapsed > window*8 {
			t.Fatalf("watchdog took %v to fire (window %v) — too slow", elapsed, window)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a stalled turn was never killed by the idle watchdog")
	}
}

func TestSessionRunner_IgnoresIncompleteInput(t *testing.T) {
	var calls atomic.Int32
	r := newSessionRunner(func(_ context.Context, _ harness.TurnInput) error {
		calls.Add(1)
		return nil
	}, time.Minute, testLogger())
	r.WakeTurn(harness.TurnInput{SessionID: "sess"})
	r.WakeTurn(harness.TurnInput{AppID: "app"})
	time.Sleep(20 * time.Millisecond)
	if calls.Load() != 0 {
		t.Errorf("incomplete wakes triggered %d turns, want 0", calls.Load())
	}
}

func TestSessionRunner_ABugBetweenTurnsLeavesTheSessionUsable(t *testing.T) {
	var turns atomic.Int64
	exec := func(context.Context, harness.TurnInput) error {
		turns.Add(1)
		return nil
	}
	r := newSessionRunner(exec, time.Minute, testLogger())
	var exploded atomic.Bool
	r.midTurnRefire = func(string) bool {
		if exploded.CompareAndSwap(false, true) {
			panic("a bug after the turn")
		}
		return false
	}
	r.WakeTurn(harness.TurnInput{AppID: "a", SessionID: "s-bug", UserID: "u"})
	waitUntil(t, func() bool { return runnerIdle(r, "s-bug") }, "the session is free again after the bug")
	r.WakeTurn(harness.TurnInput{AppID: "a", SessionID: "s-bug", UserID: "u"})
	waitUntil(t, func() bool { return turns.Load() == 2 && runnerIdle(r, "s-bug") }, "the next message is answered")
}

func TestDrainInjects_AMessageQueuedAfterTheTurnEndedIsRead(t *testing.T) {
	var turns atomic.Int32
	var pending atomic.Bool
	r := newSessionRunner(func(context.Context, harness.TurnInput) error {
		turns.Add(1)
		pending.Store(false)
		return nil
	}, 0, discardLog())
	r.midTurnRefire = func(string) bool { return pending.Load() }

	r.DrainInjects("app", "s1", "u")
	time.Sleep(50 * time.Millisecond)
	if got := turns.Load(); got != 0 {
		t.Fatalf("nothing queued: no turn, got %d", got)
	}

	pending.Store(true)
	r.DrainInjects("app", "s1", "u")
	deadline := time.Now().Add(2 * time.Second)
	for turns.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := turns.Load(); got != 1 {
		t.Fatalf("a message queued on an idle conversation starts one turn that reads it, got %d", got)
	}
	time.Sleep(50 * time.Millisecond)
	if got := turns.Load(); got != 1 {
		t.Fatalf("once read, no further turn: got %d", got)
	}
}

func TestSessionRunner_ForgetFreesAnIdleSessionOnly(t *testing.T) {
	release := make(chan struct{})
	var started atomic.Int32
	exec := func(_ context.Context, _ harness.TurnInput) error {
		started.Add(1)
		<-release
		return nil
	}
	r := newSessionRunner(exec, time.Minute, testLogger())
	r.WakeSession("app", "sess", "u")
	waitUntil(t, func() bool { return started.Load() == 1 }, "turn started")

	if r.Forget("sess") {
		t.Fatal("Forget dropped a session whose turn is running")
	}
	close(release)
	waitUntil(t, func() bool { return runnerIdle(r, "sess") }, "runner idle")
	if !r.Forget("sess") {
		t.Fatal("Forget kept an idle session")
	}
	if _, ok := r.states.Load("sess"); ok {
		t.Fatal("the idle session's state is still held")
	}
}

func TestSessionRunner_ForgetNeverLetsTwoTurnsRunTogether(t *testing.T) {
	var concurrent, maxConcurrent, turns atomic.Int32
	exec := func(_ context.Context, _ harness.TurnInput) error {
		n := concurrent.Add(1)
		for {
			m := maxConcurrent.Load()
			if n <= m || maxConcurrent.CompareAndSwap(m, n) {
				break
			}
		}
		turns.Add(1)
		time.Sleep(50 * time.Microsecond)
		concurrent.Add(-1)
		return nil
	}
	r := newSessionRunner(exec, time.Minute, testLogger())
	stop := make(chan struct{})
	var forgets sync.WaitGroup
	forgets.Add(1)
	go func() {
		defer forgets.Done()
		for {
			select {
			case <-stop:
				return
			default:
				r.Forget("sess")
			}
		}
	}()
	for i := 0; i < 2000; i++ {
		r.WakeSession("app", "sess", "u")
	}
	waitUntil(t, func() bool { return runnerIdle(r, "sess") }, "runner idle")
	close(stop)
	forgets.Wait()
	if got := maxConcurrent.Load(); got != 1 {
		t.Fatalf("%d turns of one session ran at once while it was being forgotten, want 1", got)
	}
	if turns.Load() == 0 {
		t.Fatal("no turn ran")
	}
}

func TestEvictedSessionLeavesNothingBehind(t *testing.T) {
	d := &Daemon{
		sessionRunner:     newSessionRunner(func(context.Context, harness.TurnInput) error { return nil }, time.Minute, testLogger()),
		summaryMaintainer: &summaryMaintainer{pending: map[string]struct{}{}, jwts: map[string]string{}},
		summarySlider:     &summarySlider{sessions: map[string]*slideState{}, jwts: map[string]string{}},
		treeBuilder:       &treeBuilder{running: map[string]bool{}, again: map[string]bool{}, jwts: map[string]string{}},
	}
	const sid = "sess-evicted"
	d.sessionRunner.states.Store(sid, &sessionRunState{lastJWT: "jwt"})
	guardCache.Store(sid, cachedGuard{at: time.Now()})
	d.summaryMaintainer.jwts[sid] = "jwt"
	d.summarySlider.sessions[sid] = &slideState{}
	d.summarySlider.jwts[sid] = "jwt"
	d.treeBuilder.jwts[sid] = "jwt"

	d.forgetSessionCaches(sid)

	var left []string
	if _, ok := d.sessionRunner.states.Load(sid); ok {
		left = append(left, "run state")
	}
	if _, ok := guardCache.Load(sid); ok {
		left = append(left, "guard")
	}
	if _, ok := d.summaryMaintainer.jwts[sid]; ok {
		left = append(left, "summary token")
	}
	if _, ok := d.summarySlider.sessions[sid]; ok {
		left = append(left, "slider state")
	}
	if _, ok := d.summarySlider.jwts[sid]; ok {
		left = append(left, "slider token")
	}
	if _, ok := d.treeBuilder.jwts[sid]; ok {
		left = append(left, "tree token")
	}
	if len(left) > 0 {
		t.Fatalf("an evicted session still holds: %v", left)
	}
}

func TestSessionRunner_WhileIdleHoldsTurnsBack(t *testing.T) {
	var running, ran atomic.Int32
	release := make(chan struct{})
	r := newSessionRunner(func(_ context.Context, in harness.TurnInput) error {
		running.Add(1)
		defer running.Add(-1)
		ran.Add(1)
		if in.UserID == "slow" {
			<-release
		}
		return nil
	}, time.Minute, testLogger())
	const sid = "s1"
	persisted := func() (uint64, error) { return 7, nil }

	if !r.WhileIdle(sid, func() {
		if queued, _, _, err := r.SubmitUserTurn(harness.TurnInput{AppID: "a", SessionID: sid, UserID: "u"}, persisted); !queued || err != nil {
			t.Errorf("a message during the hold: queued %v, %v", queued, err)
		}
		if ran.Load() != 0 {
			t.Error("a turn ran during the hold")
		}
	}) {
		t.Fatal("an idle session was not held")
	}
	waitUntil(t, func() bool { return ran.Load() > 0 && runnerIdle(r, sid) }, "the queued message to run after the hold")
	if n := ran.Load(); n != 1 {
		t.Fatalf("one message ran %d turns", n)
	}

	if !r.WhileIdle(sid, func() { r.WakeSession("a", sid, "slow") }) {
		t.Fatal("an idle session was not held")
	}
	waitUntil(t, func() bool { return running.Load() == 1 }, "the wake to run after the hold")
	if r.WhileIdle(sid, func() { t.Error("called during a turn") }) {
		t.Error("a running session was held")
	}
	close(release)
	waitUntil(t, func() bool { return runnerIdle(r, sid) }, "the end")
}
