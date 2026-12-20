package directory

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

func TestDirectory_ConcurrentSawDeduplicatesAcrossShards(t *testing.T) {
	d := New(nil)
	const users = 10_000
	var wg sync.WaitGroup
	wg.Add(16)
	for range 16 {
		go func() {
			defer wg.Done()
			for i := range users {
				u := "u-" + strconv.Itoa(i)
				d.Saw(u, u+"@example.com", "User")
			}
		}()
	}
	wg.Wait()

	totalPending := 0
	nonEmptyShards := 0
	for i := range d.shards {
		n := len(d.shards[i].pending)
		totalPending += n
		if n > 0 {
			nonEmptyShards++
		}
	}
	if totalPending != users {
		t.Fatalf("pending = %d, want %d", totalPending, users)
	}
	if nonEmptyShards < 200 {
		t.Fatalf("nonEmptyShards = %d, expected wide distribution across 256 shards", nonEmptyShards)
	}
}

func BenchmarkDirectory_SawParallel(b *testing.B) {
	const numUsers = 32_768
	users := make([]string, numUsers)
	emails := make([]string, numUsers)
	for i := range numUsers {
		u := "user-" + strconv.Itoa(i)
		users[i] = u
		emails[i] = u + "@tide.dev"
	}
	d := New(nil)
	for i := range numUsers {
		d.Saw(users[i], emails[i], "Dev")
	}

	var seq atomic.Uint64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			idx := seq.Add(1) & (numUsers - 1)
			d.Saw(users[idx], emails[idx], "Dev")
		}
	})
}
