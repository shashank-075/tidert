package sessionstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

var (
	ErrNoSessionID        = errors.New("bus: event has empty session_id")
	ErrBusStopped         = errors.New("bus: stopped")
	ErrSessionErased      = errors.New("bus: session erased")
	ErrEmptySIDSubscribe  = errors.New("bus: Subscribe requires a non-empty session_id; use SubscribeAll for the bridge-only global subscription")
	ErrEmptyUserSubscribe = errors.New("bus: SubscribeUser requires a non-empty user id")
	ErrNilCallback        = errors.New("bus: nil callback")
	ErrBusNotStarted      = errors.New("bus: not started; call Start first")
)

type BusConfig struct {
	Paths   Paths
	Flusher *DiskFlusher
	Seqs    *SeqRegistry
	Now     func() time.Time
	Logger  *slog.Logger

	SubscriberQueueSize    int
	SubscriberMaxSlowDrops uint64

	MaxStatesInMemory   int
	StateIdleEvictAfter time.Duration
	EvictionInterval    time.Duration

	OnEvict func(sessionID string)
}

type Bus struct {
	cfg BusConfig
	log *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	commits sync.Map

	states      sync.Map
	lastTouch   sync.Map
	statesCount atomic.Int64

	sessionLocks sync.Map

	erased      sync.Map
	erasedCount atomic.Int64

	subsMu      sync.RWMutex
	subsPerSID  map[string][]*subscription
	subsPerUser map[string][]*subscription
	subsAll     []*subscription
	nextSubID   atomic.Int64

	appendTotal     atomic.Uint64
	appendErrors    atomic.Uint64
	dropped         atomic.Uint64
	notifyTotal     atomic.Uint64
	callbackPanics  atomic.Uint64
	subscriberDrops atomic.Uint64
	subscriberKicks atomic.Uint64
	statesEvicted   atomic.Uint64

	started atomic.Bool
	stopped atomic.Bool
}

type unboundedQueue struct {
	mu     sync.Mutex
	items  []Event
	spare  []Event
	signal chan struct{}
	done   chan struct{}
}

const maxSpareEvents = 256

func newUnboundedQueue() *unboundedQueue {
	return &unboundedQueue{
		signal: make(chan struct{}, 1),
		done:   make(chan struct{}),
	}
}

func (q *unboundedQueue) push(ev Event) {
	q.mu.Lock()
	if q.items == nil {
		q.items, q.spare = q.spare, nil
	}
	q.items = append(q.items, ev)
	q.mu.Unlock()
	select {
	case q.signal <- struct{}{}:
	default:
	}
}

func (q *unboundedQueue) run(ctx context.Context, cb func(Event)) {
	for {
		select {
		case <-q.done:
			return
		case <-ctx.Done():
			return
		case <-q.signal:
			for {
				q.mu.Lock()
				if len(q.items) == 0 {
					q.mu.Unlock()
					break
				}
				batch := q.items
				q.items = nil
				q.mu.Unlock()
				for i := range batch {
					cb(batch[i])
					batch[i] = Event{}
				}
				if cap(batch) <= maxSpareEvents {
					q.mu.Lock()
					q.spare = batch[:0]
					q.mu.Unlock()
				}
			}
		}
	}
}

func (q *unboundedQueue) stop() {
	close(q.done)
}

type subscription struct {
	bus  *Bus
	id   int64
	sid  string
	user string
	cb   func(Event)
	uq   *unboundedQueue
	done chan struct{}

	panics atomic.Uint64
	closed atomic.Bool
}

type Subscription struct {
	bus *Bus
	sub *subscription
}

func (s *Subscription) Cancel() {
	if s == nil || s.bus == nil || s.sub == nil {
		return
	}
	s.bus.cancelSubscription(s.sub)
}

func (s *Subscription) Stats() (drops, panics uint64) {
	if s == nil || s.sub == nil {
		return 0, 0
	}
	return 0, s.sub.panics.Load()
}

func NewBus(cfg BusConfig) (*Bus, error) {
	if cfg.Paths.Root == "" {
		return nil, errors.New("bus: empty paths root")
	}
	if cfg.Flusher == nil {
		return nil, errors.New("bus: flusher is required")
	}
	if cfg.Seqs == nil {
		cfg.Seqs = NewSeqRegistry(cfg.Paths)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.SubscriberQueueSize <= 0 {
		cfg.SubscriberQueueSize = 1024
	}
	if cfg.SubscriberMaxSlowDrops == 0 {
		cfg.SubscriberMaxSlowDrops = 100
	}
	if cfg.MaxStatesInMemory <= 0 {
		cfg.MaxStatesInMemory = 100_000
	}
	if cfg.StateIdleEvictAfter <= 0 {
		cfg.StateIdleEvictAfter = 30 * time.Minute
	}
	if cfg.EvictionInterval <= 0 {
		cfg.EvictionInterval = 1 * time.Minute
	}

	return &Bus{
		cfg:         cfg,
		log:         cfg.Logger,
		subsPerSID:  map[string][]*subscription{},
		subsPerUser: map[string][]*subscription{},
	}, nil
}

func (b *Bus) Start(parent context.Context) error {
	if !b.started.CompareAndSwap(false, true) {
		return nil
	}
	if parent == nil {
		parent = context.Background()
	}
	b.ctx, b.cancel = context.WithCancel(parent)

	b.wg.Add(1)
	safego.Go("sessionstore.evictionLoop", func() { b.evictionLoop() })

	return nil
}

func (b *Bus) Stop(ctx context.Context) error {
	if !b.started.Load() {
		b.stopped.Store(true)
		return nil
	}
	if !b.stopped.CompareAndSwap(false, true) {
		return nil
	}

	b.cancel()

	done := make(chan struct{})
	go func() {
		defer safego.Recover("sessionstore.Stop")
		b.wg.Wait()
		close(done)
	}()

	if ctx == nil {
		<-done
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *Bus) Append(ctx context.Context, ev Event) (uint64, error) {
	if b.stopped.Load() {
		return 0, ErrBusStopped
	}
	if !b.started.Load() {
		return 0, ErrBusNotStarted
	}
	if ev.SessionID == "" {
		return 0, ErrNoSessionID
	}
	if ev.TsUnixNano == 0 {
		ev.TsUnixNano = b.cfg.Now().UnixNano()
	}
	if ev.Type == "" {
		return 0, errors.New("bus: event type required")
	}

	lock := b.lockSessionValidated(ev.SessionID)
	defer lock.Unlock()
	if err := b.refuseErased(ev.SessionID, ev); err != nil {
		return 0, err
	}

	alloc, err := b.cfg.Seqs.For(ev.SessionID)
	if err != nil {
		b.appendErrors.Add(1)
		return 0, fmt.Errorf("bus: seq allocator: %w", err)
	}
	tentativeSeq := alloc.Current() + 1
	ev.Seq = tentativeSeq

	if err := b.cfg.Flusher.Enqueue(ev); err != nil {
		b.appendErrors.Add(1)
		if errors.Is(err, ErrQueueFull) {
			b.dropped.Add(1)
		}
		return 0, fmt.Errorf("bus: enqueue: %w", err)
	}

	finalSeq := alloc.Next()
	if finalSeq != tentativeSeq {
		return 0, fmt.Errorf("bus: seq race (tentative=%d final=%d)",
			tentativeSeq, finalSeq)
	}

	state := b.stateForLocked(ev.SessionID)
	Apply(state, &ev)
	b.touchSession(ev.SessionID)

	b.notify(ev, state.owner())
	b.appendTotal.Add(1)
	return ev.Seq, nil
}

func (b *Bus) AppendBlocking(ctx context.Context, ev Event) (uint64, error) {
	if b.stopped.Load() {
		return 0, ErrBusStopped
	}
	if !b.started.Load() {
		return 0, ErrBusNotStarted
	}
	if ev.SessionID == "" {
		return 0, ErrNoSessionID
	}
	if ev.TsUnixNano == 0 {
		ev.TsUnixNano = b.cfg.Now().UnixNano()
	}
	if ev.Type == "" {
		return 0, errors.New("bus: event type required")
	}

	lock := b.lockSessionValidated(ev.SessionID)
	defer lock.Unlock()
	if err := b.refuseErased(ev.SessionID, ev); err != nil {
		return 0, err
	}

	alloc, err := b.cfg.Seqs.For(ev.SessionID)
	if err != nil {
		b.appendErrors.Add(1)
		return 0, fmt.Errorf("bus: seq allocator: %w", err)
	}
	tentativeSeq := alloc.Current() + 1
	ev.Seq = tentativeSeq

	if err := b.cfg.Flusher.EnqueueBlocking(ctx, ev); err != nil {
		b.appendErrors.Add(1)
		if errors.Is(err, ErrQueueFull) {
			b.dropped.Add(1)
		}
		return 0, fmt.Errorf("bus: enqueue: %w", err)
	}

	finalSeq := alloc.Next()
	if finalSeq != tentativeSeq {
		return 0, fmt.Errorf("bus: seq race (tentative=%d final=%d)",
			tentativeSeq, finalSeq)
	}

	state := b.stateForLocked(ev.SessionID)
	Apply(state, &ev)
	b.touchSession(ev.SessionID)

	b.notify(ev, state.owner())
	b.appendTotal.Add(1)
	return ev.Seq, nil
}

func (b *Bus) AppendDurableBatch(ctx context.Context, evs []Event) ([]uint64, error) {
	if b.stopped.Load() {
		return nil, ErrBusStopped
	}
	if !b.started.Load() {
		return nil, ErrBusNotStarted
	}
	if len(evs) == 0 {
		return nil, nil
	}
	sid := evs[0].SessionID
	if sid == "" {
		return nil, ErrNoSessionID
	}
	for k := range evs {
		if evs[k].SessionID != sid {
			return nil, errors.New("bus: AppendDurableBatch requires one session per call")
		}
		if evs[k].Type == "" {
			return nil, errors.New("bus: event type required")
		}
		if evs[k].TsUnixNano == 0 {
			evs[k].TsUnixNano = b.cfg.Now().UnixNano()
		}
	}

	lock := b.lockSessionValidated(sid)
	defer lock.Unlock()
	if err := b.refuseErased(sid, evs...); err != nil {
		return nil, err
	}

	alloc, err := b.cfg.Seqs.For(sid)
	if err != nil {
		b.appendErrors.Add(1)
		return nil, fmt.Errorf("bus: seq allocator: %w", err)
	}
	seqs := make([]uint64, len(evs))
	for k := range evs {
		evs[k].Seq = alloc.Next()
		seqs[k] = evs[k].Seq
	}

	results := b.cfg.Flusher.EnqueueDurableBatch(ctx, evs)

	state := b.stateForLocked(sid)
	var firstErr error
	committed := 0
	for k := range evs {
		if results[k] != nil {
			seqs[k] = 0
			if firstErr == nil {
				firstErr = results[k]
			}
			b.appendErrors.Add(1)
			if errors.Is(results[k], ErrQueueFull) {
				b.dropped.Add(1)
			}
			continue
		}
		Apply(state, &evs[k])
		b.notify(evs[k], state.owner())
		b.appendTotal.Add(1)
		committed++
	}
	if committed > 0 {
		b.touchSession(sid)
	}
	if firstErr != nil {
		return seqs, fmt.Errorf("bus: enqueue durable batch: %w", firstErr)
	}
	return seqs, nil
}

func (b *Bus) AppendDurable(ctx context.Context, ev Event) (uint64, error) {
	if b.stopped.Load() {
		return 0, ErrBusStopped
	}
	if !b.started.Load() {
		return 0, ErrBusNotStarted
	}
	if ev.SessionID == "" {
		return 0, ErrNoSessionID
	}
	if ev.TsUnixNano == 0 {
		ev.TsUnixNano = b.cfg.Now().UnixNano()
	}
	if ev.Type == "" {
		return 0, errors.New("bus: event type required")
	}

	v, ok := b.commits.Load(ev.SessionID)
	if !ok {
		v, _ = b.commits.LoadOrStore(ev.SessionID, &commitQueue{})
	}
	q := v.(*commitQueue)
	r := &durableReq{ctx: ctx, ev: ev, done: make(chan struct{})}
	q.mu.Lock()
	q.pending = append(q.pending, r)
	lead := !q.running
	q.running = true
	var batch []*durableReq
	if lead {
		batch, q.pending = q.pending, nil
	}
	q.mu.Unlock()

	if lead && len(batch) == 1 {
		r.seq, r.err = b.appendDurableOne(ctx, ev)
		b.continueCommits(ev.SessionID, q)
		return r.seq, r.err
	}
	if lead {
		safego.Go("sessionstore.commit", func() { b.runCommits(ev.SessionID, q, batch) })
	}
	select {
	case <-r.done:
	case <-ctx.Done():
		if q.withdraw(r) {
			return 0, ctx.Err()
		}
		<-r.done
	}
	return r.seq, r.err
}

type commitQueue struct {
	mu      sync.Mutex
	pending []*durableReq
	running bool
}

// withdraw takes back a request whose write has not begun.
func (q *commitQueue) withdraw(r *durableReq) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := slices.Index(q.pending, r)
	if i < 0 {
		return false
	}
	q.pending = slices.Delete(q.pending, i, i+1)
	return true
}

type durableReq struct {
	ctx  context.Context
	ev   Event
	done chan struct{}
	seq  uint64
	err  error
}

func (b *Bus) continueCommits(sid string, q *commitQueue) {
	q.mu.Lock()
	next := q.pending
	q.pending = nil
	if len(next) == 0 {
		q.running = false
		q.mu.Unlock()
		b.commits.CompareAndDelete(sid, q)
		return
	}
	q.mu.Unlock()
	safego.Go("sessionstore.commit", func() { b.runCommits(sid, q, next) })
}

func (b *Bus) runCommits(sid string, q *commitQueue, batch []*durableReq) {
	for len(batch) > 0 {
		b.commitBatch(batch)
		q.mu.Lock()
		batch, q.pending = q.pending, nil
		if len(batch) == 0 {
			q.running = false
		}
		q.mu.Unlock()
	}
	b.commits.CompareAndDelete(sid, q)
}

func (b *Bus) commitBatch(batch []*durableReq) {
	defer func() {
		for _, r := range batch {
			close(r.done)
		}
	}()
	if len(batch) == 1 {
		r := batch[0]
		r.seq, r.err = b.appendDurableOne(context.WithoutCancel(r.ctx), r.ev)
		return
	}
	evs := make([]Event, len(batch))
	for i, r := range batch {
		evs[i] = r.ev
	}
	seqs, err := b.AppendDurableBatch(context.WithoutCancel(batch[0].ctx), evs)
	for i, r := range batch {
		if i < len(seqs) && seqs[i] != 0 {
			r.seq = seqs[i]
			continue
		}
		r.err = err
		if r.err == nil {
			r.err = errors.New("bus: event not written")
		}
	}
}

func (b *Bus) appendDurableOne(ctx context.Context, ev Event) (uint64, error) {
	lock := b.lockSessionValidated(ev.SessionID)
	defer lock.Unlock()
	if err := b.refuseErased(ev.SessionID, ev); err != nil {
		return 0, err
	}

	alloc, err := b.cfg.Seqs.For(ev.SessionID)
	if err != nil {
		b.appendErrors.Add(1)
		return 0, fmt.Errorf("bus: seq allocator: %w", err)
	}
	tentativeSeq := alloc.Current() + 1
	ev.Seq = tentativeSeq

	if err := b.cfg.Flusher.EnqueueDurable(ctx, ev); err != nil {
		b.appendErrors.Add(1)
		if errors.Is(err, ErrQueueFull) {
			b.dropped.Add(1)
		}
		return 0, fmt.Errorf("bus: enqueue durable: %w", err)
	}

	finalSeq := alloc.Next()
	if finalSeq != tentativeSeq {
		return 0, fmt.Errorf("bus: seq race (tentative=%d final=%d)",
			tentativeSeq, finalSeq)
	}

	state := b.stateForLocked(ev.SessionID)
	Apply(state, &ev)
	b.touchSession(ev.SessionID)

	b.notify(ev, state.owner())
	b.appendTotal.Add(1)
	return ev.Seq, nil
}

func (b *Bus) AppendMany(ctx context.Context, evs []Event) ([]uint64, error) {
	out := make([]uint64, 0, len(evs))
	for i := range evs {
		seq, err := b.Append(ctx, evs[i])
		if err != nil {
			return out, err
		}
		out = append(out, seq)
	}
	return out, nil
}

func (b *Bus) LoadedState(sid string) (*SessionState, bool) {
	if sid == "" {
		return nil, false
	}
	if s, ok := b.states.Load(sid); ok {
		return s.(*SessionState), true
	}
	return nil, false
}

// Peek reads a session without keeping it: the one in memory as it is, without counting as a use (so idle
// eviction still frees it), else read from disk and let go. For watchers that look at many sessions often.
func (b *Bus) Peek(sid string) (*SessionState, error) {
	if sid == "" {
		return nil, ErrNoSessionID
	}
	if s, ok := b.states.Load(sid); ok {
		return s.(*SessionState), nil
	}
	res, err := b.load(sid)
	if err != nil {
		return nil, err
	}
	return res.State, nil
}

// load reads a session from disk. A damaged line in its journal is reported, kept aside and skipped: it must cost that
// line, not the whole conversation.
func (b *Bus) load(sid string) (*LoadResult, error) {
	res, err := Load(b.cfg.Paths, sid, LoadOptions{Mode: JSONLStrict})
	if err == nil {
		return res, nil
	}
	saved, again := Load(b.cfg.Paths, sid, LoadOptions{Mode: JSONLBestEffort})
	if again != nil {
		return nil, err
	}
	b.log.Warn("bus: a session's journal has a damaged line, left by a crash or the disk; the rest was loaded",
		slog.String("sid", sid), slog.Int("bad_lines", saved.BadEventLines), slog.String("err", err.Error()))
	return saved, nil
}

func (b *Bus) State(sid string) (*SessionState, error) {
	if sid == "" {
		return nil, ErrNoSessionID
	}
	if s, ok := b.states.Load(sid); ok {
		b.touchSession(sid)
		return s.(*SessionState), nil
	}
	res, err := b.load(sid)
	if err != nil {
		return nil, err
	}
	actual, loaded := b.states.LoadOrStore(sid, res.State)
	state := actual.(*SessionState)
	if !loaded {
		b.statesCount.Add(1)
	}
	// Read from disk while the session was being erased: kept in memory, it would answer after its files are gone.
	// Looked at after the store, because Erase marks the session before Drop empties the memory.
	if _, gone := b.erased.Load(sid); gone {
		if b.states.CompareAndDelete(sid, state) {
			b.statesCount.Add(-1)
		}
		return NewSessionState(sid), nil
	}
	b.touchSession(sid)

	alloc, _ := b.cfg.Seqs.For(sid)
	if alloc != nil {
		alloc.Bump(state.LastSeq)
	}
	return state, nil
}

func (b *Bus) Begin(sid string) {
	if sid == "" {
		return
	}
	if _, loaded := b.states.LoadOrStore(sid, NewSessionState(sid)); !loaded {
		b.statesCount.Add(1)
		if b.cfg.Seqs != nil {
			b.cfg.Seqs.Begin(sid)
		}
	}
}

func (b *Bus) stateForLocked(sid string) *SessionState {
	if s, ok := b.states.Load(sid); ok {
		return s.(*SessionState)
	}
	res, err := b.load(sid)
	if err != nil {
		b.log.Warn("bus: cold load failed, starting empty session",
			slog.String("sid", sid), slog.String("err", err.Error()))
		fresh := NewSessionState(sid)
		actual, loaded := b.states.LoadOrStore(sid, fresh)
		if !loaded {
			b.statesCount.Add(1)
		}
		return actual.(*SessionState)
	}
	actual, loaded := b.states.LoadOrStore(sid, res.State)
	if !loaded {
		b.statesCount.Add(1)
	}
	return actual.(*SessionState)
}

func (b *Bus) touchSession(sid string) {
	b.lastTouch.Store(sid, b.cfg.Now().UnixNano())
}

func (b *Bus) sessionLockFor(sid string) *sync.Mutex {
	if v, ok := b.sessionLocks.Load(sid); ok {
		return v.(*sync.Mutex)
	}
	mu := &sync.Mutex{}
	actual, _ := b.sessionLocks.LoadOrStore(sid, mu)
	return actual.(*sync.Mutex)
}

func (b *Bus) lockSessionValidated(sid string) *sync.Mutex {
	for {
		mu := b.sessionLockFor(sid)
		mu.Lock()
		if cur, ok := b.sessionLocks.Load(sid); ok && cur.(*sync.Mutex) == mu {
			return mu
		}
		mu.Unlock()
	}
}

func (b *Bus) LockSession(sid string) func() {
	return b.lockSessionValidated(sid).Unlock
}

func (b *Bus) DropFD(sid string) {
	if b.cfg.Flusher != nil {
		b.cfg.Flusher.DropFD(sid)
	}
}

func (b *Bus) Transcript(sid string) ([]Message, error) {
	return ReadTranscript(b.cfg.Paths, sid)
}

// LoadedSessionsOf returns the sessions of user held in memory, with their app.
func (b *Bus) LoadedSessionsOf(user string) map[string]string {
	out := map[string]string{}
	b.states.Range(func(k, v any) bool {
		st := v.(*SessionState)
		st.RLock()
		if st.UserID == user {
			out[k.(string)] = st.AppID
		}
		st.RUnlock()
		return true
	})
	return out
}

// FlushSession returns once the events of sid appended before the call are
// on disk.
func (b *Bus) FlushSession(ctx context.Context, sid string) error {
	if b.cfg.Flusher != nil {
		return b.cfg.Flusher.FlushSession(ctx, sid)
	}
	return nil
}

func (b *Bus) FlushPending(ctx context.Context) error {
	if b.cfg.Flusher != nil {
		return b.cfg.Flusher.Flush(ctx)
	}
	return nil
}

func (b *Bus) Compactor(opts CompactorConfig) *Compactor {
	opts.Paths = b.cfg.Paths
	if opts.Seqs == nil {
		opts.Seqs = b.cfg.Seqs
	}
	return NewCompactor(opts)
}

func (b *Bus) Subscribe(sid string, cb func(Event)) (*Subscription, error) {
	if sid == "" {
		return nil, ErrEmptySIDSubscribe
	}
	if cb == nil {
		return nil, ErrNilCallback
	}
	if !b.started.Load() {
		return nil, ErrBusNotStarted
	}
	return b.subscribe(sid, "", cb), nil
}

func (b *Bus) SubscribeUser(userID string, cb func(Event)) (*Subscription, error) {
	if userID == "" {
		return nil, ErrEmptyUserSubscribe
	}
	if cb == nil {
		return nil, ErrNilCallback
	}
	if !b.started.Load() {
		return nil, ErrBusNotStarted
	}
	return b.subscribe("", userID, cb), nil
}

func (b *Bus) SubscribeAll(cb func(Event)) (*Subscription, error) {
	if cb == nil {
		return nil, ErrNilCallback
	}
	if !b.started.Load() {
		return nil, ErrBusNotStarted
	}
	return b.subscribe("", "", cb), nil
}

func (b *Bus) subscribe(sid, user string, cb func(Event)) *Subscription {
	uq := newUnboundedQueue()
	s := &subscription{
		bus:  b,
		id:   b.nextSubID.Add(1),
		sid:  sid,
		user: user,
		cb:   cb,
		uq:   uq,
		done: make(chan struct{}),
	}

	b.subsMu.Lock()
	switch {
	case sid != "":
		b.subsPerSID[sid] = append(b.subsPerSID[sid], s)
	case user != "":
		b.subsPerUser[user] = append(b.subsPerUser[user], s)
	default:
		b.subsAll = append(b.subsAll, s)
	}
	b.subsMu.Unlock()

	b.wg.Add(1)
	go func() {
		defer safego.Recover("sessionstore.subscribe")
		defer b.wg.Done()
		s.run(b.ctx)
	}()

	return &Subscription{bus: b, sub: s}
}

func (s *subscription) run(ctx context.Context) {
	s.uq.run(ctx, s.deliver)
}

func (s *subscription) drainRemaining() {
}

func (s *subscription) deliver(ev Event) {
	defer func() {
		if r := recover(); r != nil {
			s.panics.Add(1)
			s.bus.callbackPanics.Add(1)
			s.bus.log.Error("bus: subscription callback panicked",
				slog.Int64("id", s.id),
				slog.String("sid", s.sid),
				slog.Uint64("seq", ev.Seq),
				slog.Any("panic", r),
				slog.String("stack", string(debug.Stack())))
		}
	}()
	s.cb(ev)
}

func (b *Bus) cancelSubscription(s *subscription) {
	if !s.closed.CompareAndSwap(false, true) {
		return
	}
	b.subsMu.Lock()
	switch {
	case s.sid != "":
		removeKeyed(b.subsPerSID, s.sid, s.id)
	case s.user != "":
		removeKeyed(b.subsPerUser, s.user, s.id)
	default:
		b.subsAll = removeSub(b.subsAll, s.id)
	}
	b.subsMu.Unlock()
	s.uq.stop()
	close(s.done)
}

func removeKeyed(index map[string][]*subscription, key string, id int64) {
	list, ok := index[key]
	if !ok {
		return
	}
	if list = removeSub(list, id); len(list) == 0 {
		delete(index, key)
	} else {
		index[key] = list
	}
}

func removeSub(list []*subscription, id int64) []*subscription {
	for i, s := range list {
		if s.id == id {
			list[i] = list[len(list)-1]
			return list[:len(list)-1]
		}
	}
	return list
}

func (b *Bus) notify(ev Event, owner string) {
	b.subsMu.RLock()
	perSID := append([]*subscription(nil), b.subsPerSID[ev.SessionID]...)
	var perUser []*subscription
	if owner != "" {
		perUser = append(perUser, b.subsPerUser[owner]...)
	}
	all := append([]*subscription(nil), b.subsAll...)
	b.subsMu.RUnlock()

	b.deliverToSubs(perSID, ev)
	b.deliverToSubs(perUser, ev)
	b.deliverToSubs(all, ev)
}

func (b *Bus) deliverToSubs(subs []*subscription, ev Event) {
	for _, s := range subs {
		if s.closed.Load() {
			continue
		}
		s.uq.push(ev)
		b.notifyTotal.Add(1)
	}
}

func (b *Bus) evictionLoop() {
	defer b.wg.Done()

	tick := time.NewTicker(b.cfg.EvictionInterval)
	defer tick.Stop()

	for {
		select {
		case <-tick.C:
			safego.Run("sessionstore.eviction", b.evictIdleStates)
		case <-b.ctx.Done():
			return
		}
	}
}

func (b *Bus) evictIdleStates() {
	type cand struct {
		sid       string
		lastTouch int64
	}

	cutoff := b.cfg.Now().UnixNano() - b.cfg.StateIdleEvictAfter.Nanoseconds()

	var all []cand
	b.lastTouch.Range(func(k, v any) bool {
		all = append(all, cand{sid: k.(string), lastTouch: v.(int64)})
		return true
	})

	toEvict := make(map[string]bool)
	for _, c := range all {
		if c.lastTouch < cutoff {
			toEvict[c.sid] = true
		}
	}

	statesCount := int(b.statesCount.Load())
	if statesCount > b.cfg.MaxStatesInMemory {
		overage := statesCount - b.cfg.MaxStatesInMemory
		sort.Slice(all, func(i, j int) bool { return all[i].lastTouch < all[j].lastTouch })
		added := 0
		for _, c := range all {
			if added >= overage {
				break
			}
			if !toEvict[c.sid] {
				toEvict[c.sid] = true
				added++
			}
		}
	}

	for sid := range toEvict {
		b.evictLocked(sid, true)
	}
}

func (b *Bus) evictLocked(sid string, persist bool) {
	mu := b.lockSessionValidated(sid)
	defer mu.Unlock()
	if persist {
		_ = b.SyncMetaToDisk(sid)
	}
	if b.cfg.Seqs != nil {
		b.cfg.Seqs.Drop(sid)
	}
	if _, ok := b.states.LoadAndDelete(sid); ok {
		b.statesCount.Add(-1)
		b.statesEvicted.Add(1)
	}
	b.lastTouch.Delete(sid)
	// The lock goes last: from here on, an append takes a new one and no longer waits for this eviction.
	b.sessionLocks.Delete(sid)
	if b.cfg.OnEvict != nil {
		safego.Run("sessionstore.onEvict", func() { b.cfg.OnEvict(sid) })
	}
}

func (b *Bus) SyncMetaToDisk(sid string) error {
	if sid == "" {
		return ErrNoSessionID
	}
	s, ok := b.states.Load(sid)
	if !ok {
		return nil
	}
	state := s.(*SessionState)
	state.RLock()
	meta := &Meta{
		SessionID:      sid,
		AppID:          state.AppID,
		UserID:         state.UserID,
		FirstSeq:       state.FirstSeq,
		LastSeq:        state.LastSeq,
		EventCount:     state.EventCount,
		StartedAtNano:  state.StartedAtNano,
		UpdatedAtNano:  state.LastEventTsNano,
		Title:          state.Title,
		Workspace:      state.Workspace,
		Workdir:        state.Workdir,
		WorkspaceAppID: state.WorkspaceAppID,
		Partial:        state.Partial,
		Preview:        previewFromMessages(state.Messages),
	}
	state.RUnlock()
	dir := b.cfg.Paths.SessionDir(sid)
	return WriteMetaAtomic(dir, meta, false)
}

// Erase marks a session as erased before its files are removed: from then on
// every write to it is refused, so a background writer that read the session
// before the erase cannot bring it back. Only a new session_started event, a
// deliberate new conversation with the same id, lifts the mark.
func (b *Bus) Erase(sid string) {
	if sid == "" {
		return
	}
	mu := b.lockSessionValidated(sid)
	if _, loaded := b.erased.LoadOrStore(sid, b.cfg.Now()); !loaded {
		if b.erasedCount.Add(1) > maxErasedMarks {
			b.pruneErased()
		}
	}
	mu.Unlock()
}

// Unerase lifts the mark of an erase that did not go through.
func (b *Bus) Unerase(sid string) {
	mu := b.lockSessionValidated(sid)
	if _, ok := b.erased.LoadAndDelete(sid); ok {
		b.erasedCount.Add(-1)
	}
	mu.Unlock()
}

const (
	maxErasedMarks = 100_000
	erasedMarkTTL  = time.Hour
)

func (b *Bus) refuseErased(sid string, evs ...Event) error {
	if _, ok := b.erased.Load(sid); !ok {
		return nil
	}
	for i := range evs {
		if evs[i].Type == EventSessionStarted {
			if _, ok := b.erased.LoadAndDelete(sid); ok {
				b.erasedCount.Add(-1)
			}
			return nil
		}
	}
	return ErrSessionErased
}

func (b *Bus) pruneErased() {
	cutoff := b.cfg.Now().Add(-erasedMarkTTL)
	b.erased.Range(func(k, v any) bool {
		if v.(time.Time).Before(cutoff) {
			if _, ok := b.erased.LoadAndDelete(k); ok {
				b.erasedCount.Add(-1)
			}
		}
		return true
	})
}

func (b *Bus) Drop(sid string) {
	b.evictLocked(sid, false)
	if b.cfg.Flusher != nil {
		b.cfg.Flusher.DropFD(sid)
	}
}

type BusStats struct {
	AppendTotal     uint64
	AppendErrors    uint64
	Dropped         uint64
	NotifyTotal     uint64
	CallbackPanics  uint64
	SubscriberDrops uint64
	SubscriberKicks uint64
	StatesLoaded    int
	StatesEvicted   uint64
	Subscriptions   int
}

func (b *Bus) Stats() BusStats {
	statesCount := int(b.statesCount.Load())

	b.subsMu.RLock()
	subs := len(b.subsAll)
	for _, list := range b.subsPerSID {
		subs += len(list)
	}
	for _, list := range b.subsPerUser {
		subs += len(list)
	}
	b.subsMu.RUnlock()

	return BusStats{
		AppendTotal:     b.appendTotal.Load(),
		AppendErrors:    b.appendErrors.Load(),
		Dropped:         b.dropped.Load(),
		NotifyTotal:     b.notifyTotal.Load(),
		CallbackPanics:  b.callbackPanics.Load(),
		SubscriberDrops: b.subscriberDrops.Load(),
		SubscriberKicks: b.subscriberKicks.Load(),
		StatesLoaded:    statesCount,
		StatesEvicted:   b.statesEvicted.Load(),
		Subscriptions:   subs,
	}
}
