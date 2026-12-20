//go:build integration

package products

import (
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/db/dbtest"
)

func TestSubscriptionsAndUsageSurviveARestart(t *testing.T) {
	pool, ctx := dbtest.Open(t)

	cat, _ := ParseCatalog(zuri)
	now := time.Now().UTC().Truncate(time.Second)
	sub := Subscription{UserID: "u1", Product: "zuri", Tier: "pro", Status: "active", Interval: "month", StripeSubscriptionID: "sub_1", PeriodStart: now.Add(-time.Hour), PeriodEnd: now.Add(700 * time.Hour)}
	first := NewStore(pool, cat)
	if err := first.Save(ctx, sub); err != nil {
		t.Fatal(err)
	}
	first.Record(sub, 3.25)
	first.Record(sub, 1.75)
	if err := first.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	restarted := NewStore(pool, cat)
	if err := restarted.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	got, ok := restarted.Subscription("u1", "zuri")
	if !ok || got.Tier != "pro" || got.StripeSubscriptionID != "sub_1" || !got.PeriodEnd.Equal(sub.PeriodEnd) {
		t.Fatalf("subscription after restart: %+v", got)
	}
	if used := restarted.Used(got); used < 4.99 || used > 5.01 {
		t.Fatalf("usage after restart: %v", used)
	}
	if _, ok := restarted.BySubscriptionID("sub_1"); !ok {
		t.Fatal("found by stripe id after restart")
	}

	canceled := got
	canceled.Status = "canceled"
	if err := restarted.Save(ctx, canceled); err != nil {
		t.Fatal(err)
	}
	again := NewStore(pool, cat)
	_ = again.Reload(ctx)
	if _, _, routed := again.Route("u1", "tide-craft", time.Now()); routed {
		t.Fatal("a canceled subscription stays canceled after a restart")
	}
}
