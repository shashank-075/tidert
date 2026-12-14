package evals

import (
	"testing"
	"time"
)

func TestBucket_ACallEndingInTheMillisecondAMessageStartsBelongsToIt(t *testing.T) {
	first := time.Date(2026, 12, 14, 4, 47, 58, 6_152_883, time.UTC).UnixNano()
	second := time.Date(2026, 12, 14, 4, 47, 59, 29_016_523, time.UTC).UnixNano()
	callOne := time.Date(2026, 12, 14, 4, 47, 58, 30_000_000, time.UTC).UnixNano()
	callTwo := time.Date(2026, 12, 14, 4, 47, 59, 29_000_000, time.UTC).UnixNano()
	events := []usageEvent{{at: callOne, u: Usage{Calls: 1}}, {at: callTwo, u: Usage{Calls: 1}}}

	got := bucket(events, []int64{first, second}, 0)
	if got[0].Calls != 1 || got[1].Calls != 1 {
		t.Fatalf("each message gets its own call: %+v", got)
	}
	if only := bucket(events, []int64{first}, second); only[0].Calls != 1 {
		t.Fatalf("a call of the next message is not counted in this one: %+v", only)
	}
}
