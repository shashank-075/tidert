package products

import (
	"context"
	"testing"
	"time"
)

const zuri = `[{"id":"zuri","name":"Zuri","currency":"eur","apps":["tide-craft"],"tiers":[
 {"id":"pro","credits":4500,"price_month_cents":1900,"price_year_cents":19000},
 {"id":"business","credits":12500,"price_month_cents":4900,"price_year_cents":49000}]}]`

func store(t *testing.T) *Store {
	t.Helper()
	cat, err := ParseCatalog(zuri)
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(nil, cat)
}

func TestCatalogRefusesAnAppSoldTwiceOrATierWithoutCredits(t *testing.T) {
	if _, err := ParseCatalog(`[{"id":"a","apps":["x"],"tiers":[{"id":"p","credits":1}]},{"id":"b","apps":["x"],"tiers":[{"id":"p","credits":1}]}]`); err == nil {
		t.Fatal("an app must belong to one product only")
	}
	if _, err := ParseCatalog(`[{"id":"a","apps":["x"],"tiers":[{"id":"p"}]}]`); err == nil {
		t.Fatal("a tier needs credits")
	}
	if list, err := ParseCatalog(""); err != nil || list != nil {
		t.Fatal("no catalog means no product")
	}
}

func TestOnlyASubscriberOfTheProductIsRoutedToIt(t *testing.T) {
	s := store(t)
	now := time.Now()
	if _, _, routed := s.Route("u1", "tide-craft", now); routed {
		t.Fatal("without a subscription the account plan pays, as before")
	}
	if err := s.Save(context.Background(), Subscription{UserID: "u1", Product: "zuri", Tier: "pro", Status: "active", PeriodStart: now.Add(-time.Hour), PeriodEnd: now.Add(29 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, _, routed := s.Route("u1", "tide-chat", now); routed {
		t.Fatal("another agent stays on the account plan")
	}
	if _, _, routed := s.Route("u2", "tide-craft", now); routed {
		t.Fatal("another user stays on their plan")
	}
	sub, block, routed := s.Route("u1", "tide-craft", now)
	if !routed || block != nil {
		t.Fatal("the subscriber's site agent is paid by the product")
	}
	s.Record(sub, 8.99)
	if _, block, _ := s.Route("u1", "tide-craft", now); block != nil {
		t.Fatal("4 495 credits used out of 4 500 still runs")
	}
	s.Record(sub, 0.02)
	_, block, _ = s.Route("u1", "tide-craft", now)
	if block == nil || block.Credits != 4500 || block.Tier != "pro" {
		t.Fatalf("the allowance is used up: %+v", block)
	}
}

func TestANewPeriodStartsFromZeroAndAnEndedSubscriptionGoesBackToThePlan(t *testing.T) {
	s := store(t)
	now := time.Now()
	first := Subscription{UserID: "u1", Product: "zuri", Tier: "pro", Status: "active", PeriodStart: now.Add(-40 * 24 * time.Hour), PeriodEnd: now.Add(-10 * 24 * time.Hour)}
	_ = s.Save(context.Background(), first)
	s.Record(first, 100)
	if _, _, routed := s.Route("u1", "tide-craft", now); routed {
		t.Fatal("a period ended long ago no longer pays")
	}
	renewed := first
	renewed.PeriodStart, renewed.PeriodEnd = now.Add(-10*24*time.Hour), now.Add(20*24*time.Hour)
	_ = s.Save(context.Background(), renewed)
	if _, block, routed := s.Route("u1", "tide-craft", now); !routed || block != nil {
		t.Fatal("the renewed period has its whole allowance")
	}
	canceled := renewed
	canceled.Status = "canceled"
	_ = s.Save(context.Background(), canceled)
	if _, _, routed := s.Route("u1", "tide-craft", now); routed {
		t.Fatal("a canceled subscription goes back to the account plan")
	}
}

func TestUpgradeKeepsWhatWasUsedThisPeriod(t *testing.T) {
	s := store(t)
	now := time.Now()
	pro := Subscription{UserID: "u1", Product: "zuri", Tier: "pro", Status: "active", StripeSubscriptionID: "sub_1", PeriodStart: now.Add(-time.Hour), PeriodEnd: now.Add(time.Hour * 700)}
	_ = s.Save(context.Background(), pro)
	s.Record(pro, 9.5)
	if _, block, _ := s.Route("u1", "tide-craft", now); block == nil {
		t.Fatal("pro is used up")
	}
	business := pro
	business.Tier = "business"
	business.PeriodStart, business.PeriodEnd = time.Time{}, time.Time{}
	_ = s.Save(context.Background(), business)
	if _, block, routed := s.Route("u1", "tide-craft", now); !routed || block != nil {
		t.Fatal("business frees the user right away")
	}
	if got, ok := s.BySubscriptionID("sub_1"); !ok || got.Tier != "business" {
		t.Fatal("the subscription is found by its stripe id")
	}
}

func TestAProductCanCoverEveryAppOfAnOrigin(t *testing.T) {
	cat, err := ParseCatalog(`[` + zuri[1:len(zuri)-1] + `,{"id":"studio","name":"TideRT Studio","currency":"eur","apps":["builder-assistant"],"origins":["studio"],"tiers":[{"id":"pro","credits":5000,"price_month_cents":2400}]}]`)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(nil, cat)
	now := time.Now()
	_ = s.Save(context.Background(), Subscription{UserID: "u1", Product: "studio", Tier: "pro", Status: "active", PeriodStart: now.Add(-time.Hour), PeriodEnd: now.Add(29 * 24 * time.Hour)})
	if sub, _, routed := s.RouteFrom("u1", "my-support-bot", "studio", now); !routed || sub.Product != "studio" {
		t.Fatal("an agent built in Studio is paid by the Studio subscription")
	}
	if sub, _, routed := s.RouteFrom("u1", "builder-assistant", "builtin", now); !routed || sub.Product != "studio" {
		t.Fatal("Ask AI is paid by the Studio subscription")
	}
	if _, _, routed := s.RouteFrom("u1", "tide-assistant", "builtin", now); routed {
		t.Fatal("a built-in agent stays on the account plan")
	}
	if _, _, routed := s.RouteFrom("u1", "tide-craft", "studio", now); routed {
		t.Fatal("an app sold by another product never falls back to its origin")
	}
	if _, _, routed := s.RouteFrom("u2", "my-support-bot", "studio", now); routed {
		t.Fatal("a user without the subscription stays on their plan")
	}
	if _, err := ParseCatalog(`[{"id":"a","origins":["studio"],"tiers":[{"id":"p","credits":1}]},{"id":"b","origins":["studio"],"tiers":[{"id":"p","credits":1}]}]`); err == nil {
		t.Fatal("an origin must belong to one product only")
	}
}
