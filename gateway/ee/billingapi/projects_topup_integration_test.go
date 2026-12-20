//go:build integration

package billingapi

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/gateway/ee/billingdb"
	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/server/routes"
)

func TestIntegration_ProjectsTopupKeepsCreatorBilling(t *testing.T) {
	pool, ctx := newDunningPool(t)
	projects := &routes.ProjectsHandler{DB: pool}
	r := chi.NewRouter()
	r.Put("/v1/projects/{project_id}/account", projects.EnsureAccount)
	do := func(p *auth.Principal, method, path, body string) (int, map[string]any) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(auth.WithPrincipal(req.Context(), p))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code, nil
	}
	if _, err := pool.Exec(ctx, `INSERT INTO gateway_stripe_customers (user_id, stripe_customer_id) VALUES ('alice','cus_alice')`); err != nil {
		t.Fatal(err)
	}
	if code, _ := do(&auth.Principal{UserID: "alice", TokenType: "access"}, "PUT", "/v1/projects/p-9/account", `{}`); code != 200 {
		t.Fatal("open")
	}
	b := &BillingHandler{DB: pool}
	s := webhookSession{ID: "cs_p9", Customer: "cus_alice", AmountTotal: 2000, PaymentStatus: "paid",
		Metadata: map[string]string{"purpose": "overage_topup", "user_id": "proj_p-9"}}
	for i := 0; i < 2; i++ {
		if err := b.creditTopup(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if bal, _, err := pool.GetOverage(ctx, "proj_p-9"); err != nil || bal != 20 {
		t.Fatalf("project credited once with 20: bal=%v err=%v", bal, err)
	}
	if uid, err := billingdb.New(pool).UserIDForStripeCustomer(ctx, "cus_alice"); err != nil || uid != "alice" {
		t.Fatalf("creator's Stripe customer must still map to the creator: %q err=%v", uid, err)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM gateway_stripe_customers WHERE user_id LIKE 'proj_%'`).Scan(&n)
	if n != 0 {
		t.Fatal("a project must never be linked to a Stripe customer")
	}
}
