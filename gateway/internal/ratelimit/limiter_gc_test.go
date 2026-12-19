package ratelimit

import (
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestLimiter_TheIdleSweepRunsAtMostOncePerInterval(t *testing.T) {
	l := New(1000, 1000)
	for i := 0; i < 20000; i++ {
		l.Allow("u" + strconv.Itoa(i))
	}
	time.Sleep(50 * time.Millisecond)
	if n := l.sweeps.Load(); n > 1 {
		t.Fatalf("20000 requests swept the whole map %d times", n)
	}
}

func TestLimiter_IdleUsersAreForgotten(t *testing.T) {
	l := New(10, 10)
	l.maxAge = time.Millisecond
	l.Allow("old")
	time.Sleep(5 * time.Millisecond)
	l.gc(time.Now())
	if l.Size() != 0 {
		t.Fatal("an idle user stays in memory")
	}
}

func TestLimiter_ExceedingLegacy64KUsersNeverTriggersSharedFalse429(t *testing.T) {
	l := New(0.1, 1)
	for i := 0; i < 80_000; i++ {
		uid := "user-" + strconv.Itoa(i)
		if !l.Allow(uid) {
			t.Fatalf("distinct user %d (%s) received false 429", i, uid)
		}
	}
}

func TestLimiter_ShardEvictionCapsBucketCount(t *testing.T) {
	l := New(10, 2)
	sh := &l.shards[0]
	now := time.Now().UnixNano()
	sh.mu.Lock()
	for i := 0; i < maxBucketsPerShard+128; i++ {
		uid := "shard0-" + strconv.Itoa(i)
		if len(sh.buckets) >= maxBucketsPerShard {
			l.evictInShardLocked(sh, now)
		}
		e := &entry{}
		e.lastSeen.Store(now + int64(i))
		sh.buckets[uid] = e
	}
	got := len(sh.buckets)
	sh.mu.Unlock()
	if got > maxBucketsPerShard {
		t.Fatalf("shard size = %d, want <= %d", got, maxBucketsPerShard)
	}
}

func BenchmarkLimiter_AllowParallel100KUsers(b *testing.B) {
	const numUsers = 100_000
	users := make([]string, numUsers)
	for i := range numUsers {
		users[i] = "user-" + strconv.Itoa(i)
	}
	l := New(100_000, 200_000)
	for _, u := range users {
		l.Allow(u)
	}
	var seq atomic.Uint64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			idx := seq.Add(1) % numUsers
			l.Allow(users[idx])
		}
	})
}
