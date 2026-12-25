package quota

import (
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/db/dbtest"
)

func TestAUsersCallsAddUpAcrossInstances(t *testing.T) {
	pool, ctx := dbtest.Open(t)
	registry := NewRegistry(pool, time.Second, time.Second)
	a, b := NewEngine(pool, registry), NewEngine(pool, registry)
	for range 3 {
		a.Record("kate", []Increment{{Metric: "requests", Delta: 2}})
		b.Record("kate", []Increment{{Metric: "requests", Delta: 5}})
		for _, e := range []*Engine{a, b} {
			if err := e.flushOnce(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	a.Record("kate", []Increment{{Metric: "requests", Delta: 1}})
	if err := a.flushOnce(ctx); err != nil {
		t.Fatal(err)
	}
	month := func(e *Engine) float64 {
		counters, _ := e.Snapshot("kate")
		for _, c := range counters {
			if c.Window == "per_month" {
				return c.Value
			}
		}
		return 0
	}
	if got := month(a); got != 22 {
		t.Errorf("the first instance counts %v calls this month, want 22", got)
	}
	var stored float64
	if err := pool.QueryRow(ctx, `SELECT value FROM gateway_quota_counters WHERE user_id = 'kate' AND window_key LIKE '%|per_month|%'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 22 {
		t.Errorf("the database counts %v calls this month, want 22", stored)
	}
}
