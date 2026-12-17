// Lock-free per-user rate limiter. Buckets live in a sync.Map so concurrent
// Allow() calls from different users never serialise on a shared mutex; each
// bucket's golang.org/x/time/rate.Limiter is already goroutine-safe.
package ratelimit

import (
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"github.com/tidert/tidert/gateway/internal/safego"
)

const maxLimiterBuckets = 65536

type Limiter struct {
	rps      rate.Limit
	burst    int
	buckets  sync.Map
	count    atomic.Int64
	overflow *rate.Limiter

	maxAge   time.Duration
	gcMu     sync.Mutex
	nextGC   atomic.Int64
	gcPeriod time.Duration
	sweeps   atomic.Int64
}

type entry struct {
	limiter  *rate.Limiter
	lastSeen atomic.Int64
}

func New(rps float64, burst int) *Limiter {
	return &Limiter{
		rps:      rate.Limit(rps),
		burst:    burst,
		overflow: rate.NewLimiter(rate.Limit(rps), burst),
		maxAge:   10 * time.Minute,
		gcPeriod: time.Minute,
	}
}

func (l *Limiter) Allow(userID string) bool {
	now := time.Now()
	var e *entry
	if v, ok := l.buckets.Load(userID); ok {
		e = v.(*entry)
	} else {
		if l.count.Load() >= maxLimiterBuckets {
			safego.Go("ratelimit.gc", func() { l.gc(now) })
			return l.overflow.Allow()
		}
		fresh := &entry{limiter: rate.NewLimiter(l.rps, l.burst)}
		fresh.lastSeen.Store(now.UnixNano())
		if actual, loaded := l.buckets.LoadOrStore(userID, fresh); loaded {
			e = actual.(*entry)
		} else {
			l.count.Add(1)
			e = fresh
		}
	}
	e.lastSeen.Store(now.UnixNano())

	if next := l.nextGC.Load(); now.UnixNano() >= next && l.nextGC.CompareAndSwap(next, now.Add(l.gcPeriod).UnixNano()) {
		safego.Go("ratelimit.gc", func() { l.gc(now) })
	}
	return e.limiter.Allow()
}

func (l *Limiter) gc(now time.Time) {
	if !l.gcMu.TryLock() {
		return
	}
	defer l.gcMu.Unlock()
	l.sweeps.Add(1)
	cutoff := now.Add(-l.maxAge).UnixNano()
	l.buckets.Range(func(k, v any) bool {
		e := v.(*entry)
		if e.lastSeen.Load() < cutoff {
			if _, loaded := l.buckets.LoadAndDelete(k); loaded {
				l.count.Add(-1)
			}
		}
		return true
	})
}

func (l *Limiter) Size() int {
	n := 0
	l.buckets.Range(func(_, _ any) bool { n++; return true })
	return n
}

// Snapshot returns the user's current token budget so middleware can
// expose X-RateLimit-* headers (Limit / Remaining / Reset). Reset is
// in seconds-from-now until the bucket refills to full burst. Returns
// (burst, burst, 0) for users that have never been seen — they have a
// full budget. Read-only, never mutates state.
func (l *Limiter) Snapshot(userID string) (limit int, remaining int, resetSeconds int) {
	limit = l.burst
	if v, ok := l.buckets.Load(userID); ok {
		e := v.(*entry)
		// rate.Limiter.Tokens() returns the float bucket level at this
		// instant. Floor to int for header transport.
		tokens := e.limiter.Tokens()
		if tokens < 0 {
			tokens = 0
		}
		if tokens > float64(l.burst) {
			tokens = float64(l.burst)
		}
		remaining = int(tokens)
		if l.rps > 0 && remaining < l.burst {
			missing := float64(l.burst) - tokens
			resetSeconds = int(missing/float64(l.rps)) + 1
		}
		return
	}
	return limit, limit, 0
}
