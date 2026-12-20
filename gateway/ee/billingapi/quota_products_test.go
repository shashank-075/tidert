package billingapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/ee/products"
	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/server/middleware"
)

func TestAProductSubscriberIsCheckedOnTheProductOnly(t *testing.T) {
	cat, _ := products.ParseCatalog(`[{"id":"zuri","apps":["tide-craft"],"tiers":[{"id":"pro","credits":500}]}]`)
	store := products.NewStore(nil, cat)
	now := time.Now()
	sub := products.Subscription{UserID: "u1", Product: "zuri", Tier: "pro", Status: "active", PeriodStart: now.Add(-time.Hour), PeriodEnd: now.Add(time.Hour)}
	_ = store.Save(context.Background(), sub)

	var seen *products.Subscription
	h := middleware.RequireQuota(nil, productGate(store))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s, ok := products.FromContext(r.Context()); ok {
			seen = &s
		} else {
			seen = nil
		}
	}))
	call := func(app string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		req.Header.Set("X-Runtime-App-Id", app)
		req = req.WithContext(auth.WithPrincipal(req.Context(), &auth.Principal{UserID: "u1"}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := call("tide-craft"); rec.Code != 200 || seen == nil {
		t.Fatal("the site agent runs on the product subscription")
	}
	if call("tide-chat"); seen != nil {
		t.Fatal("other agents stay on the account plan")
	}
	got, _ := store.Subscription("u1", "zuri")
	store.Record(got, 1)
	rec := call("tide-craft")
	var body struct {
		Error  struct{ Code string } `json:"error"`
		Detail struct{ Code string } `json:"detail"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusTooManyRequests || body.Error.Code != "quota_exceeded" || body.Detail.Code != "product_quota_exceeded" {
		t.Fatalf("a used-up product says so: %d %s", rec.Code, rec.Body.String())
	}
}
