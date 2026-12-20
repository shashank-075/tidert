package ratelimit

import (
	"hash/maphash"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"github.com/tidert/tidert/gateway/internal/safego"
)

const (
	limiterShardCount  = 256
	maxBucketsPerShard = 4096
)

var limiterSeed = maphash.MakeSeed()

type limiterShard struct {
	mu      sync.RWMutex
	buckets map[string]*entry
}

type Limiter struct {
	rps    rate.Limit
	burst  int
	shards [limiterShardCount]limiterShard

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
	l := &Limiter{
		rps:      rate.Limit(rps),
		burst:    burst,
		maxAge:   10 * time.Minute,
		gcPeriod: time.Minute,
	}
	for i := range l.shards {
		l.shards[i].buckets = make(map[string]*entry)
	}
	return l
}

func (l *Limiter) shard(key string) *limiterShard {
	return &l.shards[maphash.String(limiterSeed, key)&(limiterShardCount-1)]
}

func (l *Limiter) Allow(userID string) bool {
	now := time.Now()
	nowNano := now.UnixNano()
	sh := l.shard(userID)

	sh.mu.RLock()
	e := sh.buckets[userID]
	sh.mu.RUnlock()

	if e == nil {
		sh.mu.Lock()
		e = sh.buckets[userID]
		if e == nil {
			if len(sh.buckets) >= maxBucketsPerShard {
				l.evictInShardLocked(sh, nowNano)
			}
			e = &entry{limiter: rate.NewLimiter(l.rps, l.burst)}
			e.lastSeen.Store(nowNano)
			sh.buckets[userID] = e
		}
		sh.mu.Unlock()
	} else {
		e.lastSeen.Store(nowNano)
	}

	if next := l.nextGC.Load(); nowNano >= next && l.nextGC.CompareAndSwap(next, now.Add(l.gcPeriod).UnixNano()) {
		safego.Go("ratelimit.gc", func() { l.gc(now) })
	}
	return e.limiter.Allow()
}

func (l *Limiter) evictInShardLocked(sh *limiterShard, nowNano int64) {
	cutoff := nowNano - int64(l.maxAge)
	evicted := 0
	var oldestKey string
	var oldestSeen int64
	sampled := 0
	for k, v := range sh.buckets {
		seen := v.lastSeen.Load()
		if seen < cutoff {
			delete(sh.buckets, k)
			evicted++
			if evicted >= 64 {
				return
			}
			continue
		}
		if sampled < 16 {
			if oldestKey == "" || seen < oldestSeen {
				oldestKey = k
				oldestSeen = seen
			}
			sampled++
			if evicted > 0 && sampled >= 16 {
				return
			}
		} else if evicted > 0 {
			return
		} else {
			break
		}
	}
	if evicted == 0 && oldestKey != "" {
		delete(sh.buckets, oldestKey)
	}
}

func (l *Limiter) gc(now time.Time) {
	if !l.gcMu.TryLock() {
		return
	}
	defer l.gcMu.Unlock()
	l.sweeps.Add(1)
	cutoff := now.Add(-l.maxAge).UnixNano()
	for i := range l.shards {
		sh := &l.shards[i]
		sh.mu.Lock()
		for k, e := range sh.buckets {
			if e.lastSeen.Load() < cutoff {
				delete(sh.buckets, k)
			}
		}
		sh.mu.Unlock()
	}
}

func (l *Limiter) Size() int {
	n := 0
	for i := range l.shards {
		sh := &l.shards[i]
		sh.mu.RLock()
		n += len(sh.buckets)
		sh.mu.RUnlock()
	}
	return n
}

func (l *Limiter) Snapshot(userID string) (limit int, remaining int, resetSeconds int) {
	limit = l.burst
	sh := l.shard(userID)
	sh.mu.RLock()
	e := sh.buckets[userID]
	sh.mu.RUnlock()
	if e != nil {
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
