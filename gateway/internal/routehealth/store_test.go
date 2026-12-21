package routehealth

import (
	"math"
	"sync"
	"testing"
	"time"
)

func TestStoreUnknownCredentialDefaults(t *testing.T) {
	s := New()
	if h := s.Lookup("missing"); h != nil {
		t.Fatalf("Lookup(missing) = %+v, want nil", h)
	}
	if s.IsBlocked("missing") {
		t.Fatal("IsBlocked(missing) = true, want false")
	}
	if got := s.Inflight("missing"); got != 0 {
		t.Fatalf("Inflight(missing) = %d, want 0", got)
	}
	if got := s.RateLimitRemaining("missing"); got != -1 {
		t.Fatalf("RateLimitRemaining(missing) = %d, want -1", got)
	}
	if got := s.LatencyEWMAMs("missing"); got != 0 {
		t.Fatalf("LatencyEWMAMs(missing) = %v, want 0", got)
	}
	if all := s.All(); len(all) != 0 {
		t.Fatalf("All() len = %d, want 0", len(all))
	}
}

func TestMarkFailureAndAutoBlock(t *testing.T) {
	s := New()
	s.MarkFailure("cred-1", "upstream_5xx", "502 bad gateway", 502)
	if s.IsBlocked("cred-1") {
		t.Fatal("blocked after 1 failure, want false")
	}
	s.MarkFailure("cred-1", "rate_limit", "429 too many", 429)
	if s.IsBlocked("cred-1") {
		t.Fatal("blocked after 2 failures, want false")
	}
	s.MarkFailure("cred-1", "rate_limit", "429 again", 429)
	if !s.IsBlocked("cred-1") {
		t.Fatal("expected auto-block after 3 consecutive failures")
	}

	h := s.Lookup("cred-1")
	if h == nil {
		t.Fatal("Lookup(cred-1) = nil")
	}
	if h.ConsecutiveFails != 3 || h.Consecutive429s != 2 || h.TotalDispatched != 3 {
		t.Fatalf("unexpected counters: %+v", h)
	}
	if h.BlockReason != "rate_limit" || h.LastError != "429 again" {
		t.Fatalf("unexpected error/reason: %+v", h)
	}
	if h.BlockedUntil.IsZero() || !time.Now().Before(h.BlockedUntil) {
		t.Fatalf("expected future BlockedUntil, got %v", h.BlockedUntil)
	}
}

func TestMarkFailureWithPolicy(t *testing.T) {
	tests := []struct {
		name             string
		failsBeforeBlock int
		cooldownS        int
		calls            int
		wantBlocked      bool
	}{
		{name: "fail-fast threshold 1", failsBeforeBlock: 1, cooldownS: 60, calls: 1, wantBlocked: true},
		{name: "defaults when non-positive", failsBeforeBlock: 0, cooldownS: -5, calls: 2, wantBlocked: false},
		{name: "defaults block on 3rd", failsBeforeBlock: 0, cooldownS: 0, calls: 3, wantBlocked: true},
		{name: "enterprise threshold 5 not yet blocked", failsBeforeBlock: 5, cooldownS: 10, calls: 4, wantBlocked: false},
		{name: "enterprise threshold 5 blocked", failsBeforeBlock: 5, cooldownS: 10, calls: 5, wantBlocked: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := New()
			for i := 0; i < tc.calls; i++ {
				s.MarkFailureWithPolicy("cred", "err", "boom", 500, tc.failsBeforeBlock, tc.cooldownS)
			}
			if got := s.IsBlocked("cred"); got != tc.wantBlocked {
				t.Fatalf("IsBlocked() = %v, want %v", got, tc.wantBlocked)
			}
		})
	}
}

func TestMarkBlockedAndMarkSuccessAndReset(t *testing.T) {
	s := New()

	// Permanent block (zero BlockedUntil).
	s.MarkBlocked("perm", time.Time{}, "invalid_key")
	if !s.IsBlocked("perm") {
		t.Fatal("expected permanent block to report IsBlocked=true")
	}
	// MarkSuccess should not clear a permanent (zero BlockedUntil) sticky block.
	s.MarkSuccess("perm")
	if !s.IsBlocked("perm") {
		t.Fatal("expected permanent block to remain blocked after MarkSuccess")
	}

	// Active future sticky block is preserved by MarkSuccess.
	s.MarkBlocked("sticky", time.Now().Add(time.Hour), "out_of_credit")
	s.MarkSuccess("sticky")
	if !s.IsBlocked("sticky") {
		t.Fatal("expected unexpired sticky block to remain blocked after MarkSuccess")
	}

	// Expired block is cleared by MarkSuccess and reports IsBlocked=false.
	s.MarkBlocked("expired", time.Now().Add(-time.Second), "cooldown")
	if s.IsBlocked("expired") {
		t.Fatal("expected expired block to report IsBlocked=false")
	}
	s.MarkSuccess("expired")
	if h := s.Lookup("expired"); h == nil || h.Blocked || h.BlockReason != "" || !h.BlockedUntil.IsZero() {
		t.Fatalf("expected MarkSuccess to clear expired block, got %+v", h)
	}

	// Reset clears block and failure counters while preserving TotalDispatched and LastSuccessAt.
	s.MarkSuccess("reset-me")
	s.MarkFailure("reset-me", "rate_limit", "429", 429)
	s.MarkBlocked("reset-me", time.Now().Add(time.Hour), "manual")
	s.Reset("reset-me")
	h := s.Lookup("reset-me")
	if h == nil || h.Blocked || h.ConsecutiveFails != 0 || h.Consecutive429s != 0 || h.LastError != "" {
		t.Fatalf("expected Reset to clear gating state, got %+v", h)
	}
	if h.TotalDispatched != 2 || h.LastSuccessAt.IsZero() {
		t.Fatalf("expected Reset to preserve historical counters, got %+v", h)
	}
}

func TestRateLimitAndLatencyEWMA(t *testing.T) {
	s := New()
	s.MarkSuccess("rl")
	if got := s.RateLimitRemaining("rl"); got != -1 {
		t.Fatalf("fresh entry RateLimitRemaining = %d, want -1", got)
	}
	resetAt := time.Now().Add(time.Minute)
	s.UpdateRateLimit("rl", 0, 100, resetAt)
	if got := s.RateLimitRemaining("rl"); got != 0 {
		t.Fatalf("RateLimitRemaining = %d, want 0", got)
	}
	s.UpdateRateLimit("rl", -1, -1, time.Time{})
	if got := s.RateLimitRemaining("rl"); got != -1 {
		t.Fatalf("unknown RateLimitRemaining = %d, want -1", got)
	}

	// Negative latency samples are ignored.
	s.RecordLatency("lat", -10)
	if got := s.LatencyEWMAMs("lat"); got != 0 {
		t.Fatalf("negative latency changed EWMA to %v, want 0", got)
	}
	// First sample wins outright.
	s.RecordLatency("lat", 200)
	if got := s.LatencyEWMAMs("lat"); got != 200 {
		t.Fatalf("first latency = %v, want 200", got)
	}
	// Subsequent sample uses alpha=0.2: 200*0.8 + 100*0.2 = 180.
	s.RecordLatency("lat", 100)
	if got := s.LatencyEWMAMs("lat"); math.Abs(got-180) > 1e-9 {
		t.Fatalf("second latency EWMA = %v, want 180", got)
	}
}

func TestInflightSnapshotAndAll(t *testing.T) {
	s := New()
	s.IncInflight("only-inflight")
	s.IncInflight("only-inflight")
	if got := s.Inflight("only-inflight"); got != 2 {
		t.Fatalf("Inflight = %d, want 2", got)
	}
	if h := s.Lookup("only-inflight"); h == nil || h.Inflight != 2 || h.CredID != "only-inflight" {
		t.Fatalf("Lookup(only-inflight) = %+v", h)
	}

	s.MarkSuccess("tracked")
	s.IncInflight("tracked")

	all := s.All()
	if len(all) != 2 || all["only-inflight"].Inflight != 2 || all["tracked"].Inflight != 1 {
		t.Fatalf("unexpected All() map: %+v", all)
	}

	// Mutating a returned snapshot must not mutate store state.
	snap := s.Lookup("tracked")
	snap.Blocked = true
	snap.BlockReason = "mutated"
	if s.IsBlocked("tracked") {
		t.Fatal("mutating Lookup snapshot mutated store")
	}

	// DecInflight underflow guard clamps to 0.
	s.DecInflight("only-inflight")
	s.DecInflight("only-inflight")
	s.DecInflight("only-inflight")
	if got := s.Inflight("only-inflight"); got != 0 {
		t.Fatalf("Inflight after underflow = %d, want 0", got)
	}
}

func TestStoreConcurrentAccess(t *testing.T) {
	s := New()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				s.IncInflight("shared")
				s.RecordLatency("shared", float64(10+id))
				if j%2 == 0 {
					s.MarkSuccess("shared")
				} else {
					s.MarkFailure("shared", "5xx", "err", 500)
				}
				_ = s.Lookup("shared")
				_ = s.IsBlocked("shared")
				_ = s.All()
				s.DecInflight("shared")
			}
		}(i)
	}
	wg.Wait()
	if got := s.Inflight("shared"); got != 0 {
		t.Fatalf("Inflight after concurrent test = %d, want 0", got)
	}
}
