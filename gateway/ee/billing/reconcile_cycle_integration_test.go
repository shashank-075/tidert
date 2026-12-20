//go:build integration

// Integration test for the per_cycle rollover reset path. Spins a real
// Postgres, drives reconcileCycle end-to-end (DB delete + marker advance),
// and asserts both the reset and the no-double-reset guarantee.
//
//	go test -tags=integration -v ./internal/billing/ -run TestIntegration_CycleReset -timeout 5m
//
// Requires Docker.

package billing

import (
	"context"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/ee/billingdb"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/db/dbtest"
	"github.com/tidert/tidert/gateway/internal/quota"
)

func newCyclePool(t *testing.T) (*db.Pool, context.Context) {
	return dbtest.Open(t)
}

func perCycleValue(t *testing.T, pool *db.Pool, ctx context.Context, uid string) (float64, bool) {
	t.Helper()
	var v float64
	err := pool.QueryRow(ctx,
		`SELECT value FROM gateway_quota_counters WHERE user_id=$1 AND window_key LIKE '%per_cycle%'`,
		uid).Scan(&v)
	if err != nil {
		return 0, false
	}
	return v, true
}

func TestIntegration_CycleReset(t *testing.T) {
	pool, ctx := newCyclePool(t)
	eng := quota.NewEngine(pool, quota.NewRegistry(pool, time.Second, time.Second))
	rc := &Reconciler{DB: pool, Quota: eng}

	uid := "user-cycle"
	jul1 := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	aug1 := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)

	seedCounter := func(val float64) {
		if _, err := pool.Exec(ctx,
			`INSERT INTO gateway_quota_counters (user_id, metric, window_key, value, reset_at)
			 VALUES ($1,'cost_usd','cost_usd|per_cycle|2000-01-01T00:00:00+00:00',$2,'2999-01-01')
			 ON CONFLICT (user_id, metric, window_key) DO UPDATE SET value=EXCLUDED.value`, uid, val); err != nil {
			t.Fatalf("seed counter: %v", err)
		}
	}

	// Subscriber whose per_cycle was last reset for the July period, sitting
	// on an inflated counter.
	if _, err := pool.Exec(ctx,
		`INSERT INTO gateway_stripe_customers (user_id, stripe_customer_id, stripe_subscription_id, subscription_status, cycle_reset_at)
		 VALUES ($1,'cus_1','sub_1','active',$2)`, uid, jul1); err != nil {
		t.Fatalf("seed customer: %v", err)
	}
	seedCounter(24080)

	// 1) Same cycle (July) → NO reset.
	cust := billingdb.StripeCustomer{UserID: uid, CycleResetAt: &jul1}
	did, err := rc.reconcileCycle(ctx, cust, jul1.Unix())
	if err != nil {
		t.Fatalf("same-cycle: %v", err)
	}
	if did {
		t.Fatal("must NOT reset within the same cycle")
	}
	if v, ok := perCycleValue(t, pool, ctx, uid); !ok || v != 24080 {
		t.Fatalf("counter must be untouched, got %v ok=%v", v, ok)
	}

	// 2) Rollover to August → RESET (counter deleted) + marker advanced.
	did, err = rc.reconcileCycle(ctx, cust, aug1.Unix())
	if err != nil {
		t.Fatalf("rollover: %v", err)
	}
	if !did {
		t.Fatal("must reset on genuine rollover")
	}
	if _, ok := perCycleValue(t, pool, ctx, uid); ok {
		t.Fatal("per_cycle counter must be cleared after reset")
	}
	var marker time.Time
	if err := pool.QueryRow(ctx,
		`SELECT cycle_reset_at FROM gateway_stripe_customers WHERE user_id=$1`, uid).Scan(&marker); err != nil {
		t.Fatalf("read marker: %v", err)
	}
	if marker.Unix() != aug1.Unix() {
		t.Fatalf("marker must advance to Aug, got %v", marker)
	}

	// 3) New usage in the August cycle, reconciler runs again for the SAME
	//    period → must NOT wipe it (no double reset).
	seedCounter(5)
	cust.CycleResetAt = &aug1
	did, err = rc.reconcileCycle(ctx, cust, aug1.Unix())
	if err != nil {
		t.Fatalf("idempotency: %v", err)
	}
	if did {
		t.Fatal("must NOT reset again for the same already-reset cycle")
	}
	if v, ok := perCycleValue(t, pool, ctx, uid); !ok || v != 5 {
		t.Fatalf("new-cycle usage must be preserved, got %v ok=%v", v, ok)
	}
}

func TestIntegration_ARenewalKeepsTheDayAndWeekCounters(t *testing.T) {
	pool, ctx := newCyclePool(t)
	eng := quota.NewEngine(pool, quota.NewRegistry(pool, time.Second, time.Second))
	rc := &Reconciler{DB: pool, Quota: eng}
	uid := "user-renew"
	jul1 := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	aug1 := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx,
		`INSERT INTO gateway_stripe_customers (user_id, stripe_customer_id, stripe_subscription_id, subscription_status, cycle_reset_at)
		 VALUES ($1,'cus_2','sub_2','active',$2)`, uid, jul1); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ key string }{
		{"requests|per_cycle|2000-01-01T00:00:00+00:00"},
		{"requests|per_day|2026-08-01T00:00:00+00:00"},
		{"requests|per_week|2026-07-27T00:00:00+00:00"},
	} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO gateway_quota_counters (user_id, metric, window_key, value, reset_at) VALUES ($1,'requests',$2,40,'2999-01-01')`,
			uid, c.key); err != nil {
			t.Fatal(err)
		}
	}
	did, err := rc.reconcileCycle(ctx, billingdb.StripeCustomer{UserID: uid, CycleResetAt: &jul1}, aug1.Unix())
	if err != nil || !did {
		t.Fatalf("rollover: %v %v", did, err)
	}
	var left []string
	rows, err := pool.Query(ctx, `SELECT window_key FROM gateway_quota_counters WHERE user_id=$1 ORDER BY window_key`, uid)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		left = append(left, k)
	}
	rows.Close()
	if len(left) != 2 || left[0] != "requests|per_day|2026-08-01T00:00:00+00:00" || left[1] != "requests|per_week|2026-07-27T00:00:00+00:00" {
		t.Fatalf("a renewal must clear only the billing-period budget, left %v", left)
	}
}
