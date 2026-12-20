//go:build integration

// End-to-end dunning + recovery against a REAL Postgres. Proves the failed-
// renewal lifecycle a paying user goes through, so nobody ever keeps a paid
// plan for free and a later payment resumes cleanly:
//
//	go test -tags=integration -v ./internal/server/routes/ -run TestIntegration_Dunning -timeout 5m
//
// Requires Docker (testcontainers).

package billingapi

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/ee/billingdb"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/db/dbtest"
	"github.com/tidert/tidert/gateway/internal/quota"
)

func newDunningPool(t *testing.T) (*db.Pool, context.Context) {
	return dbtest.Open(t)
}

func TestIntegration_Dunning(t *testing.T) {
	pool, ctx := newDunningPool(t)

	// Seed: free (default) + pro plans, price_pro -> pro, user u, stripe customer.
	if _, err := pool.Exec(ctx, `
		INSERT INTO gateway_plans (id, name, is_default, quota_def) VALUES
		 ('free','Free',true,'{"cost_usd":{"per_cycle":{"limit":1}}}'::jsonb),
		 ('pro','Pro',false,'{"cost_usd":{"per_cycle":{"limit":100}}}'::jsonb);
		INSERT INTO gateway_stripe_price_map (stripe_price_id, plan_id) VALUES ('price_pro','pro');
		INSERT INTO gateway_stripe_customers (user_id, stripe_customer_id, stripe_subscription_id, subscription_status)
		 VALUES ('u','cus_1','sub_1','active');
	`); err != nil {
		t.Fatalf("seed: %v", err)
	}

	reg := quota.NewRegistry(pool, time.Second, time.Second)
	if err := reg.ReloadPlans(ctx); err != nil {
		t.Fatalf("reload plans: %v", err)
	}
	eng := quota.NewEngine(pool, reg)
	h := &BillingHandler{DB: pool, Plans: reg, Quota: eng}

	planOf := func() string {
		id, _ := billingdb.New(pool).UserPlanID(ctx, "u")
		return id
	}
	future := time.Now().Add(30 * 24 * time.Hour).Unix()
	mkSub := func(status, price string) webhookSubscription {
		raw := fmt.Sprintf(`{"id":"sub_1","customer":"cus_1","status":%q,"metadata":{"user_id":"u"},"items":{"data":[{"current_period_end":%d,"price":{"id":%q}}]}}`, status, future, price)
		var s webhookSubscription
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			t.Fatalf("mkSub: %v", err)
		}
		return s
	}

	// 1) Subscribe to Pro.
	if err := h.applySubscription(ctx, mkSub("active", "price_pro"), true); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if planOf() != "pro" {
		t.Fatalf("after subscribe want pro, got %q", planOf())
	}

	// The user buys extra credit — must survive whatever happens next.
	if _, err := pool.CreditOverage(ctx, "u", 12); err != nil {
		t.Fatalf("credit: %v", err)
	}

	// 2) Renewal payment fails → past_due. No grace: Free at once (no usage on credit).
	if err := billingdb.New(h.DB).SetStripeSubscriptionStatus(ctx, "cus_1", "past_due"); err != nil {
		t.Fatalf("past_due: %v", err)
	}
	// (past_due does not itself re-run applySubscription; simulate an updated
	// event carrying past_due — plan drops to Free, the subscription stays.)
	if err := h.applySubscription(ctx, mkSub("past_due", "price_pro"), false); err != nil {
		t.Fatalf("past_due apply: %v", err)
	}
	if planOf() != "free" {
		t.Fatalf("past_due must drop to Free, got %q", planOf())
	}

	// 3) Retries exhausted, Stripe marks UNPAID → downgrade to Free.
	if err := h.applySubscription(ctx, mkSub("unpaid", "price_pro"), false); err != nil {
		t.Fatalf("unpaid apply: %v", err)
	}
	if planOf() != "free" {
		t.Fatalf("unpaid must downgrade to Free, got %q", planOf())
	}
	// Wallet survives the downgrade.
	if bal, _, _ := pool.GetOverage(ctx, "u"); bal != 12 {
		t.Fatalf("wallet must survive downgrade, got %v", bal)
	}

	// Seed a stale counter to prove recovery resets the allowance.
	if _, err := pool.Exec(ctx,
		`INSERT INTO gateway_quota_counters (user_id, metric, window_key, value, reset_at)
		 VALUES ('u','cost_usd','cost_usd|per_cycle|2000-01-01T00:00:00+00:00',999,'2999-01-01')`); err != nil {
		t.Fatalf("seed counter: %v", err)
	}

	// 4) User pays → Stripe flips back to ACTIVE → resume Pro cleanly, fresh
	//    allowance (counter cleared), wallet intact.
	if err := h.applySubscription(ctx, mkSub("active", "price_pro"), false); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if planOf() != "pro" {
		t.Fatalf("recovery must restore Pro, got %q", planOf())
	}
	var counters int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM gateway_quota_counters WHERE user_id='u'`).Scan(&counters); err != nil {
		t.Fatalf("count: %v", err)
	}
	if counters != 0 {
		t.Fatalf("recovery must reset counters (fresh allowance), %d left", counters)
	}
	if bal, _, _ := pool.GetOverage(ctx, "u"); bal != 12 {
		t.Fatalf("wallet must survive recovery, got %v", bal)
	}

	// 5) Hard cancel → Free, wallet still intact.
	if err := h.revertSubscription(ctx, mkSub("canceled", "price_pro")); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if planOf() != "free" {
		t.Fatalf("cancel must downgrade to Free, got %q", planOf())
	}
	if bal, _, _ := pool.GetOverage(ctx, "u"); bal != 12 {
		t.Fatalf("wallet must survive cancel, got %v", bal)
	}
}
