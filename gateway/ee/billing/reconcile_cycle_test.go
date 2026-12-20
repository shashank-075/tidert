package billing

import (
	"testing"
	"time"
)

func TestCycleAction(t *testing.T) {
	jul1 := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	aug1 := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name        string
		periodStart int64
		marker      *time.Time
		want        cycleDecision
	}{
		{"no period info", 0, nil, cycleSkip},
		{"first observation backfills", aug1.Unix(), nil, cycleBackfill},
		{"same cycle already reset", jul1.Unix(), &jul1, cycleSkip},
		{"older than marker (clock skew / stale)", jul1.Unix(), &aug1, cycleSkip},
		{"genuine rollover to next cycle", aug1.Unix(), &jul1, cycleReset},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cycleAction(tc.periodStart, tc.marker); got != tc.want {
				t.Fatalf("cycleAction=%d, want %d", got, tc.want)
			}
		})
	}
}
