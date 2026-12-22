package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

var errTurnAborted = errors.New("turn aborted by client")

type sessionRunner struct {
	exec   func(ctx context.Context, in harness.TurnInput) error
	cutoff time.Duration
	logger *slog.Logger

	states sync.Map

	cancelMu sync.Mutex
	inflight map[string]context.CancelCauseFunc

	queuedHook   func(in harness.TurnInput, depth int)
	dequeuedHook func(in harness.TurnInput)
	// turnEndedHook fires once each time a session's turn finishes (the session
	// is going idle), with the turn's error (nil on success). Used to notify a
	// waiting agent when a launched/asked session errors out. Never blocks the
	// loop — the daemon runs it in its own goroutine.
	turnEndedHook   func(sessionID, appID, userID, userJWT string, turnErr error)
	turnChainedHook func(sessionID string, turnErr error)
	midTurnRefire   func(sessionID string) bool

	// idle holds who waits for a session to have no turn left, under cancelMu.
	idle map[string]map[*func()]struct{}

	turnsEnded atomic.Uint64
}

func (r *sessionRunner) onQueued(in harness.TurnInput, depth int) {
	if r == nil || r.queuedHook == nil {
		return
	}
	r.queuedHook(in, depth)
}

func (r *sessionRunner) onDequeued(in harness.TurnInput) {
	if r == nil || r.dequeuedHook == nil {
		return
	}
	r.dequeuedHook(in)
}

type sessionRunState struct {
	mu          sync.Mutex
	running     bool
	queue       []queuedTurn
	wakePending bool
	wakeInput   harness.TurnInput
	lastJWT     string
	rehydrated  bool
	// clientContext: the latest host-app context for this session (visitor/page/
	// app-state), set per interaction and stamped onto every turn. Transient, in
	// memory, bounded by this session's lifecycle. Nil for non-embed sessions.
	clientContext map[string]any
	focus         harness.FocusRequest
	// forgotten: the runner dropped this state; whoever still holds it takes
	// the session's new one.
	forgotten bool
}

// lockState returns the session's run state, created if missing, locked.
func (r *sessionRunner) lockState(sessionID string) *sessionRunState {
	for {
		v, _ := r.states.LoadOrStore(sessionID, &sessionRunState{})
		st := v.(*sessionRunState)
		st.mu.Lock()
		if !st.forgotten {
			return st
		}
		st.mu.Unlock()
	}
}

// Forget drops the run state of a session with no turn running, queued or
// waking, and no one waiting for it to go idle, so the memory of a session
// that left the store's memory is freed too. It reports whether it did.
func (r *sessionRunner) Forget(sessionID string) bool {
	if r == nil || sessionID == "" {
		return false
	}
	r.cancelMu.Lock()
	_, inflight := r.inflight[sessionID]
	_, waited := r.idle[sessionID]
	r.cancelMu.Unlock()
	if inflight || waited {
		return false
	}
	v, ok := r.states.Load(sessionID)
	if !ok {
		return false
	}
	st := v.(*sessionRunState)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.running || len(st.queue) > 0 || st.wakePending {
		return false
	}
	st.forgotten = true
	r.states.CompareAndDelete(sessionID, st)
	return true
}

type queuedTurn struct {
	in      harness.TurnInput
	persist func() (uint64, error)
}

func newSessionRunner(
	exec func(ctx context.Context, in harness.TurnInput) error,
	cutoff time.Duration,
	logger *slog.Logger,
) *sessionRunner {
	if cutoff <= 0 {
		cutoff = turnSafetyCutoff
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &sessionRunner{exec: exec, cutoff: cutoff, logger: logger, inflight: map[string]context.CancelCauseFunc{}}
}

func (r *sessionRunner) Abort(sessionID string) bool {
	if r == nil {
		return false
	}
	if v, ok := r.states.Load(sessionID); ok {
		st := v.(*sessionRunState)
		st.mu.Lock()
		st.wakePending = false
		st.wakeInput = harness.TurnInput{}
		st.mu.Unlock()
	}
	r.cancelMu.Lock()
	cancel := r.inflight[sessionID]
	r.cancelMu.Unlock()
	if cancel == nil {
		return false
	}
	cancel(errTurnAborted)
	return true
}

func (r *sessionRunner) CancelQueued(sessionID, clientMessageID string) bool {
	if r == nil || sessionID == "" || clientMessageID == "" {
		return false
	}
	v, ok := r.states.Load(sessionID)
	if !ok {
		return false
	}
	st := v.(*sessionRunState)
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.queue {
		if st.queue[i].in.ClientMessageID == clientMessageID {
			st.queue = append(st.queue[:i], st.queue[i+1:]...)
			return true
		}
	}
	return false
}

func (r *sessionRunner) ClearQueued(sessionID string) []string {
	if r == nil || sessionID == "" {
		return nil
	}
	v, ok := r.states.Load(sessionID)
	if !ok {
		return nil
	}
	st := v.(*sessionRunState)
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.queue) == 0 {
		return nil
	}
	ids := make([]string, 0, len(st.queue))
	for i := range st.queue {
		if cid := st.queue[i].in.ClientMessageID; cid != "" {
			ids = append(ids, cid)
		}
	}
	st.queue = nil
	return ids
}

func (r *sessionRunner) TryMarkRehydrated(sessionID string) bool {
	if r == nil || sessionID == "" {
		return false
	}
	st := r.lockState(sessionID)
	defer st.mu.Unlock()
	if st.rehydrated {
		return false
	}
	st.rehydrated = true
	return true
}

func (r *sessionRunner) LastJWT(sessionID string) string {
	if r == nil {
		return ""
	}
	v, ok := r.states.Load(sessionID)
	if !ok {
		return ""
	}
	st := v.(*sessionRunState)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.lastJWT
}

func (r *sessionRunner) IsRunning(sessionID string) bool {
	if r == nil {
		return false
	}
	r.cancelMu.Lock()
	_, ok := r.inflight[sessionID]
	r.cancelMu.Unlock()
	return ok
}

func (r *sessionRunner) registerCancel(sessionID string, cancel context.CancelCauseFunc) {
	r.cancelMu.Lock()
	r.inflight[sessionID] = cancel
	r.cancelMu.Unlock()
}

// runningSessions returns the ids of sessions with a live in-flight turn. Cheap:
// it reads only the small in-memory set of currently-running sessions, never the
// session store or disk. Used to resolve an agent address to its running session.
func (r *sessionRunner) runningSessions() []string {
	if r == nil {
		return nil
	}
	r.cancelMu.Lock()
	defer r.cancelMu.Unlock()
	out := make([]string, 0, len(r.inflight))
	for sid := range r.inflight {
		out = append(out, sid)
	}
	return out
}

// busySessions returns the sessions that still have work: a turn in flight, one accepted that has not started yet, or a
// message queued behind another. runningSessions misses the last two, for the instant between a message being accepted
// and its turn starting. It walks every session's state, so it is for the daemon's stop, not for a request.
func (r *sessionRunner) busySessions() []string {
	if r == nil {
		return nil
	}
	out := r.runningSessions()
	seen := make(map[string]bool, len(out))
	for _, sid := range out {
		seen[sid] = true
	}
	r.states.Range(func(k, v any) bool {
		sid, st := k.(string), v.(*sessionRunState)
		st.mu.Lock()
		busy := st.running
		st.mu.Unlock()
		if busy && !seen[sid] {
			out = append(out, sid)
		}
		return true
	})
	return out
}

func (r *sessionRunner) clearCancel(sessionID string) {
	r.cancelMu.Lock()
	delete(r.inflight, sessionID)
	r.turnsEnded.Add(1)
	waiting := make([]func(), 0, len(r.idle[sessionID]))
	for f := range r.idle[sessionID] {
		waiting = append(waiting, *f)
	}
	r.cancelMu.Unlock()
	for _, f := range waiting {
		f()
	}
}

// OnIdle calls f each time a turn of the session ends, until the returned stop.
func (r *sessionRunner) OnIdle(sessionID string, f func()) (stop func()) {
	if r == nil {
		return func() {}
	}
	r.cancelMu.Lock()
	defer r.cancelMu.Unlock()
	if r.idle == nil {
		r.idle = map[string]map[*func()]struct{}{}
	}
	if r.idle[sessionID] == nil {
		r.idle[sessionID] = map[*func()]struct{}{}
	}
	r.idle[sessionID][&f] = struct{}{}
	return func() {
		r.cancelMu.Lock()
		defer r.cancelMu.Unlock()
		delete(r.idle[sessionID], &f)
		if len(r.idle[sessionID]) == 0 {
			delete(r.idle, sessionID)
		}
	}
}

func (r *sessionRunner) WakeTurn(in harness.TurnInput) {
	if r == nil || in.SessionID == "" || in.AppID == "" {
		return
	}
	st := r.lockState(in.SessionID)
	if in.UserJWT != "" {
		st.lastJWT = in.UserJWT
	} else if st.lastJWT != "" {
		in.UserJWT = st.lastJWT
	}
	if st.running {
		st.queue = append(st.queue, queuedTurn{in: in})
		depth := len(st.queue)
		st.mu.Unlock()
		r.onQueued(in, depth)
		return
	}
	st.running = true
	st.mu.Unlock()

	safego.Go("server.loop", func() { r.loop(st, in) })
}

// WhileIdle calls f when the session has no turn, and keeps one from starting until f returns. A message that arrives
// meanwhile is queued and runs after. It reports whether f was called.
func (r *sessionRunner) WhileIdle(sessionID string, f func()) bool {
	if r == nil || sessionID == "" {
		return false
	}
	st := r.lockState(sessionID)
	if st.running {
		st.mu.Unlock()
		return false
	}
	st.running = true
	st.mu.Unlock()
	defer r.resume(st)
	f()
	return true
}

// resume runs what arrived while the session was held, and frees it when nothing did.
func (r *sessionRunner) resume(st *sessionRunState) {
	for {
		st.mu.Lock()
		switch {
		case len(st.queue) > 0:
			next := st.queue[0]
			st.queue = st.queue[1:]
			st.mu.Unlock()
			if next.persist != nil {
				if _, err := next.persist(); err != nil {
					r.logger.Error("session_runner: queued message persist failed, skipping", "session_id", next.in.SessionID, "err", err.Error())
					continue
				}
			}
			r.onDequeued(next.in)
			safego.Go("server.loop", func() { r.loop(st, next.in) })
		case st.wakePending:
			in := st.wakeInput
			st.wakePending, st.wakeInput = false, harness.TurnInput{}
			st.mu.Unlock()
			safego.Go("server.loop", func() { r.loop(st, in) })
		default:
			st.running = false
			st.mu.Unlock()
		}
		return
	}
}

func (r *sessionRunner) SubmitUserTurn(in harness.TurnInput, persist func() (uint64, error)) (queued bool, depth int, seq uint64, err error) {
	if r == nil || in.SessionID == "" || in.AppID == "" || persist == nil {
		return false, 0, 0, errors.New("submit: missing runner, ids, or persist")
	}
	st := r.lockState(in.SessionID)
	if in.UserJWT != "" {
		st.lastJWT = in.UserJWT
	} else if st.lastJWT != "" {
		in.UserJWT = st.lastJWT
	}
	if st.running {
		st.queue = append(st.queue, queuedTurn{in: in, persist: persist})
		depth = len(st.queue)
		st.mu.Unlock()
		r.onQueued(in, depth)
		return true, depth, 0, nil
	}
	st.running = true
	st.mu.Unlock()

	seq, err = persist()
	if err != nil {
		st.mu.Lock()
		st.running = false
		drain := len(st.queue) > 0
		st.mu.Unlock()
		if drain {
			r.WakeSession(in.AppID, in.SessionID, in.UserID)
		}
		return false, 0, 0, err
	}
	safego.Go("server.loop", func() { r.loop(st, in) })
	return false, 0, seq, nil
}

// SetClientContext stores the host app's context for a session so the next (and
// every subsequent) turn is stamped with it. Live: calling it again mid-session
// updates what the agent sees on the following turn. A no-op for empty input.
func (r *sessionRunner) SetClientContext(sessionID string, cc map[string]any) {
	if r == nil || sessionID == "" || len(cc) == 0 {
		return
	}
	st := r.lockState(sessionID)
	st.clientContext = cc
	st.mu.Unlock()
}

func (r *sessionRunner) SetFocus(sessionID string, focus *harness.FocusRequest) {
	if r == nil || sessionID == "" || focus == nil {
		return
	}
	st := r.lockState(sessionID)
	st.focus = *focus
	st.mu.Unlock()
}

func (r *sessionRunner) WakeSession(appID, sessionID, userID string) {
	in := harness.TurnInput{AppID: appID, SessionID: sessionID, UserID: userID}
	if r == nil || in.SessionID == "" || in.AppID == "" {
		return
	}
	st := r.lockState(in.SessionID)
	if in.UserJWT != "" {
		st.lastJWT = in.UserJWT
	} else if st.lastJWT != "" {
		in.UserJWT = st.lastJWT
	}
	if st.running {
		st.wakePending = true
		st.wakeInput = in
		st.mu.Unlock()
		return
	}
	st.running = true
	st.mu.Unlock()

	safego.Go("server.loop", func() { r.loop(st, in) })
}

// DrainInjects makes sure a message queued for a running turn is read. While
// a turn runs, that turn reads it. A turn that ends checks the queue only
// once, so a message queued just after that check would wait for ever: when
// nothing runs and an inject is pending, DrainInjects starts the turn that
// reads it.
func (r *sessionRunner) DrainInjects(appID, sessionID, userID string) {
	if r == nil || r.midTurnRefire == nil || sessionID == "" || appID == "" {
		return
	}
	st := r.lockState(sessionID)
	for first := true; ; first = false {
		if !first {
			st.mu.Lock()
			if st.forgotten {
				st.mu.Unlock()
				st = r.lockState(sessionID)
			}
		}
		if st.running {
			st.mu.Unlock()
			return
		}
		st.running = true
		jwt := st.lastJWT
		st.mu.Unlock()
		if r.midTurnRefire(sessionID) {
			in := harness.TurnInput{AppID: appID, SessionID: sessionID, UserID: userID, UserJWT: jwt}
			safego.Go("server.loop", func() { r.loop(st, in) })
			return
		}
		st.mu.Lock()
		st.running = false
		st.mu.Unlock()
		if !r.midTurnRefire(sessionID) {
			return
		}
	}
}

func (r *sessionRunner) loop(st *sessionRunState, in harness.TurnInput) {
	defer func() {
		if rec := recover(); rec != nil {
			safego.Report("server.sessionLoop", rec)
			st.mu.Lock()
			st.running = false
			st.mu.Unlock()
		}
	}()
	for {
		// Stamp the session's current host-app context onto this turn (covers the
		// initial, queued, woken and refired turns alike). Nil for non-embed
		// sessions, so this is a no-op there.
		st.mu.Lock()
		if st.clientContext != nil {
			in.ClientContext = st.clientContext
		}
		in.Focus = st.focus
		st.mu.Unlock()
		turnErr := r.runOnce(in)

		st.mu.Lock()
		if len(st.queue) > 0 {
			qt := st.queue[0]
			st.queue = st.queue[1:]
			st.mu.Unlock()
			r.chained(in.SessionID, turnErr)
			if qt.persist != nil {
				if _, perr := qt.persist(); perr != nil {
					if r.logger != nil {
						r.logger.Error("session_runner: queued message persist failed, skipping",
							slog.String("session_id", qt.in.SessionID),
							slog.String("err", perr.Error()))
					}
					continue
				}
			}
			in = qt.in
			r.onDequeued(in)
			continue
		}
		if st.wakePending {
			st.wakePending = false
			in = st.wakeInput
			st.wakeInput = harness.TurnInput{}
			st.mu.Unlock()
			r.chained(in.SessionID, turnErr)
			continue
		}
		st.running = false
		st.mu.Unlock()

		if turnErr == nil && r.midTurnRefire != nil && r.midTurnRefire(in.SessionID) {
			st.mu.Lock()
			if st.running {
				st.mu.Unlock()
				return
			}
			st.running = true
			jwt := st.lastJWT
			st.mu.Unlock()
			r.chained(in.SessionID, turnErr)
			in = harness.TurnInput{
				AppID: in.AppID, SessionID: in.SessionID,
				UserID: in.UserID, UserJWT: jwt,
			}
			continue
		}
		// Session is now idle — the turn is truly done (not continuing). Notify
		// any waiter (e.g. an agent that launched/asked this session) with the
		// outcome. Off the loop so a slow handler never stalls the runner.
		if r.turnEndedHook != nil {
			// Carry this turn's JWT so the hook can wake the ASKER's session with a
			// valid gateway token (same principal) — a session that went idle before
			// a daemon restart has no remembered JWT, and WakeSession alone would
			// then fail its turn with "gateway mode requires UserJWT".
			safego.Go("server.turnEndedHook", func() { r.turnEndedHook(in.SessionID, in.AppID, in.UserID, in.UserJWT, turnErr) })
		}
		return
	}
}

func (r *sessionRunner) chained(sessionID string, turnErr error) {
	if r.turnChainedHook == nil {
		return
	}
	defer func() {
		if rec := recover(); rec != nil && r.logger != nil {
			r.logger.Error("session_runner: chained hook panicked", slog.String("session_id", sessionID), slog.Any("panic", rec))
		}
	}()
	r.turnChainedHook(sessionID, turnErr)
}

func (r *sessionRunner) runOnce(in harness.TurnInput) (turnErr error) {
	defer func() {
		if rec := recover(); rec != nil {
			r.logger.Error("session_runner: turn panicked",
				slog.String("session_id", in.SessionID),
				slog.String("app_id", in.AppID),
				slog.Any("panic", rec))
			turnErr = fmt.Errorf("turn panicked: %v", rec)
		}
	}()
	base, abort := context.WithCancelCause(context.Background())
	defer abort(nil)
	watchdog := time.AfterFunc(r.cutoff, func() { abort(harness.ErrTurnSafetyCutoff) })
	defer watchdog.Stop()
	ctx := harness.WithTurnKeepalive(base, func() { watchdog.Reset(r.cutoff) })
	r.registerCancel(in.SessionID, abort)
	defer r.clearCancel(in.SessionID)
	err := r.exec(ctx, in)
	if errors.Is(context.Cause(base), errTurnAborted) {
		return errTurnAborted
	}
	if err != nil {
		r.logger.Error("session_runner: turn failed",
			slog.String("session_id", in.SessionID),
			slog.String("app_id", in.AppID),
			slog.String("err", err.Error()))
		return err
	}
	return nil
}
