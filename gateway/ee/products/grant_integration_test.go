//go:build integration

package products

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/db/dbtest"
)

func TestPaymentsArrivingTogetherEachBuyTheirMonthsEvenOnTwoGateways(t *testing.T) {
	pool, ctx := dbtest.Open(t)
	cat, err := ParseCatalog(shopCatalog)
	if err != nil {
		t.Fatal(err)
	}
	a, b := NewStore(pool, cat), NewStore(pool, cat)
	now := time.Now().UTC().Truncate(time.Second)
	pay := func(ref string) Payment {
		return Payment{Ref: ref, UserID: "owner", Product: "shop", Tier: "essentiel", Months: 1, Amount: 9900, Currency: "XOF"}
	}
	first, applied, err := a.Grant(ctx, pay("pay:0"), now)
	if err != nil || !applied {
		t.Fatal(err)
	}
	const n = 10
	var wg sync.WaitGroup
	for i := 1; i <= n; i++ {
		for _, s := range []*Store{a, b} {
			wg.Add(1)
			go func(s *Store, ref string) {
				defer wg.Done()
				if _, _, err := s.Grant(ctx, pay(ref), now); err != nil {
					t.Error(err)
				}
			}(s, fmt.Sprintf("pay:%d", i))
		}
	}
	wg.Wait()
	fresh := NewStore(pool, cat)
	if err := fresh.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := fresh.Subscription("owner", "shop")
	if want := first.PeriodEnd.AddDate(0, n, 0); !got.PeriodEnd.Equal(want) {
		t.Fatalf("eleven payments of one month, some sent twice and on two gateways at once, buy exactly eleven months: got %v, want %v", got.PeriodEnd, want)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM gateway_product_payments WHERE user_id = 'owner'`).Scan(&rows); err != nil || rows != n+1 {
		t.Fatalf("each payment is recorded once: %d %v", rows, err)
	}
}
