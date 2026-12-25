package globalcost

import (
	"math"
	"testing"

	"github.com/tidert/tidert/gateway/internal/db/dbtest"
)

func TestTheCapCountsTheSpendingOfEveryInstance(t *testing.T) {
	pool, ctx := dbtest.Open(t)
	a, b := New(10, PeriodMonthly, pool), New(10, PeriodMonthly, pool)
	for range 3 {
		a.Record(2)
		b.Record(2)
		for _, tr := range []*Tracker{a, b, a} {
			if err := tr.Sync(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, tr := range map[string]*Tracker{"first": a, "second": b} {
		if ok, spent, _ := tr.Allow(); ok || math.Abs(spent-12) > 1e-9 {
			t.Errorf("%s instance: allowed=%v spent=%v, want refused at 12", name, ok, spent)
		}
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM gateway_global_cost`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Errorf("%d rows, want one per instance", rows)
	}
}
