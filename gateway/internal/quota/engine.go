package quota

import (
	"cmp"
	"context"
	"errors"
	"hash/maphash"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/safego"
)

// Engine mirrors the Python QuotaEngine: counters + sticky blocks live
// in-memory, the chat hot path does a single dict lookup (zero DB IO), and
// background tasks flush counters to the DB and decide when to set blocks.
//
// Architecture, in order of hot-path cost:
//
//  1. CheckBlock(user_id) — O(1) map read with RLock; the only thing the
//     /v1/chat/completions middleware calls.
//  2. Record(user_id, increments) — in-memory bump under Lock + mark
//     (user, window_key) dirty + mark user dirty for supervisor.
//  3. flushLoop (background) — every flush_interval seconds, drain the dirty
//     set and UPSERT the latest values to gateway_quota_counters in one
//     batched query.
//  4. supervisorLoop (background) — every tick, walk the dirty users, sum
//     each (metric, window) bucket and compare to plan limits; set a sticky
//     BlockInfo in-memory when a limit is exceeded (sticky-until-window-reset
//     semantics).
type Engine struct {
	pool     *db.Pool
	registry *Registry

	// Hot-path state lives in shards, each guarded by its own lock, so
	// requests of different users do not wait on each other.
	shards []*shard

	// mu guards projects, which mirrors each published project's owner and
	// mode (see project.go).
	mu       sync.RWMutex
	projects map[string]projectInfo

	// Tunables.
	flushInterval     time.Duration
	supervisorTick    time.Duration
	supervisorBacklog int

	// Lifecycle.
	stop chan struct{}
}

const shardCount = 256

var shardSeed = maphash.MakeSeed()

// shard holds the in-memory quota state of the users hashed to it.
type shard struct {
	mu       sync.RWMutex
	counters map[string]map[string]*Bucket // user_id -> bucket_key -> bucket
	blocks   map[string]*BlockInfo         // user_id -> sticky block
	dirty    map[string]struct{}           // user_ids touched since last supervisor tick
	// overage is the USD wallet mirror: user_id -> remaining balance. Absent /
	// zero = no wallet (the common case). Loaded at Boot, decremented by the
	// async recorder, refreshed on credit and by a periodic background reload.
	overage map[string]float64
	// debits is what the wallet has spent that the database may not count yet.
	debits map[string]*walletDebits
	// sessions tracks recently-active session ids per user for RAM-only
	// concurrency enforcement: user_id -> session_id -> last-seen.
	sessions map[string]map[string]time.Time
	// inflight counts each user's admitted requests that have not finished.
	inflight map[string]int
	// holds is what requests served on the wallet have set aside and not yet
	// spent; usual is each user's usual use per request of each metric, which
	// sizes a hold and what a request in flight counts against a limit.
	holds map[string]float64
	usual map[string]map[string]float64
}

type walletDebits struct {
	pending float64
	writing int
	written uint64
}

func newShard() *shard {
	return &shard{
		counters: make(map[string]map[string]*Bucket),
		blocks:   make(map[string]*BlockInfo),
		dirty:    make(map[string]struct{}),
		overage:  make(map[string]float64),
		debits:   make(map[string]*walletDebits),
		sessions: make(map[string]map[string]time.Time),
		inflight: make(map[string]int),
		holds:    make(map[string]float64),
		usual:    make(map[string]map[string]float64),
	}
}

func (e *Engine) shard(userID string) *shard {
	return e.shards[maphash.String(shardSeed, userID)%shardCount]
}

// Bucket is a single (metric, window) counter snapshot. The dirty flag tells
// the flusher whether it has changed since the last DB write.
type Bucket struct {
	Metric      string
	Window      string
	WindowKey   string
	BucketStart time.Time
	BucketEnd   time.Time
	Value       float64
	// Saved is the part of Value that the database already counts, from this
	// instance and the others.
	Saved float64
	Dirty bool
}

// BlockInfo is a sticky block decision the supervisor wrote when a user
// exceeded a quota rule. Lives in-memory; reads are pure dict lookups.
type BlockInfo struct {
	UserID       string
	BlockedUntil time.Time // wall-clock expiry (UTC)
	Reason       string
	Metric       string
	Window       string
	Limit        float64
	Actual       float64
}

// NewEngine builds the in-memory quota engine but does NOT start the
// background tasks; call Start(ctx) explicitly after Boot(ctx).
func NewEngine(pool *db.Pool, registry *Registry) *Engine {
	e := &Engine{
		pool:              pool,
		registry:          registry,
		shards:            make([]*shard, shardCount),
		projects:          make(map[string]projectInfo),
		flushInterval:     5 * time.Second,
		supervisorTick:    1 * time.Second,
		supervisorBacklog: 100_000,
		stop:              make(chan struct{}),
	}
	for i := range e.shards {
		e.shards[i] = newShard()
	}
	if registry != nil {
		registry.testProjectOwner = e.testProjectOwner
	}
	return e
}

// enforcedMetrics is the single source of truth for which plan metrics BLOCK
// when their limit is reached — evaluated by the background supervisor AND the
// synchronous pre-dispatch check. Must stay a superset of every metric the
// /v1/quota/me display surfaces as a limit, else the UI shows 100% while
// calls keep passing.
var enforcedMetrics = []string{
	"requests", "cost_usd", "tokens_total", "tokens_input", "tokens_output",
	"messages", "audio_seconds", "transcriptions",
}

// CheckBlock is the HOT PATH. Pure dict lookup; no DB roundtrip ever.
// Returns the active BlockInfo when the user is currently blocked, else nil.
// Expired blocks are popped lazily.
func (e *Engine) CheckBlock(userID string) *BlockInfo {
	// Paths gated by CheckBlock alone (audio, realtime) never debit a project's
	// balance yet, so project identities are refused there.
	if IsProjectIdentity(userID) {
		return projectBlock(userID, "not available for project identities")
	}
	sh := e.shard(userID)
	sh.mu.RLock()
	info, ok := sh.blocks[userID]
	sh.mu.RUnlock()
	if !ok {
		return nil
	}
	if time.Now().After(info.BlockedUntil) {
		// Expired; drop lazily.
		sh.mu.Lock()
		if cur, ok := sh.blocks[userID]; ok && cur == info {
			delete(sh.blocks, userID)
		}
		sh.mu.Unlock()
		return nil
	}
	return info
}

// Record bumps all (window × metric) counters for the user and marks them
// dirty for the next flush + supervisor pass. Non-blocking: pure RAM work.
func (e *Engine) Record(userID string, increments []Increment) {
	if userID == "" || len(increments) == 0 {
		return
	}
	now := time.Now().UTC()
	sh := e.shard(userID)
	sh.mu.Lock()
	user, ok := sh.counters[userID]
	if !ok {
		user = make(map[string]*Bucket, len(Windows)*len(increments))
		sh.counters[userID] = user
	}
	for _, inc := range increments {
		if inc.Delta == 0 {
			continue
		}
		sh.observeLocked(userID, inc.Metric, inc.Delta)
		for _, win := range Windows {
			key := BucketKey(inc.Metric, win.Key, now)
			b, exists := user[key]
			if !exists {
				start, end := windowBucket(now, win.Key)
				b = &Bucket{
					Metric:      inc.Metric,
					Window:      win.Key,
					WindowKey:   key,
					BucketStart: start,
					BucketEnd:   end,
				}
				user[key] = b
			}
			b.Value += inc.Delta
			b.Dirty = true
		}
	}
	sh.dirty[userID] = struct{}{}
	sh.mu.Unlock()
}

// Snapshot returns the in-memory counters for /v1/quota/me + admin views.
// Pure RAM read.
func (e *Engine) Snapshot(userID string) (counters []*Bucket, block *BlockInfo) {
	sh := e.shard(userID)
	sh.mu.RLock()
	defer sh.mu.RUnlock()
	if user, ok := sh.counters[userID]; ok {
		counters = make([]*Bucket, 0, len(user))
		for _, b := range user {
			cp := *b
			counters = append(counters, &cp)
		}
	}
	if b, ok := sh.blocks[userID]; ok && time.Now().Before(b.BlockedUntil) {
		cp := *b
		block = &cp
	}
	return
}

// ClearBlock removes a user's active sticky block immediately. Used by
// the cluster_sync listener (and the admin write path) when a user's
// plan changes: the block was computed against the OLD plan and must
// be re-evaluated against the NEW one. The next supervisor tick
// recomputes from the live counters; if the new plan's limit is still
// exceeded, the block returns within ~1 s.
//
// Without this method, a user upgraded mid-window stays locked out
// until the window's wall-clock end (up to a month for per_month
// blocks), which is the bug class users describe as "quota update
// doesn't take effect".
func (e *Engine) ClearBlock(userID string) {
	if userID == "" {
		return
	}
	sh := e.shard(userID)
	sh.mu.Lock()
	delete(sh.blocks, userID)
	sh.dirty[userID] = struct{}{}
	sh.mu.Unlock()
}

// ClearAllBlocks wipes every sticky block. Used when a plan DEFINITION
// ── Overage WALLET (USD), all RAM on the hot path ───────────────────────────

// overageBalance is a pure RAM lookup (RLock) of the user's remaining wallet.
// Zero for the common case. Never touches SQL.
// minWalletHold is the least a request served on the wallet sets aside, for a
// user whose requests have no cost history yet.
const minWalletHold = 0.0005

// firstGuess is what a request counts for, per metric, before the user has
// any history: a short exchange.
var firstGuess = map[string]float64{
	"cost_usd": minWalletHold, "tokens_input": 1000, "tokens_output": 250, "tokens_total": 1250,
}

func (sh *shard) observeLocked(userID, metric string, v float64) {
	if v <= 0 {
		return
	}
	u := sh.usual[userID]
	if u == nil {
		u = make(map[string]float64, 4)
		sh.usual[userID] = u
	}
	if prev, ok := u[metric]; ok {
		v = 0.8*prev + 0.2*v
	}
	u[metric] = v
}

// usualLocked is what one request usually uses of a metric.
func (sh *shard) usualLocked(userID, metric string) float64 {
	if metric == "requests" {
		return 1
	}
	if v, ok := sh.usual[userID][metric]; ok {
		return v
	}
	return firstGuess[metric]
}

// holdWalletLocked sets aside the usual cost of a request on the user's
// wallet, so parallel requests cannot all spend the same balance. It fails
// when what is left after the other holds is not positive.
func (sh *shard) holdWalletLocked(userID string) (func(), bool) {
	if sh.overage[userID]-sh.holds[userID] <= 0 {
		return noRelease, false
	}
	hold := max(sh.usualLocked(userID, "cost_usd"), minWalletHold)
	sh.holds[userID] += hold
	var once sync.Once
	return func() {
		once.Do(func() {
			sh.mu.Lock()
			if left := sh.holds[userID] - hold; left > 1e-12 {
				sh.holds[userID] = left
			} else {
				delete(sh.holds, userID)
			}
			sh.mu.Unlock()
		})
	}, true
}

// serveOnWallet decides a request over its plan: served on the wallet
// (holding its usual cost when reserve is set) or refused.
func (e *Engine) serveOnWallet(userID string, reserve bool) (func(), bool) {
	sh := e.shard(userID)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	return sh.serveOnWalletLocked(userID, reserve)
}

func (sh *shard) serveOnWalletLocked(userID string, reserve bool) (func(), bool) {
	if !reserve {
		return noRelease, sh.overage[userID] > 0
	}
	return sh.holdWalletLocked(userID)
}

func (e *Engine) overageBalance(userID string) float64 {
	sh := e.shard(userID)
	sh.mu.RLock()
	b := sh.overage[userID]
	sh.mu.RUnlock()
	return b
}

// OverageBalance is the user's remaining USD wallet — a pure RAM read, exposed
// for the user's own /v1/quota/me view so they can see what extra credit is
// left. Zero when no wallet.
func (e *Engine) OverageBalance(userID string) float64 {
	return e.overageBalance(userID)
}

// LoadOverage seeds the RAM wallet mirror at Boot (and on the periodic reload)
// from the DB. Off the hot path.
func (e *Engine) LoadOverage(balances map[string]float64) {
	e.loadOverage(balances, e.debitsWritten())
}

// debitsWritten is taken before the database is read, to know which balances a
// debit may have changed since.
func (e *Engine) debitsWritten() map[string]uint64 {
	seen := map[string]uint64{}
	for _, sh := range e.shards {
		sh.mu.RLock()
		for uid, d := range sh.debits {
			seen[uid] = d.written
		}
		sh.mu.RUnlock()
	}
	return seen
}

func (e *Engine) loadOverage(balances map[string]float64, seen map[string]uint64) {
	fresh := make([]map[string]float64, len(e.shards))
	for i := range fresh {
		fresh[i] = make(map[string]float64)
	}
	for uid, bal := range balances {
		if bal > 0 {
			fresh[maphash.String(shardSeed, uid)%shardCount][uid] = bal
		}
	}
	for i, sh := range e.shards {
		sh.mu.Lock()
		for uid := range sh.debits {
			if left := sh.afterDebitsLocked(uid, fresh[i][uid], seen[uid]); left > 0 {
				fresh[i][uid] = left
			} else {
				delete(fresh[i], uid)
			}
		}
		sh.overage = fresh[i]
		sh.mu.Unlock()
	}
}

// afterDebitsLocked is what a balance read from the database leaves once the
// debits on their way there are counted. When one was written since the read
// began, the balance may miss it: the lower of the two is kept.
func (sh *shard) afterDebitsLocked(userID string, balance float64, seen uint64) float64 {
	d := sh.debits[userID]
	if d == nil {
		return balance
	}
	left := balance - d.pending
	if d.written != seen {
		left = min(left, sh.overage[userID])
	}
	return left
}

// SetOverageBalance updates one user's RAM wallet (after an admin credit or a
// DB-authoritative debit result). A block is NOT set/cleared here; callers that
// credit also call the invalidate path which clears the sticky block.
func (e *Engine) SetOverageBalance(userID string, balance float64) {
	if userID == "" {
		return
	}
	sh := e.shard(userID)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if d := sh.debits[userID]; d != nil {
		balance -= d.pending
	}
	sh.setOverageLocked(userID, balance)
}

func (sh *shard) setOverageLocked(userID string, balance float64) {
	if balance > 0 {
		sh.overage[userID] = balance
	} else {
		delete(sh.overage, userID)
	}
}

// lowerOverageTo takes the balance the database holds after a debit, unless RAM
// is already lower: another request's charge is then still on its way there.
func (e *Engine) lowerOverageTo(userID string, balance float64) {
	sh := e.shard(userID)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if balance >= sh.overage[userID] {
		return
	}
	if balance > 0 {
		sh.overage[userID] = balance
	} else {
		delete(sh.overage, userID)
	}
}

// DebitOverageRAM decrements the RAM wallet immediately (so the very next gate
// check sees the lower balance) and returns the new local balance, floored at
// 0. The authoritative DB decrement is done ASYNC by the caller (the
// post-response recorder) — never on the request's critical path.
func (e *Engine) DebitOverageRAM(userID string, costUSD float64) float64 {
	if userID == "" || costUSD <= 0 {
		return e.overageBalance(userID)
	}
	sh := e.shard(userID)
	sh.mu.Lock()
	sh.observeLocked(userID, "cost_usd", costUSD)
	b := sh.overage[userID] - costUSD
	if b <= 0 {
		b = 0
		delete(sh.overage, userID)
	} else {
		sh.overage[userID] = b
	}
	sh.mu.Unlock()
	return b
}

// ChargeOverage debits a request's real cost from the wallet. RAM is
// decremented immediately (so the next gate check sees the lower balance);
// the authoritative DB decrement runs ASYNC and re-syncs RAM from the floored
// result. NEVER called on the request's critical path — the recorder invokes it
// after the response is sent.
func (e *Engine) ChargeOverage(userID string, costUSD float64) {
	if userID == "" || costUSD <= 0 {
		return
	}
	if e.pool != nil {
		e.beginDebit(userID, costUSD) // first: a reload in between must count it
	}
	e.DebitOverageRAM(userID, costUSD) // immediate local effect (always)
	if e.pool == nil {
		return // no DB to persist to (unit context); RAM decrement already applied
	}
	safego.Go("quota.ChargeOverage", func() {
		defer e.endDebit(userID, costUSD)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if bal, err := e.pool.DebitOverage(ctx, userID, costUSD); err == nil {
			e.lowerOverageTo(userID, bal)
		}
	})
}

func (e *Engine) beginDebit(userID string, costUSD float64) {
	sh := e.shard(userID)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	d := sh.debits[userID]
	if d == nil {
		d = &walletDebits{}
		sh.debits[userID] = d
	}
	d.pending += costUSD
	d.writing++
}

func (e *Engine) endDebit(userID string, costUSD float64) {
	sh := e.shard(userID)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	d := sh.debits[userID]
	d.pending -= costUSD
	d.written++
	if d.writing--; d.writing == 0 {
		d.pending = 0 // no rounding left behind
	}
}

// concurrencyEnforced is the hard master switch for the concurrent_sessions
// cap. OFF until the feature is redesigned (see evaluate): the current 30-min
// rolling-window count blocked ordinary multi-tab users, and the wallet can't
// lift a concurrency block. Flip to true only with a correct implementation.
const concurrencyEnforced = false

// concurrencyWindow is how long a session id counts as "active" after its last
// request (mirrors the previous SQL COUNT over the last 30 minutes). A session
// that goes quiet frees its slot after this window.
const concurrencyWindow = 30 * time.Minute

// admitConcurrency enforces a plan's concurrent_sessions cap purely from RAM.
// It records this request's session as active and, ONLY when the session is a
// NEW one that would exceed the cap, returns a transient block (never stored in
// e.blocks — capacity frees as sessions go quiet). An already-active session is
// always admitted (never cut off mid-work). Called only when the plan sets a
// positive limit and a session id is present, so it costs nothing otherwise.
func (e *Engine) admitConcurrency(userID, sid string, limit int, now time.Time) *BlockInfo {
	sh := e.shard(userID)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	m := sh.sessions[userID]
	if m == nil {
		m = make(map[string]time.Time, limit+1)
		sh.sessions[userID] = m
	}
	// Prune expired sessions and count what's still active.
	active := 0
	for s, ts := range m {
		if now.Sub(ts) > concurrencyWindow {
			delete(m, s)
			continue
		}
		active++
	}
	if _, exists := m[sid]; !exists && active >= limit {
		return &BlockInfo{
			UserID:       userID,
			BlockedUntil: now.Add(concurrencyWindow),
			Reason:       "concurrent_sessions_exceeded",
			Metric:       "concurrent_sessions",
			Window:       "rolling_30m",
			Limit:        float64(limit),
			Actual:       float64(active),
		}
	}
	m[sid] = now // touch: this session is active now
	return nil
}

// pruneSessions drops expired session ids (and empty user maps). Off the hot
// path — run by the gc loop to bound memory.
func (e *Engine) pruneSessions(now time.Time) {
	for _, sh := range e.shards {
		sh.mu.Lock()
		for uid, m := range sh.sessions {
			for s, ts := range m {
				if now.Sub(ts) > concurrencyWindow {
					delete(m, s)
				}
			}
			if len(m) == 0 {
				delete(sh.sessions, uid)
			}
		}
		sh.mu.Unlock()
	}
}

// ResetUser zeroes a user's in-memory counters and clears any sticky block.
// Used when a new billing period starts (subscribe / upgrade / renewal) so
// the allowance is fresh and a plan change can never stay blocked by past
// usage. The caller must ALSO delete the persisted counters
// (db.DeleteUserQuotaCounters) so a flush/restart doesn't restore them.
func (e *Engine) ResetUser(userID string) {
	if userID == "" {
		return
	}
	sh := e.shard(userID)
	sh.mu.Lock()
	delete(sh.counters, userID)
	delete(sh.blocks, userID)
	sh.dirty[userID] = struct{}{}
	sh.mu.Unlock()
}

func (e *Engine) ResetUserWindow(userID, window string) {
	if userID == "" {
		return
	}
	sh := e.shard(userID)
	sh.mu.Lock()
	for k, b := range sh.counters[userID] {
		if b.Window == window {
			delete(sh.counters[userID], k)
		}
	}
	delete(sh.blocks, userID)
	sh.dirty[userID] = struct{}{}
	sh.mu.Unlock()
}

// changes (PUT /admin/quota/plans/{id}) — every user on that plan now
// has potentially different limits, so we re-evaluate them all.
func (e *Engine) ClearAllBlocks() {
	for _, sh := range e.shards {
		sh.mu.Lock()
		for uid := range sh.blocks {
			sh.dirty[uid] = struct{}{}
		}
		sh.blocks = make(map[string]*BlockInfo)
		sh.mu.Unlock()
	}
}

// Start launches the background flush + supervisor + gc goroutines.
// Idempotent. Each loop is wrapped by safego.GoForever so a panic
// (e.g. nil-deref in a custom plan parser) RESTARTS the loop with
// backoff instead of leaving the engine in a half-dead state where
// counters never flush or blocks never get set.
func (e *Engine) Start(ctx context.Context) {
	safego.GoForever(ctx, "quota.flushLoop", func() { e.flushLoop(ctx) })
	safego.GoForever(ctx, "quota.supervisorLoop", func() { e.supervisorLoop(ctx) })
	safego.GoForever(ctx, "quota.gcLoop", func() { e.gcLoop(ctx) })
}

// gcLoop drops bucket entries whose window has been over for longer
// than the retention grace period. Without this, every per_minute
// bucket the user has ever crossed stays in RAM forever — about
// 30 buckets/min/user (5 windows × 6 metrics) = 43 200 per day per
// active user. The flush goroutine writes them to DB but never
// removes them from the in-memory map.
//
// Retention rationale: we keep buckets for 1 h past their end so
// late-arriving usage events (e.g. recorder queue drain after a
// burst) can still hit the right bucket; in steady state that means
// at most 60 buckets per minute-window per user (one per minute over
// the last hour, plus 24 hourly, plus a handful of daily/weekly/
// monthly), which is bounded.
//
// Runs every 5 min — cheap enough that the lock window stays under
// a few ms even on a fleet-wide tick.
func (e *Engine) gcLoop(ctx context.Context) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.stop:
			return
		case <-t.C:
			e.gcOnce()
			e.pruneSessions(time.Now().UTC()) // bound the concurrency session map
			// Re-sync the USD wallet mirror from the DB (cheap, off the hot
			// path): converges admin credits and, in a multi-instance fleet,
			// peers' debits — the request path never pays for this.
			e.RefreshOverage(ctx)
		}
	}
}

// gcOnce drops expired buckets and any user with zero buckets left.
// Returns the number of buckets evicted (caller logs the metric).
const gcGracePeriod = time.Hour

func (e *Engine) gcOnce() int {
	cutoff := time.Now().UTC().Add(-gcGracePeriod)
	evicted := 0
	for _, sh := range e.shards {
		sh.mu.Lock()
		for userID, user := range sh.counters {
			for key, b := range user {
				if !b.BucketEnd.IsZero() && b.BucketEnd.Before(cutoff) {
					delete(user, key)
					evicted++
				}
			}
			// Drop user entry when there's nothing left so the outer
			// map doesn't keep zombie user keys around forever.
			if len(user) == 0 {
				delete(sh.counters, userID)
			}
		}
		for userID := range sh.usual {
			if _, active := sh.counters[userID]; !active && sh.holds[userID] == 0 {
				delete(sh.usual, userID)
			}
		}
		// Stale expired blocks of users who never came back.
		for userID, b := range sh.blocks {
			if b.BlockedUntil.Before(cutoff) {
				delete(sh.blocks, userID)
			}
		}
		sh.mu.Unlock()
	}
	if evicted > 0 {
		log.Info().Int("buckets_evicted", evicted).Msg("quota engine gc")
	}
	return evicted
}

// Stop signals background tasks to exit and does one final flush.
func (e *Engine) Stop(ctx context.Context) {
	select {
	case <-e.stop:
	default:
		close(e.stop)
	}
	if err := e.flushOnce(ctx); err != nil {
		log.Warn().Err(err).Msg("quota engine final flush failed")
	}
}

// windowBucket returns the [start, end) wall-clock interval for the given
// window key around `now`. Mirrors Python _bucket_start / _bucket_end.
func windowBucket(now time.Time, window string) (time.Time, time.Time) {
	now = now.UTC()
	switch window {
	case "per_minute":
		start := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), now.Minute(), 0, 0, time.UTC)
		return start, start.Add(time.Minute)
	case "per_hour":
		start := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), 0, 0, 0, time.UTC)
		return start, start.Add(time.Hour)
	case "per_day":
		start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		return start, start.Add(24 * time.Hour)
	case "per_week":
		offset := int(now.Weekday()) - 1 // Monday = 0
		if offset < 0 {
			offset = 6
		}
		start := time.Date(now.Year(), now.Month(), now.Day()-offset, 0, 0, 0, 0, time.UTC)
		return start, start.Add(7 * 24 * time.Hour)
	case "per_month":
		start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		end := start.AddDate(0, 1, 0)
		return start, end
	case "per_cycle":
		// Non-rolling: a stable bucket that only resets via ResetUserQuota
		// (billing events). A far-future end keeps a block sticky until then.
		return cycleEpoch, cycleFuture
	}
	return now, now
}

// flushLoop is the background goroutine that drains dirty counters into the
// DB. Keeps the hot path off the DB; on a 5 s interval, up to 5 s of
// counter writes can be lost on hard crash (acceptable).
func (e *Engine) flushLoop(ctx context.Context) {
	t := time.NewTicker(e.flushInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.stop:
			return
		case <-t.C:
			if err := e.flushOnce(ctx); err != nil {
				log.Warn().Err(err).Msg("quota engine flush failed")
			}
		}
	}
}

// flushOnce adds what each dirty bucket gained since its last flush to the
// database, in batches, and reads back the total of all the instances.
func (e *Engine) flushOnce(ctx context.Context) (err error) {
	type pending struct {
		userID    string
		metric    string
		windowKey string
		value     float64
		resetAt   time.Time
		sh        *shard
		b         *Bucket
		done      bool
	}
	var batch []pending
	for _, sh := range e.shards {
		sh.mu.Lock()
		for userID, user := range sh.counters {
			for _, b := range user {
				if !b.Dirty {
					continue
				}
				batch = append(batch, pending{
					userID:    userID,
					metric:    b.Metric,
					windowKey: b.WindowKey,
					value:     b.Value - b.Saved,
					resetAt:   b.BucketEnd,
					sh:        sh,
					b:         b,
				})
				b.Dirty = false
			}
		}
		sh.mu.Unlock()
	}
	// A failed write puts the buckets back for the next flush, so a user who
	// goes quiet does not lose their last counts.
	defer func() {
		if err != nil {
			for _, p := range batch {
				if !p.done {
					p.sh.mu.Lock()
					p.b.Dirty = true
					p.sh.mu.Unlock()
				}
			}
		}
	}()
	if len(batch) == 0 || e.pool == nil {
		return nil
	}
	// Every instance locks the rows in the same order, so two flushes at the
	// same time cannot deadlock.
	slices.SortFunc(batch, func(a, b pending) int {
		return cmp.Or(cmp.Compare(a.userID, b.userID), cmp.Compare(a.metric, b.metric), cmp.Compare(a.windowKey, b.windowKey))
	})
	const flushChunkSize = 8192
	for start := 0; start < len(batch); start += flushChunkSize {
		chunk := batch[start:min(start+flushChunkSize, len(batch))]
		users := make([]string, len(chunk))
		metrics := make([]string, len(chunk))
		keys := make([]string, len(chunk))
		values := make([]float64, len(chunk))
		resets := make([]time.Time, len(chunk))
		for i, p := range chunk {
			users[i] = p.userID
			metrics[i] = p.metric
			keys[i] = p.windowKey
			values[i] = p.value
			resets[i] = p.resetAt
		}
		bg, cancel := context.WithTimeout(ctx, 10*time.Second)
		var totals map[counterID]float64
		totals, err = e.addCounters(bg, `
			INSERT INTO gateway_quota_counters
				(user_id, metric, window_key, value, reset_at, updated_at)
			SELECT u, m, w, v, r, NOW()
			FROM UNNEST(
				$1::text[],
				$2::text[],
				$3::text[],
				$4::float8[],
				$5::timestamptz[]
			) AS x(u, m, w, v, r)
			ON CONFLICT (user_id, metric, window_key) DO UPDATE
			SET value = gateway_quota_counters.value + EXCLUDED.value,
			    updated_at = NOW()
			RETURNING user_id, metric, window_key, value
		`, users, metrics, keys, values, resets)
		cancel()
		if err != nil {
			return err
		}
		for i := range chunk {
			p := &chunk[i]
			p.done = true
			total, ok := totals[counterID{p.userID, p.metric, p.windowKey}]
			if !ok {
				continue
			}
			p.sh.mu.Lock()
			others := total - p.b.Saved - p.value
			p.b.Value += others
			p.b.Saved = total
			if others > 0 {
				p.sh.dirty[p.userID] = struct{}{}
			}
			p.sh.mu.Unlock()
		}
	}
	return nil
}

type counterID struct{ userID, metric, windowKey string }

func (e *Engine) addCounters(ctx context.Context, sql string, args ...any) (map[counterID]float64, error) {
	rows, err := e.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	totals := map[counterID]float64{}
	for rows.Next() {
		var id counterID
		var total float64
		if err := rows.Scan(&id.userID, &id.metric, &id.windowKey, &total); err != nil {
			return nil, err
		}
		totals[id] = total
	}
	return totals, rows.Err()
}

// supervisorLoop walks dirty users and sets sticky blocks when a quota rule
// is exceeded. Eventually-consistent enforcement: blocks land within
// supervisorTick after the increment that crossed the limit.
func (e *Engine) supervisorLoop(ctx context.Context) {
	t := time.NewTicker(e.supervisorTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.stop:
			return
		case <-t.C:
			e.supervisorTickRun(ctx)
		}
	}
}

func (e *Engine) supervisorTickRun(ctx context.Context) {
	var dirty []string
	for _, sh := range e.shards {
		sh.mu.Lock()
		for u := range sh.dirty {
			dirty = append(dirty, u)
		}
		clear(sh.dirty)
		sh.mu.Unlock()
	}

	if len(dirty) == 0 {
		return
	}
	for _, userID := range dirty {
		e.supervisorCheck(ctx, userID)
	}
}

func (e *Engine) supervisorCheck(ctx context.Context, userID string) {
	e.evaluateAndBlock(ctx, userID)
}

// evaluateAndBlock compares the user's in-RAM counters against their plan
// limits and writes (and returns) a sticky BlockInfo on the first breached
// (metric × window) rule. Cheap: the plan comes from the registry's TTL
// cache and the counters are RAM — no per-call DB roundtrip in steady state.
// Fail-open on plan-resolution failure (same policy as before).
//
// HOT-PATH LATENCY BOUND: plan resolution touches the DB only on a cache
// miss (once per user per userTTL, plus one plans reload per plansTTL) —
// and even then it is hard-capped below so a stalled DB can NEVER hold a
// chat dispatch hostage: past the cap we fail open, exactly like any other
// resolution failure.
func (e *Engine) evaluateAndBlock(ctx context.Context, userID string) *BlockInfo {
	info, _, _ := e.evaluate(ctx, userID, false)
	return info
}

func noRelease() {}

// evaluate is the shared plan-check. It returns (block, overageMode):
//   - block != nil        → the user is over a plan rule with no wallet → refuse.
//   - block == nil, ov=true → over a plan rule BUT the USD wallet has balance →
//     serve this request and let the caller debit the wallet by its real cost.
//   - block == nil, ov=false → within plan → serve normally (no wallet touch).
//
// The wallet lookup is a pure RAM read reached ONLY in the already-rare
// "plan breached" branch; a within-plan request never consults it. No SQL.
func (e *Engine) evaluate(ctx context.Context, userID string, reserve bool) (*BlockInfo, bool, func()) {
	rctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	def, _, err := e.registry.ResolveForUser(rctx, userID)
	cancel()
	if err != nil || def == nil {
		return nil, false, noRelease
	}

	// Already blocked? Reuse until expiry.
	if existing := e.CheckBlock(userID); existing != nil {
		return existing, false, noRelease
	}

	now := time.Now().UTC()

	// Concurrency cap — DORMANT. The plans carry concurrent_sessions values, but
	// the current implementation counts DISTINCT sessions over a 30-min rolling
	// window, which conflates "recent" with "concurrent": a free user (cap 2)
	// with a few tabs gets blocked, and the wallet can't lift it. That wrongly
	// blocked paying/free users, so enforcement is hard-off here until it's
	// redesigned (true live-session tracking + sane defaults + wallet interplay).
	// Keep the code path so re-enabling is a one-line flip.
	if concurrencyEnforced && def.ConcurrentSessions != nil && *def.ConcurrentSessions > 0 {
		if sid := SessionIDFromContext(ctx); sid != "" {
			if block := e.admitConcurrency(userID, sid, *def.ConcurrentSessions, now); block != nil {
				return block, false, noRelease
			}
		}
	}

	// The check and the reservation happen under one lock: each request still
	// in flight counts for the user's usual use of every metric, so parallel
	// requests cannot all pass a limit before any of them is recorded.
	sh := e.shard(userID)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if def.PrepaidOnly != nil && *def.PrepaidOnly {
		if sh.overage[userID] > 0 {
			if release, ok := sh.serveOnWalletLocked(userID, reserve); ok {
				return nil, true, release
			}
			return &BlockInfo{
				UserID: userID, BlockedUntil: now.Add(time.Second), Reason: "wallet_in_use",
				Metric: "cost_usd", Window: "balance",
			}, false, noRelease
		}
		return &BlockInfo{
			UserID: userID, BlockedUntil: now.Add(time.Minute), Reason: "wallet_empty",
			Metric: "cost_usd", Window: "balance",
		}, false, noRelease
	}
	user := sh.counters[userID]
	pending := float64(sh.inflight[userID])
	for _, win := range Windows {
		for _, metricName := range enforcedMetrics {
			m := def.MetricByName(metricName)
			rule := m.RuleByWindow(win.Key)
			if rule == nil || rule.Limit <= 0 {
				continue
			}
			key := BucketKey(metricName, win.Key, now)
			actual := 0.0
			if b := user[key]; b != nil {
				actual = b.Value
			}
			withPending := actual + pending*sh.usualLocked(userID, metricName)
			if withPending >= rule.Limit {
				// Plan rule breached. If the user has a USD wallet, serve on it
				// instead of blocking — cash is consumed AFTER the plan, exactly
				// as intended. No sticky block is set, so the block lifts the
				// instant the wallet runs dry (next request re-evaluates).
				if sh.overage[userID] > 0 {
					if release, ok := sh.serveOnWalletLocked(userID, reserve); ok {
						return nil, true, release
					}
					return &BlockInfo{UserID: userID, BlockedUntil: now.Add(time.Second), Reason: "wallet_in_use",
						Metric: metricName, Window: win.Key, Limit: rule.Limit, Actual: withPending}, false, noRelease
				}
				_, end := windowBucket(now, win.Key)
				info := &BlockInfo{
					UserID:       userID,
					BlockedUntil: end,
					Reason:       "quota_exceeded",
					Metric:       metricName,
					Window:       win.Key,
					Limit:        rule.Limit,
					Actual:       withPending,
				}
				// Only recorded usage makes a block sticky: requests merely in
				// flight may still fail and never count.
				if actual >= rule.Limit {
					sh.blocks[userID] = info
				}
				return info, false, noRelease // one block is enough; stop at the first hit
			}
		}
	}
	if !reserve {
		return nil, false, noRelease
	}
	sh.inflight[userID]++
	var once sync.Once
	return nil, false, func() {
		once.Do(func() {
			sh.mu.Lock()
			if sh.inflight[userID] <= 1 {
				delete(sh.inflight, userID)
			} else {
				sh.inflight[userID]--
			}
			sh.mu.Unlock()
		})
	}
}

// CheckWithOverage is the gate used by the request middleware. It returns
// (block, overageMode): block != nil → refuse; overageMode true → the request
// is served on the USD wallet and the recorder must debit its cost. Pure RAM in
// steady state (sticky-block fast path first), same cost class as CheckBlock.
func (e *Engine) CheckWithOverage(ctx context.Context, userID string) (*BlockInfo, bool) {
	block, overage, _ := e.check(ctx, userID, false)
	return block, overage
}

// Admit is CheckWithOverage for a request about to be served: when the user
// is admitted within the plan, the request holds a place against the
// request limit until release is called.
func (e *Engine) Admit(ctx context.Context, userID string) (*BlockInfo, bool, func()) {
	return e.check(ctx, userID, true)
}

func (e *Engine) check(ctx context.Context, userID string, reserve bool) (*BlockInfo, bool, func()) {
	if IsProjectIdentity(userID) {
		if owner, ok := e.testProjectOwner(userID); ok {
			return e.check(ctx, owner, reserve) // test mode: the creator's own plan
		}
		if release, ok := e.serveOnWallet(userID, reserve); ok {
			return nil, true, release
		}
		return projectBlock(userID, "prepaid balance exhausted"), false, noRelease
	}
	if info := e.CheckBlock(userID); info != nil {
		// A sticky block exists — but if the user has wallet funds, serve on the
		// wallet instead of blocking. The block may have been set before the
		// top-up (or before the wallet was funded), and must never shadow a
		// funded wallet. Pure RAM read (RLock), hot-path safe — only reached in
		// the already-rare "blocked" branch. The block reasserts the instant the
		// wallet empties (next request re-evaluates).
		if release, ok := e.serveOnWallet(userID, reserve); ok {
			return nil, true, release
		}
		return info, false, noRelease
	}
	return e.evaluate(ctx, userID, reserve)
}

// CheckBlockSync is the PRE-DISPATCH gate: sticky-block fast path first
// (pure RAM), then a synchronous evaluation of the live counters against the
// plan so the request that WOULD cross the limit is refused now — not one
// supervisor tick later. Also heals restart amnesia: counters restored by
// Boot get re-evaluated on the user's first request.
func (e *Engine) CheckBlockSync(ctx context.Context, userID string) *BlockInfo {
	if info := e.CheckBlock(userID); info != nil {
		return info
	}
	return e.evaluateAndBlock(ctx, userID)
}

// Boot loads existing counters + blocks from DB into memory. Called once at
// startup so a restart doesn't reset the quota state.
func (e *Engine) Boot(ctx context.Context) error {
	if e.pool == nil {
		return nil
	}
	// Load counters that are still in-window (reset_at in the future).
	rows, err := e.pool.Query(ctx, `
		SELECT user_id, metric, window_key, value, reset_at
		FROM gateway_quota_counters
		WHERE reset_at > NOW()
	`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var userID, metric, windowKey string
		var value float64
		var resetAt time.Time
		if err := rows.Scan(&userID, &metric, &windowKey, &value, &resetAt); err != nil {
			continue
		}
		sh := e.shard(userID)
		sh.mu.Lock()
		user, ok := sh.counters[userID]
		if !ok {
			user = make(map[string]*Bucket)
			sh.counters[userID] = user
		}
		// Recover the (window name, bucket_start) from window_key. The key
		// format is "metric|window|iso_start"; we only need the window name
		// to compute the bucket interval.
		window := windowFromKey(windowKey)
		start, end := windowBucket(resetAt.Add(-time.Hour), window)
		_ = start
		_ = end
		user[windowKey] = &Bucket{
			Metric:      metric,
			Window:      window,
			WindowKey:   windowKey,
			BucketStart: start,
			BucketEnd:   resetAt,
			Value:       value,
			Saved:       value,
			Dirty:       false,
		}
		sh.mu.Unlock()
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Seed the USD wallet mirror so the hot path never has to hit SQL.
	if balances, err := e.pool.LoadOverageBalances(ctx); err == nil {
		e.LoadOverage(balances)
	}
	e.refreshProjects(ctx)
	return nil
}

// RefreshOverage reloads the RAM wallet mirror from the DB. Off the hot path —
// called periodically by the background loop so a peer instance's debits (and
// admin credits) converge without any per-request SQL.
func (e *Engine) RefreshOverage(ctx context.Context) {
	if e.pool == nil {
		return
	}
	seen := e.debitsWritten()
	if balances, err := e.pool.LoadOverageBalances(ctx); err == nil {
		e.loadOverage(balances, seen)
	}
	e.refreshProjects(ctx)
}

func (e *Engine) RefreshUserOverage(ctx context.Context, userID string) {
	if e.pool == nil || userID == "" {
		return
	}
	sh := e.shard(userID)
	written := func() uint64 {
		if d := sh.debits[userID]; d != nil {
			return d.written
		}
		return 0
	}
	// A read during which no debit was written is exact, and one of the first is, unless the user is very busy.
	for last := 2; last >= 0; last-- {
		sh.mu.RLock()
		seen := written()
		sh.mu.RUnlock()
		bal, _, err := e.pool.GetOverage(ctx, userID)
		if err != nil && !errors.Is(err, pgxNoRows()) {
			return
		}
		sh.mu.Lock()
		exact := written() == seen
		if exact || last == 0 {
			sh.setOverageLocked(userID, sh.afterDebitsLocked(userID, bal, seen))
		}
		sh.mu.Unlock()
		if exact {
			return
		}
	}
}

func windowFromKey(windowKey string) string {
	// "<metric>|<window>|<iso_start>"
	first := -1
	for i := 0; i < len(windowKey); i++ {
		if windowKey[i] == '|' {
			first = i
			break
		}
	}
	if first < 0 {
		return ""
	}
	second := -1
	for i := first + 1; i < len(windowKey); i++ {
		if windowKey[i] == '|' {
			second = i
			break
		}
	}
	if second < 0 {
		return windowKey[first+1:]
	}
	return windowKey[first+1 : second]
}
