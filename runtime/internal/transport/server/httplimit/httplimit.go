// Package httplimit is the daemon's per-source-IP HTTP flood guard.
//
// Design constraint (hard): the check must never add I/O to the request hot
// path — no syscall, no DB, no network, no allocation in the common case. Each
// Allow() is a sync.Map load plus a short uncontended per-bucket mutex holding
// only arithmetic (a few dozen nanoseconds). Idle buckets are swept by a
// background janitor, off the hot path, so many distinct IPs can't grow memory
// without bound.
//
// It is deliberately dependency-free (no golang.org/x/time/rate): a plain
// token bucket is enough and keeps the module graph unchanged.
package httplimit

import (
	"encoding/json"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const maxLimiterBuckets = 65536

type Limiter struct {
	rps     float64
	burst   float64
	buckets sync.Map
	count   atomic.Int64

	stop chan struct{}
}

type bucket struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}

// New returns a limiter of rps sustained requests/second and burst bucket
// depth. rps<=0 or burst<=0 returns nil (disabled), so the caller gets the
// always-allow fast path with no per-request cost at all.
func New(rps float64, burst int) *Limiter {
	if rps <= 0 || burst <= 0 {
		return nil
	}
	l := &Limiter{rps: rps, burst: float64(burst), stop: make(chan struct{})}
	safego.Go("httplimit.janitor", func() { l.janitor() })
	return l
}

// Allow reports whether a request from key may proceed, consuming one token.
// nil receiver = always allow. No I/O, no allocation on the steady path.
func (l *Limiter) Allow(key string) bool {
	if l == nil {
		return true
	}
	now := time.Now()
	v, ok := l.buckets.Load(key)
	if !ok {
		if l.count.Load() >= maxLimiterBuckets {
			return false
		}
		var loaded bool
		v, loaded = l.buckets.LoadOrStore(key, &bucket{tokens: l.burst, last: now})
		if !loaded {
			l.count.Add(1)
		}
	}
	b := v.(*bucket)
	b.mu.Lock()
	// Refill by elapsed time, capped at burst.
	b.tokens += now.Sub(b.last).Seconds() * l.rps
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	allowed := b.tokens >= 1
	if allowed {
		b.tokens--
	}
	b.mu.Unlock()
	return allowed
}

// Stop ends the janitor. Safe to call once; nil receiver is a no-op.
func (l *Limiter) Stop() {
	if l == nil || l.stop == nil {
		return
	}
	close(l.stop)
}

// janitor drops buckets that have been full and idle for a while, so a flood
// from many distinct IPs can't retain memory forever. Runs off the hot path.
func (l *Limiter) janitor() {
	t := time.NewTicker(2 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case now := <-t.C:
			l.buckets.Range(func(k, v any) bool {
				b := v.(*bucket)
				b.mu.Lock()
				idle := now.Sub(b.last) > 5*time.Minute
				full := b.tokens >= l.burst
				b.mu.Unlock()
				if idle && full {
					if _, existed := l.buckets.LoadAndDelete(k); existed {
						l.count.Add(-1)
					}
				}
				return true
			})
		}
	}
}

// Middleware returns a chi/net-http middleware that rejects requests exceeding
// the per-IP limit with a structured 429. keyFn extracts the client key
// (typically r.RemoteAddr, already normalized by chi's RealIP middleware).
// A nil Limiter yields a passthrough with no wrapper cost.
func Middleware(l *Limiter, keyFn func(*http.Request) string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if l == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !l.Allow(keyFn(r)) {
				writeTooMany(w)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// tooManyBody is the structured shape the web maps to its rate-limit banner.
// Kept minimal here (Tranche 1); Tranche 2 adds plan_tier/upgrade fields.
var tooManyBody = mustJSON(map[string]any{
	"error": map[string]any{
		"code":     "rate_limited",
		"category": "rate_limit",
		"resource": "http",
		"message":  "Too many requests. Please slow down and try again.",
	},
})

func writeTooMany(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", "1")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write(tooManyBody)
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
