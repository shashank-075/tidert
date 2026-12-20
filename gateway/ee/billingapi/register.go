package billingapi

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/ee/billing"
	"github.com/tidert/tidert/gateway/ee/billingdb"
	"github.com/tidert/tidert/gateway/ee/products"
	"github.com/tidert/tidert/gateway/internal/extension"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/safego"
	"github.com/tidert/tidert/gateway/internal/server/routes"
)

func init() {
	extension.Register("billing", Start)
}

// Start sets up Stripe billing and the products sold on top of the plans.
func Start(ctx context.Context, h extension.Host) (extension.Features, error) {
	cfg := h.Config
	set := loadSettings()
	stripeSvc := billing.NewService(set.stripeSecretKey, set.stripeWebhookSecret)
	catalog, err := products.ParseCatalog(set.products)
	if err != nil {
		log.Error().Err(err).Msg("products: catalog ignored")
		catalog = nil
	}
	store := products.NewStore(h.DB, catalog)
	if h.DB != nil {
		store.Start(ctx)
		if h.OnClose != nil {
			h.OnClose("product usage", store.Stop)
		}
	}
	if stripeSvc.Enabled() {
		log.Info().Bool("webhook_configured", stripeSvc.WebhookConfigured()).Msg("stripe billing enabled")
		if h.Plans != nil && h.Quota != nil && set.reconcileInterval > 0 {
			rec := billing.NewReconciler(h.DB, stripeSvc, h.Plans, h.Quota, set.reconcileInterval)
			safego.Go("billing.reconciler", func() { rec.Run(ctx) })
		}
	} else {
		log.Info().Msg("stripe billing disabled (no STRIPE_SECRET_KEY)")
	}

	f := extension.Features{}
	if store.Enabled() {
		f.Gate = productGate(store)
		f.Cost = func(ctx context.Context, costUSD float64) bool {
			sub, ok := products.FromContext(ctx)
			if !ok {
				return false
			}
			if costUSD > 0 {
				store.Record(sub, costUSD)
			}
			return true
		}
	}
	if h.DB == nil {
		return f, nil
	}
	f.PeriodEnd = func(ctx context.Context, userID string) (time.Time, bool) {
		cust, err := billingdb.New(h.DB).GetStripeCustomerByUser(ctx, userID)
		if err != nil || cust == nil || cust.CurrentPeriodEnd == nil {
			return time.Time{}, false
		}
		return *cust.CurrentPeriodEnd, true
	}
	bill := &BillingHandler{DB: h.DB, Plans: h.Plans, Quota: h.Quota, Stripe: stripeSvc}
	prod := &ProductBillingHandler{Billing: bill, Products: store, Secret: cfg.ServiceSecret()}
	bill.Products = prod
	topup := &ProjectTopupHandler{Projects: &routes.ProjectsHandler{DB: h.DB}, Billing: bill}
	f.Mount = func(r extension.Routers) {
		if r.Public != nil {
			r.Public.Post("/webhooks/stripe", bill.Webhook)
			r.Public.Get("/v1/billing/plans", bill.ListPlans)
			r.Public.Get("/v1/billing/products/{product}/plans", prod.Plans)
			r.Public.Get("/v1/internal/products/{product}/users/{user_id}", prod.InternalState)
			r.Public.Get("/v1/internal/products/{product}/subscriptions", prod.InternalList)
			r.Public.Post("/v1/internal/products/{product}/grant", prod.InternalGrant)
			r.Public.Post("/v1/internal/products/{product}/users/{user_id}/extend-trial", prod.InternalExtendTrial)
		}
		if r.User != nil {
			r.User.Post("/v1/billing/checkout", bill.CreateCheckout)
			r.User.Post("/v1/billing/topup", bill.CreateTopup)
			r.User.Post("/v1/billing/change-plan", bill.ChangePlan)
			r.User.Post("/v1/billing/portal", bill.CreatePortal)
			r.User.Get("/v1/billing/subscription", bill.GetSubscription)
			r.User.Get("/v1/billing/payment-method", bill.PaymentMethod)
			r.User.Get("/v1/billing/invoices", bill.Invoices)
			r.User.Post("/v1/billing/cancel", bill.Cancel)
			r.User.Post("/v1/billing/cancel-now", bill.CancelNow)
			r.User.Post("/v1/billing/resume", bill.Resume)
			r.User.Get("/v1/billing/products/me", prod.Mine)
			r.User.Get("/v1/billing/products/{product}/me", prod.Me)
			r.User.Post("/v1/billing/products/{product}/checkout", prod.Checkout)
			r.User.Post("/v1/projects/{project_id}/topup", topup.Topup)
		}
		if r.Admin != nil {
			prices := &PriceMapHandler{DB: h.DB, RequireAdmin: r.RequireAdmin}
			r.Admin.Get("/admin/billing/price-map", prices.ListStripePriceMap)
			r.Admin.Put("/admin/billing/price-map", prices.PutStripePriceMap)
		}
	}
	return f, nil
}

func productGate(store *products.Store) extension.AccessGate {
	return func(w http.ResponseWriter, r *http.Request, userID, appID, appOrigin string, allowTrial bool) (*http.Request, bool) {
		sub, block, routed := store.RouteFromTrusted(userID, appID, appOrigin, allowTrial, time.Now())
		if !routed {
			return nil, false
		}
		if block != nil {
			writeProductBlock(w, block)
			return nil, true
		}
		ctx := products.WithSubscription(r.Context(), sub)
		if hold := store.Hold(sub); hold != nil {
			ctx = quota.WithWalletHold(ctx, hold)
		}
		return r.WithContext(ctx), true
	}
}

func writeProductBlock(w http.ResponseWriter, b *products.Block) {
	if b.Missing {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":  map[string]any{"message": "This product needs an active subscription.", "type": "subscription_required", "code": "subscription_required"},
			"detail": map[string]any{"code": "subscription_required", "product": b.Product, "tier": b.Tier},
		})
		return
	}
	resets := b.Resets.UTC().Format("2006-01-02T15:04:05Z")
	param, _ := json.Marshal(map[string]any{"product": b.Product, "tier": b.Tier, "limit": b.Credits, "actual": b.Used, "retry_after": resets})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Quota-Reset", resets)
	w.WriteHeader(http.StatusTooManyRequests)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"message": "This month's credits for this product are used up. Move to a bigger plan or wait for the next period.",
			"type":    "quota_exceeded",
			"code":    "quota_exceeded",
			"param":   string(param),
		},
		"detail": map[string]any{"code": "product_quota_exceeded", "product": b.Product, "tier": b.Tier, "limit": b.Credits, "actual": b.Used, "retry_after": resets},
	})
}
