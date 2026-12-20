package billingapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v82"

	"github.com/tidert/tidert/gateway/ee/products"
	"github.com/tidert/tidert/gateway/internal/auth"
)

func productEvent(t *testing.T, typ string, obj map[string]any) stripe.Event {
	t.Helper()
	raw, _ := json.Marshal(obj)
	return stripe.Event{Type: stripe.EventType(typ), Data: &stripe.EventData{Raw: raw}}
}

func zuriStore(t *testing.T) *products.Store {
	t.Helper()
	cat, err := products.ParseCatalog(`[{"id":"zuri","name":"Zuri","apps":["tide-craft"],"tiers":[{"id":"pro","credits":4500,"price_month_cents":1900},{"id":"business","credits":12500,"price_month_cents":4900}]}]`)
	if err != nil {
		t.Fatal(err)
	}
	return products.NewStore(nil, cat)
}

func TestAProductSubscriptionIsKeptApartFromThePlans(t *testing.T) {
	store := zuriStore(t)
	h := &ProductBillingHandler{Products: store}
	ctx := context.Background()
	start, end := time.Now().Add(-time.Hour).Unix(), time.Now().Add(720*time.Hour).Unix()

	handled, err := h.HandleEvent(ctx, productEvent(t, "customer.subscription.created", map[string]any{
		"id": "sub_z", "status": "active",
		"metadata": map[string]string{"purpose": "product_subscription", "user_id": "u1", "product": "zuri", "tier": "pro", "interval": "month"},
		"items":    map[string]any{"data": []map[string]any{{"current_period_start": start, "current_period_end": end}}},
	}))
	if !handled || err != nil {
		t.Fatalf("the product branch takes its own subscription: %v %v", handled, err)
	}
	sub, ok := store.Subscription("u1", "zuri")
	if !ok || sub.Tier != "pro" || sub.PeriodEnd.Unix() != end {
		t.Fatalf("saved apart from the plans: %+v", sub)
	}

	renewal := productEvent(t, "invoice.paid", map[string]any{"customer": "cus_1", "billing_reason": "subscription_cycle", "subscription": "sub_z"})
	if handled, _ := h.HandleEvent(ctx, renewal); !handled {
		t.Fatal("a product renewal must never reach the plan branch, which would reset the plan allowance")
	}
	first := productEvent(t, "invoice.payment_failed", map[string]any{"customer": "cus_1", "parent": map[string]any{"subscription_details": map[string]any{"subscription": "sub_new", "metadata": map[string]string{"purpose": "product_subscription"}}}})
	if handled, _ := h.HandleEvent(ctx, first); !handled {
		t.Fatal("a product invoice is recognised by its metadata even before its subscription is known")
	}

	plan := productEvent(t, "customer.subscription.updated", map[string]any{"id": "sub_plan", "status": "active", "metadata": map[string]string{"user_id": "u1"}})
	if handled, _ := h.HandleEvent(ctx, plan); handled {
		t.Fatal("a plan subscription stays with the plan branch")
	}
	planInvoice := productEvent(t, "invoice.paid", map[string]any{"customer": "cus_1", "billing_reason": "subscription_cycle", "subscription": "sub_plan"})
	if handled, _ := h.HandleEvent(ctx, planInvoice); handled {
		t.Fatal("a plan renewal stays with the plan branch")
	}

	gone, _ := h.HandleEvent(ctx, productEvent(t, "customer.subscription.deleted", map[string]any{"id": "sub_z", "status": "active"}))
	if sub, _ := store.Subscription("u1", "zuri"); !gone || sub.Status != "canceled" {
		t.Fatal("a deleted product subscription ends")
	}
}

func TestProductEventsNeverReachThePlansEvenWithoutACatalog(t *testing.T) {
	h := &ProductBillingHandler{Products: products.NewStore(nil, nil)}
	ev := productEvent(t, "customer.subscription.updated", map[string]any{"id": "sub_z", "metadata": map[string]string{"purpose": "product_subscription"}})
	if handled, _ := h.HandleEvent(context.Background(), ev); !handled {
		t.Fatal("swallowed, so the plan branch cannot downgrade the account")
	}
	plan := productEvent(t, "customer.subscription.updated", map[string]any{"id": "sub_plan"})
	if handled, _ := h.HandleEvent(context.Background(), plan); handled {
		t.Fatal("plans unaffected")
	}
}

func TestMineListsOnlyLiveProductSubscriptions(t *testing.T) {
	store := zuriStore(t)
	h := &ProductBillingHandler{Products: store}
	now := time.Now()
	_ = store.Save(context.Background(), products.Subscription{UserID: "u1", Product: "zuri", Tier: "pro", Status: "active", PeriodStart: now.Add(-time.Hour), PeriodEnd: now.Add(720 * time.Hour)})
	_ = store.Save(context.Background(), products.Subscription{UserID: "u2", Product: "zuri", Tier: "pro", Status: "canceled", PeriodStart: now.Add(-time.Hour), PeriodEnd: now.Add(720 * time.Hour)})

	call := func(user string) map[string]any {
		r := httptest.NewRequest("GET", "/v1/billing/products/me", nil)
		if user != "" {
			r = r.WithContext(auth.WithPrincipal(r.Context(), &auth.Principal{UserID: user}))
		}
		w := httptest.NewRecorder()
		h.Mine(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		out["_code"] = w.Code
		return out
	}
	if got := call("u1"); len(got["subscriptions"].([]any)) != 1 {
		t.Fatalf("a live subscriber is listed: %v", got)
	}
	if got := call("u2"); len(got["subscriptions"].([]any)) != 0 {
		t.Fatalf("a canceled subscription is not: %v", got)
	}
	if got := call(""); got["_code"] != 401 {
		t.Fatalf("anonymous is refused: %v", got)
	}
}
