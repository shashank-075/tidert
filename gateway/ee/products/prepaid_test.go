package products

import (
	"context"
	"testing"
	"time"
)

const shopCatalog = `[{"id":"shop","name":"Shop","currency":"xof","apps":["shop"],"required":true,"trial_days":7,"trial_tier":"pro",
 "prepay":[{"months":3,"off_percent":10},{"months":12,"off_percent":20}],"tiers":[
 {"id":"essentiel","credits":3000,"price_month_cents":9900},
 {"id":"pro","credits":7500,"price_month_cents":24900},
 {"id":"business","credits":16000,"price_month_cents":49900}]}]`

func shopStore(t *testing.T) *Store {
	t.Helper()
	cat, err := ParseCatalog(shopCatalog)
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(nil, cat)
}

func TestAFirstRequestStartsTheTrialAndItsEndBlocks(t *testing.T) {
	s := shopStore(t)
	now := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	sub, block, routed := s.Route("u1", "shop", now)
	if !routed || block != nil || sub.Tier != "pro" || sub.Interval != IntervalTrial || !sub.PeriodEnd.Equal(now.AddDate(0, 0, 7)) {
		t.Fatalf("a first request starts a 7 day Pro trial, got %+v %+v %v", sub, block, routed)
	}
	if again, _, _ := s.Route("u1", "shop", now.Add(48*time.Hour)); !again.PeriodStart.Equal(sub.PeriodStart) {
		t.Fatal("the trial starts once")
	}
	_, block, routed = s.Route("u1", "shop", now.AddDate(0, 0, 7).Add(time.Minute))
	if !routed || block == nil || !block.Missing {
		t.Fatalf("an ended trial blocks with no grace, got %+v", block)
	}
	if _, _, routed := s.Route("u1", "other-app", now); routed {
		t.Fatal("other apps stay on the account plan")
	}
}

func TestPrepaidPricesTakeTheDiscountAndRefuseOtherDurations(t *testing.T) {
	p := shopStore(t).Product("shop")
	pro := p.Tier("pro")
	for months, want := range map[int]int64{1: 24900, 3: 67230, 12: 239040} {
		if got, ok := p.PrepayPrice(pro, months); !ok || got != want {
			t.Fatalf("%d months: got %d %v, want %d", months, got, ok, want)
		}
	}
	if _, ok := p.PrepayPrice(pro, 2); ok {
		t.Fatal("2 months is not sold")
	}
}

func TestAPaymentExtendsOnceAndRenewsTheAllowanceEveryMonth(t *testing.T) {
	s := shopStore(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	trial, _, _ := s.Route("u1", "shop", now)
	sub, applied, err := s.Grant(ctx, Payment{Ref: "pay:1", UserID: "u1", Product: "shop", Tier: "essentiel", Months: 3, Amount: 26730, Currency: "xof"}, now)
	if err != nil || !applied {
		t.Fatal(err)
	}
	if !sub.PeriodEnd.Equal(trial.PeriodEnd.AddDate(0, 3, 0)) || sub.Tier != "essentiel" {
		t.Fatalf("paying during the trial keeps its days, got %v", sub.PeriodEnd)
	}
	s.Record(sub, 5)
	if s.Product("shop").Credits(s.Used(sub)) < 2500 {
		t.Fatal("usage is counted in the current month")
	}
	start, end := sub.Window(now.AddDate(0, 1, 2))
	if !start.Equal(now.AddDate(0, 1, 0)) || !end.Equal(now.AddDate(0, 2, 0)) {
		t.Fatalf("the allowance renews every month, got %v %v", start, end)
	}
	extended, applied, err := s.Grant(ctx, Payment{Ref: "pay:2", UserID: "u1", Product: "shop", Tier: "essentiel", Months: 1, Amount: 9900, Currency: "xof"}, now.AddDate(0, 0, 20))
	if err != nil || !applied || !extended.PeriodEnd.Equal(sub.PeriodEnd.AddDate(0, 1, 0)) || !extended.PeriodStart.Equal(sub.PeriodStart) {
		t.Fatalf("the same tier adds a month at the end, got %+v %v", extended, err)
	}
}

func TestChangingTierConvertsWhatIsLeft(t *testing.T) {
	s := shopStore(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	if err := s.Save(ctx, Subscription{UserID: "u1", Product: "shop", Tier: "business", Status: "active", Interval: IntervalPrepaid, PeriodStart: now.AddDate(0, 0, -10), PeriodEnd: now.AddDate(0, 0, 20)}); err != nil {
		t.Fatal(err)
	}
	sub, _, err := s.Grant(ctx, Payment{Ref: "pay:3", UserID: "u1", Product: "shop", Tier: "essentiel", Months: 1, Amount: 9900, Currency: "xof"}, now)
	if err != nil {
		t.Fatal(err)
	}
	left := time.Duration(float64(20*24*time.Hour) * 49900 / 9900).Truncate(time.Second)
	if !sub.PeriodStart.Equal(now) || !sub.PeriodEnd.Equal(now.Add(left).AddDate(0, 1, 0)) {
		t.Fatalf("20 Business days become about 100 Essentiel days before the paid month, got %v", sub.PeriodEnd)
	}
}

func TestAPaidPlanKeepsWorkingDuringTheGraceAndAPaymentThenCountsFromItsEnd(t *testing.T) {
	cat, err := ParseCatalog(`[{"id":"shop","currency":"xof","apps":["shop"],"required":true,"grace_days":2,"tiers":[{"id":"essentiel","credits":3000,"price_month_cents":9900}]}]`)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(nil, cat)
	ctx := context.Background()
	now := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	sub, _, _ := s.Grant(ctx, Payment{Ref: "pay:1", UserID: "u1", Product: "shop", Tier: "essentiel", Months: 1, Amount: 9900, Currency: "xof"}, now)
	end := sub.PeriodEnd
	if _, block, _ := s.Route("u1", "shop", end.Add(36*time.Hour)); block != nil {
		t.Fatal("the seller keeps answering during the grace")
	}
	p := s.Product("shop")
	if until, ok := p.GraceUntil(sub, end.Add(time.Hour)); !ok || !until.Equal(end.AddDate(0, 0, 2)) {
		t.Fatal("the grace is told with its end")
	}
	if start, _ := sub.Window(end.Add(time.Hour)); !start.Equal(now) {
		t.Fatal("usage in the grace stays on the last month")
	}
	if _, block, _ := s.Route("u1", "shop", end.Add(49*time.Hour)); block == nil || !block.Missing {
		t.Fatal("after the grace the seller pauses")
	}
	next, _, _ := s.Grant(ctx, Payment{Ref: "pay:2", UserID: "u1", Product: "shop", Tier: "essentiel", Months: 1, Amount: 9900, Currency: "xof"}, end.Add(24*time.Hour))
	if !next.PeriodEnd.Equal(end.AddDate(0, 1, 0)) {
		t.Fatalf("paying in the grace extends from the end, got %v", next.PeriodEnd)
	}
}

func TestATierCarriesTheLimitsTheSellerDefines(t *testing.T) {
	cat, err := ParseCatalog(`[{"id":"shop","currency":"xof","apps":["shop"],"tiers":[{"id":"essentiel","credits":3000,"price_month_cents":9900,"limits":{"channels":2,"platforms":["whatsapp"]}},{"id":"pro","credits":7500,"price_month_cents":24900}]}]`)
	if err != nil {
		t.Fatal(err)
	}
	p := &cat[0]
	if p.Tier("essentiel").Limits["channels"] != float64(2) || p.Tier("pro").Limits != nil {
		t.Fatal("a tier passes the seller's own limits through, none means no limit")
	}
}

func TestAProductSetsHowManyCreditsADollarBuys(t *testing.T) {
	cat, err := ParseCatalog(`[{"id":"a","apps":["a"],"tiers":[{"id":"t","credits":10}]},{"id":"b","apps":["b"],"credits_per_usd":1000,"tiers":[{"id":"t","credits":10}]}]`)
	if err != nil {
		t.Fatal(err)
	}
	if cat[0].Credits(2) != 1000 || cat[1].Credits(2) != 2000 {
		t.Fatalf("got %v and %v", cat[0].Credits(2), cat[1].Credits(2))
	}
	if _, err := ParseCatalog(`[{"id":"c","apps":["c"],"credits_per_usd":-1,"tiers":[{"id":"t","credits":10}]}]`); err == nil {
		t.Fatal("a negative rate is refused")
	}
}

func TestAnAdminExtendsATrialFromItsEndOrFromNowOnceOver(t *testing.T) {
	s := shopStore(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 25, 13, 42, 0, 0, time.UTC)
	if _, err := s.ExtendTrial(ctx, "u1", "shop", 7, now); err == nil {
		t.Fatal("a user without a trial has nothing to extend")
	}
	trial, _, _ := s.Route("u1", "shop", now)

	running, err := s.ExtendTrial(ctx, "u1", "shop", 3, now.AddDate(0, 0, 2))
	if err != nil || !running.PeriodEnd.Equal(trial.PeriodEnd.AddDate(0, 0, 3)) || !running.PeriodStart.Equal(trial.PeriodStart) {
		t.Fatalf("a running trial gets its days after its end, its start and credits kept: %+v %v", running, err)
	}

	later := running.PeriodEnd.AddDate(0, 0, 5)
	if _, block, _ := s.Route("u1", "shop", later); block == nil {
		t.Fatal("the trial is over")
	}
	back, err := s.ExtendTrial(ctx, "u1", "shop", 7, later)
	if err != nil || !back.PeriodEnd.Equal(later.AddDate(0, 0, 7)) {
		t.Fatalf("an ended trial gets the days in full from now: %+v %v", back, err)
	}
	if _, block, routed := s.Route("u1", "shop", later.Add(time.Hour)); !routed || block != nil {
		t.Fatalf("the owner is served again at once, got %+v", block)
	}

	for _, days := range []int{0, -3, MaxTrialExtension + 1} {
		if _, err := s.ExtendTrial(ctx, "u1", "shop", days, later); err == nil {
			t.Fatalf("%d days is refused", days)
		}
	}
	if _, _, err := s.Grant(ctx, Payment{Ref: "p1", UserID: "u2", Product: "shop", Tier: "pro", Months: 1, Amount: 24900, Currency: "xof"}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExtendTrial(ctx, "u2", "shop", 7, now); err == nil {
		t.Fatal("a paid subscription is not a trial: it is never lengthened for free")
	}
}
