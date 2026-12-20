//go:build integration

package billingapi

import (
	"context"
	"testing"

	"github.com/tidert/tidert/gateway/ee/billing"
	"github.com/tidert/tidert/gateway/ee/billingdb"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/db/dbtest"
)

const (
	aliveUser = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	goneUser  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func accountsTestPool(t *testing.T) *db.Pool {
	pool, ctx := dbtest.Open(t)
	if _, err := pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS users (id text PRIMARY KEY);
		DELETE FROM gateway_stripe_customers WHERE user_id IN ('`+aliveUser+`', '`+goneUser+`');
		DELETE FROM users WHERE id IN ('`+aliveUser+`', '`+goneUser+`');
		INSERT INTO users (id) VALUES ('`+aliveUser+`');
		INSERT INTO gateway_stripe_customers (user_id, stripe_customer_id, stripe_subscription_id, subscription_status) VALUES
			('`+aliveUser+`', 'cus_alive', 'sub_alive', 'active'),
			('`+goneUser+`', 'cus_gone', 'sub_gone', 'active');
	`); err != nil {
		t.Fatal(err)
	}
	pool.SharedUsers = true
	return pool
}

func TestAccounts_ADeletedAccountStopsBeingBilled(t *testing.T) {
	pool := accountsTestPool(t)
	ctx := context.Background()
	orphans, err := billingdb.New(pool).OrphanSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, o := range orphans {
		kinds[o.SubscriptionID] = o.Kind + "/" + o.UserID
	}
	if len(kinds) != 1 || kinds["sub_gone"] != "plan/"+goneUser {
		t.Fatalf("only the deleted account's plan is an orphan: %v", kinds)
	}
	rc := &billing.Reconciler{DB: pool, Stripe: &billing.Service{}}
	rc.CancelOrphans(ctx)
	if orphans, _ := billingdb.New(pool).OrphanSubscriptions(ctx); len(orphans) != 0 {
		t.Fatalf("after a pass nothing of the deleted account is billed anymore: %v", orphans)
	}
	if c, _ := billingdb.New(pool).GetStripeCustomerByUser(ctx, aliveUser); c == nil || c.Status != "active" {
		t.Fatalf("a living customer is never touched: %+v", c)
	}
}

func TestAccounts_DeletingFromTheAppCancelsThePlan(t *testing.T) {
	pool := accountsTestPool(t)
	ctx := context.Background()
	closed, err := billing.CloseAccountBilling(ctx, pool, &billing.Service{}, aliveUser)
	if err != nil || !closed.Plan {
		t.Fatalf("plan canceled: %+v %v", closed, err)
	}
	if c, _ := billingdb.New(pool).GetStripeCustomerByUser(ctx, aliveUser); c == nil || c.Status != "canceled" {
		t.Fatalf("plan marked canceled: %+v", c)
	}
}

func TestAccounts_WithoutASharedUsersTableNoCustomerIsEverTakenForDeleted(t *testing.T) {
	pool := accountsTestPool(t)
	pool.SharedUsers = false
	ctx := context.Background()
	if orphans, err := billingdb.New(pool).OrphanSubscriptions(ctx); err != nil || len(orphans) != 0 {
		t.Fatalf("no identity table, no orphan: %v %v", orphans, err)
	}
	alive, err := billingdb.New(pool).ExistingUserIDs(ctx, []string{aliveUser, goneUser})
	if err != nil || !alive[aliveUser] || !alive[goneUser] {
		t.Fatalf("every customer stays billed normally: %v %v", alive, err)
	}
}
