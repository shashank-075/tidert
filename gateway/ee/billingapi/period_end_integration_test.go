//go:build integration

package billingapi

import (
	"context"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/ee/billingdb"
	"github.com/tidert/tidert/gateway/internal/config"
	"github.com/tidert/tidert/gateway/internal/extension"
)

func TestBillingGivesTheEndOfTheUsersPaidPeriod(t *testing.T) {
	t.Setenv("TIDE_GATEWAY_STRIPE_SECRET_KEY", "")
	t.Setenv("TIDE_GATEWAY_PRODUCTS", "")
	pool, ctx := newDunningPool(t)
	end := time.Date(2027, 1, 19, 0, 0, 0, 0, time.UTC)
	if err := billingdb.New(pool).UpsertStripeSubscription(ctx, billingdb.StripeCustomer{
		UserID: "paying", CustomerID: "cus_paying", SubscriptionID: "sub_1", Status: "active", CurrentPeriodEnd: &end,
	}); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cfg := config.Config{}
	f, err := Start(runCtx, extension.Host{Config: &cfg, DB: pool})
	if err != nil {
		t.Fatal(err)
	}
	if f.PeriodEnd == nil {
		t.Fatal("billing on a database gives the paid period")
	}
	if got, ok := f.PeriodEnd(ctx, "paying"); !ok || !got.Equal(end) {
		t.Fatalf("paid period of a subscriber: %v %v", got, ok)
	}
	if _, ok := f.PeriodEnd(ctx, "free"); ok {
		t.Fatal("a user with no subscription has no paid period")
	}
	if f.Gate != nil || f.Cost != nil {
		t.Fatal("with no product catalog the request path calls nothing")
	}
}
