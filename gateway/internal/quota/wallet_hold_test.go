package quota

import (
	"context"
	"math"
	"strings"
	"sync"
	"testing"
	"time"
)

func prepaidEngine(balance float64) *Engine {
	tr := true
	e := syncTestEngine(&Definition{PrepaidOnly: &tr})
	e.SetOverageBalance("u1", balance)
	return e
}

func admitHold(t testing.TB, e *Engine) *WalletHold {
	block, _, release := e.Admit(context.Background(), "u1")
	if block != nil {
		t.Fatalf("refused at the door: %+v", block)
	}
	h := e.HoldWallet("u1", release)
	return h
}

func TestWalletHold_ARequestTheWalletCannotPayNeverLeaves(t *testing.T) {
	e := prepaidEngine(0.15)
	h := admitHold(t, e)
	if _, got := h.reserve(31.5, 0.00018, 128_000, false); got != WalletTooLow {
		t.Fatalf("outcome %v, want WalletTooLow", got)
	}
	granted, got := h.reserve(0.01, 0.00018, 128_000, true)
	if got != Reserved || float64(granted)*0.00018 > 0.14 || granted < leastOutputTokens {
		t.Fatalf("the answer must be cut to what is left: %d %v", granted, got)
	}
}

func TestWalletHold_AFundedWalletIsLeftAlone(t *testing.T) {
	e := prepaidEngine(50)
	for i := 0; i < 300; i++ {
		granted, got := admitHold(t, e).reserve(0.01, 0.000002, 32_000, false)
		if got != Reserved || granted != 32_000 {
			t.Fatalf("request %d: %d %v", i+1, granted, got)
		}
	}
}

func TestWalletHold_ParallelRequestsNeverPassTheBalance(t *testing.T) {
	const balance, input, perToken = 1.53, 0.004, 0.00002
	e := prepaidEngine(balance)
	var wg sync.WaitGroup
	var mu sync.Mutex
	worst := 0.0
	for i := 0; i < 500; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			block, _, release := e.Admit(context.Background(), "u1")
			if block != nil {
				return
			}
			h := e.HoldWallet("u1", release)
			defer h.Release()
			granted, got := h.reserve(input, perToken, 128_000, false)
			if got != Reserved {
				return
			}
			cost := input + float64(granted)*perToken
			e.ChargeOverage("u1", cost)
			mu.Lock()
			worst += cost
			mu.Unlock()
		}()
	}
	wg.Wait()
	if worst > balance+1e-9 {
		t.Fatalf("$%.2f spent on a $%.2f wallet", worst, balance)
	}
}

func TestWalletHold_GivenBackOnlyOnceNothingIsLeftToCharge(t *testing.T) {
	e := prepaidEngine(10)
	h := admitHold(t, e)
	h.reserve(6, 0, 0, true)
	h.Retain()
	h.Release()
	if _, got := admitHold(t, e).reserve(6, 0, 0, true); got != WalletInUse {
		t.Fatalf("a request whose cost is still being counted keeps its hold: %v", got)
	}
	h.Release()
	if _, got := admitHold(t, e).reserve(6, 0, 0, true); got != Reserved {
		t.Fatalf("a finished request gives its hold back: %v", got)
	}
}

func TestWalletHold_ARequestWaitsForTheOneBeforeItInsteadOfFailing(t *testing.T) {
	e := prepaidEngine(10)
	first := admitHold(t, e)
	first.reserve(9.5, 0, 0, true)
	second := admitHold(t, e)
	time.AfterFunc(80*time.Millisecond, first.Release)
	if _, got := second.Reserve(context.Background(), 6, 0, 0, true); got != Reserved {
		t.Fatalf("outcome %v, want Reserved", got)
	}
}

func TestWalletHold_EveryBalanceIsHeldTheSameWay(t *testing.T) {
	spent := syncTestEngine(&Definition{Requests: &Metric{PerDay: &Rule{Limit: 1}}})
	spent.Record("u1", []Increment{{Metric: "requests", Delta: 1}})
	spent.SetOverageBalance("u1", 1)
	project := syncTestEngine(nil)
	project.SetOverageBalance("proj_a", 1)
	credits := NewCreditHolds()
	left := 1.0

	open := map[string]func() *WalletHold{
		"wallet after the plan": func() *WalletHold {
			block, overage, release := spent.Admit(context.Background(), "u1")
			if block != nil || !overage {
				t.Fatalf("the wallet serves once the plan is spent: %+v", block)
			}
			return spent.HoldWallet("u1", release)
		},
		"published project": func() *WalletHold {
			block, overage, release := project.Admit(context.Background(), "proj_a")
			if block != nil || !overage {
				t.Fatalf("a funded project is served: %+v", block)
			}
			return project.HoldWallet("proj_a", release)
		},
		"subscription credits": func() *WalletHold {
			return credits.Hold("k", func() float64 { return left }, func(c float64) { left -= c })
		},
	}
	for name, hold := range open {
		first, second := hold(), hold()
		if _, got := first.reserve(0.8, 0, 0, true); got != Reserved {
			t.Fatalf("%s: %v", name, got)
		}
		if _, got := second.reserve(0.8, 0, 0, true); got != WalletInUse {
			t.Fatalf("%s: two requests share $1 and both leave: %v", name, got)
		}
		first.Charge(0.8)
		first.Release()
		if _, got := second.reserve(0.8, 0, 0, true); got != WalletTooLow {
			t.Fatalf("%s: the first one was not debited: %v", name, got)
		}
		second.Release()
	}
}

func TestSettle_ABalancePaysAndThePlanIsLeftAlone(t *testing.T) {
	e := prepaidEngine(1)
	ctx := WithWalletHold(context.Background(), admitHold(t, e))
	Settle(ctx, e, "u1", []Increment{{Metric: "requests", Delta: 1}, {Metric: "cost_usd", Delta: 0.25}})
	if got := e.OverageBalance("u1"); math.Abs(got-0.75) > 1e-9 {
		t.Fatalf("balance %.4f, want 0.75", got)
	}
}

func TestWalletRefusal_AVisitorIsNeverToldAboutTheCreatorsBalance(t *testing.T) {
	e := syncTestEngine(nil)
	ctx := WithWalletHold(context.Background(), e.HoldWallet("proj_a", func() {}))
	if _, kind, message := WalletRefusal(ctx, WalletTooLow); kind != "project_balance_exhausted" || strings.Contains(strings.ToLower(message), "balance") {
		t.Fatalf("%s: %s", kind, message)
	}
}
