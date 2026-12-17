package routes

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/stripe/stripe-go/v82"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/billing"
	"github.com/tidert/tidert/gateway/internal/products"
)

// ProductBillingHandler sells products on their own (Zuri, …) next to the
// gateway plans. A product subscription never touches gateway_user_plans nor
// the plan counters: it has its own table, its own allowance and its own
// webhook branch, checked before the plan branch.
type ProductBillingHandler struct {
	Billing  *BillingHandler
	Products *products.Store
	Secret   string
}

type productTierView struct {
	ID              string         `json:"id"`
	Credits         float64        `json:"credits"`
	PriceMonthCents int64          `json:"price_month_cents"`
	PriceYearCents  int64          `json:"price_year_cents"`
	Features        []string       `json:"features,omitempty"`
	Limits          map[string]any `json:"limits,omitempty"`
}

func (h *ProductBillingHandler) product(w http.ResponseWriter, r *http.Request) *products.Product {
	p := h.Products.Product(pathParam(r, "product"))
	if p == nil {
		writeJSON(w, http.StatusNotFound, errPayload("unknown_product", "this product is not sold here"))
	}
	return p
}

// Plans (GET /v1/billing/products/{product}/plans) — PUBLIC catalog.
func (h *ProductBillingHandler) Plans(w http.ResponseWriter, r *http.Request) {
	p := h.product(w, r)
	if p == nil {
		return
	}
	tiers := make([]productTierView, 0, len(p.Tiers))
	for _, t := range p.Tiers {
		tiers = append(tiers, productTierView{ID: t.ID, Credits: t.Credits, PriceMonthCents: t.PriceMonthCents, PriceYearCents: t.PriceYearCents, Features: t.Features, Limits: t.Limits})
	}
	writeJSON(w, http.StatusOK, map[string]any{"product": p.ID, "name": p.Name, "currency": p.Currency, "tiers": tiers,
		"required": p.Required, "trial_days": p.TrialDays, "trial_tier": p.TrialTier, "prepay": p.Prepay, "grace_days": p.GraceDays, "credits_per_usd": p.Credits(1)})
}

const internalSecretHeader = "X-Gateway-Internal-Secret"

func (h *ProductBillingHandler) internalOK(w http.ResponseWriter, r *http.Request) bool {
	got := r.Header.Get(internalSecretHeader)
	if h.Secret == "" || got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(h.Secret)) != 1 {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "bad_internal_secret"))
		return false
	}
	return true
}

func (h *ProductBillingHandler) state(p *products.Product, userID string, now time.Time) map[string]any {
	sub, found := h.Products.Subscription(userID, p.ID)
	if !found {
		return map[string]any{"product": p.ID, "subscription": nil, "trial_available": p.TrialDays > 0}
	}
	start, end := sub.Window(now)
	out := map[string]any{"product": p.ID, "subscription": sub, "live": p.LiveFor(sub, now), "window_start": start, "window_end": end, "trial_available": false}
	if until, ok := p.GraceUntil(sub, now); ok {
		out["grace_until"] = until
	}
	if t := p.Tier(sub.Tier); t != nil {
		out["credits"] = t.Credits
		out["used_credits"] = p.Credits(h.Products.Used(sub))
	}
	return out
}

func (h *ProductBillingHandler) InternalState(w http.ResponseWriter, r *http.Request) {
	if !h.internalOK(w, r) {
		return
	}
	p := h.product(w, r)
	if p == nil {
		return
	}
	writeJSON(w, http.StatusOK, h.state(p, pathParam(r, "user_id"), time.Now()))
}

func (h *ProductBillingHandler) InternalList(w http.ResponseWriter, r *http.Request) {
	if !h.internalOK(w, r) {
		return
	}
	p := h.product(w, r)
	if p == nil {
		return
	}
	type row struct {
		UserID    string    `json:"user_id"`
		Tier      string    `json:"tier"`
		Status    string    `json:"status"`
		Interval  string    `json:"interval"`
		PeriodEnd time.Time `json:"current_period_end"`
	}
	out := []row{}
	for _, sub := range h.Products.All(p.ID) {
		out = append(out, row{UserID: sub.UserID, Tier: sub.Tier, Status: sub.Status, Interval: sub.Interval, PeriodEnd: sub.PeriodEnd})
	}
	writeJSON(w, http.StatusOK, map[string]any{"subscriptions": out})
}

type productGrantReq struct {
	Ref      string `json:"ref"`
	UserID   string `json:"user_id"`
	Tier     string `json:"tier"`
	Months   int    `json:"months"`
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

func (h *ProductBillingHandler) InternalGrant(w http.ResponseWriter, r *http.Request) {
	if !h.internalOK(w, r) {
		return
	}
	p := h.product(w, r)
	if p == nil {
		return
	}
	var body productGrantReq
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	t := p.Tier(body.Tier)
	if want, ok := p.PrepayPrice(t, body.Months); !ok || body.Amount < want || !strings.EqualFold(body.Currency, p.Currency) {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_payment", "the amount, currency or months do not match a price of this product"))
		return
	}
	sub, applied, err := h.Products.Grant(r.Context(), products.Payment{Ref: body.Ref, UserID: body.UserID, Product: p.ID, Tier: body.Tier, Months: body.Months, Amount: body.Amount, Currency: strings.ToLower(body.Currency)}, time.Now())
	if err != nil {
		writeJSON(w, http.StatusConflict, errPayload("grant_refused", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"applied": applied, "subscription": sub})
}

// InternalExtendTrial (POST /v1/internal/products/{product}/users/{user_id}/extend-trial {days}) lengthens a
// user's trial, from its end or from now once over; asked by the service's admins, never by the user.
func (h *ProductBillingHandler) InternalExtendTrial(w http.ResponseWriter, r *http.Request) {
	if !h.internalOK(w, r) {
		return
	}
	p := h.product(w, r)
	if p == nil {
		return
	}
	var body struct {
		Days int `json:"days"`
	}
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	userID := pathParam(r, "user_id")
	if _, err := h.Products.ExtendTrial(r.Context(), userID, p.ID, body.Days, time.Now()); err != nil {
		writeJSON(w, http.StatusConflict, errPayload("trial_not_extended", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, h.state(p, userID, time.Now()))
}

// Me (GET /v1/billing/products/{product}/me) — the caller's subscription and
// what is left of this period's allowance.
func (h *ProductBillingHandler) Me(w http.ResponseWriter, r *http.Request) {
	pr, ok := auth.FromContext(r.Context())
	if !ok || pr == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "authentication_required"))
		return
	}
	p := h.product(w, r)
	if p == nil {
		return
	}
	sub, found := h.Products.Subscription(pr.UserID, p.ID)
	if !found || !p.LiveFor(sub, time.Now()) {
		writeJSON(w, http.StatusOK, map[string]any{"product": p.ID, "subscription": nil})
		return
	}
	credits := 0.0
	if t := p.Tier(sub.Tier); t != nil {
		credits = t.Credits
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"product":      p.ID,
		"subscription": sub,
		"credits":      credits,
		"used_credits": p.Credits(h.Products.Used(sub)),
	})
}

// Mine (GET /v1/billing/products/me) lists the caller's live product
// subscriptions, so another service can tell a product subscriber apart.
func (h *ProductBillingHandler) Mine(w http.ResponseWriter, r *http.Request) {
	pr, ok := auth.FromContext(r.Context())
	if !ok || pr == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "authentication_required"))
		return
	}
	now := time.Now()
	out := []map[string]any{}
	for _, p := range h.Products.Catalog() {
		if sub, found := h.Products.Subscription(pr.UserID, p.ID); found && p.LiveFor(sub, now) {
			out = append(out, map[string]any{"product": p.ID, "tier": sub.Tier, "current_period_end": sub.PeriodEnd})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"subscriptions": out})
}

type productCheckoutReq struct {
	Tier       string `json:"tier"`
	Interval   string `json:"interval"`
	SuccessURL string `json:"success_url"`
	CancelURL  string `json:"cancel_url"`
}

// Checkout (POST /v1/billing/products/{product}/checkout) opens a Stripe
// Checkout for a tier, or moves a live subscription to that tier in place.
func (h *ProductBillingHandler) Checkout(w http.ResponseWriter, r *http.Request) {
	pr, ok := auth.FromContext(r.Context())
	if !ok || pr == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "authentication_required"))
		return
	}
	if !h.Billing.Stripe.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("billing_disabled", "stripe not configured"))
		return
	}
	p := h.product(w, r)
	if p == nil {
		return
	}
	var body productCheckoutReq
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.Interval != "year" {
		body.Interval = "month"
	}
	tier := p.Tier(body.Tier)
	if tier == nil || body.SuccessURL == "" || body.CancelURL == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "a known tier, success_url and cancel_url are required"))
		return
	}
	if err := validateBillingRedirectURL(body.SuccessURL); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_redirect_url", "success_url: "+err.Error()))
		return
	}
	if err := validateBillingRedirectURL(body.CancelURL); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_redirect_url", "cancel_url: "+err.Error()))
		return
	}
	amount := tier.PriceMonthCents
	if body.Interval == "year" {
		amount = tier.PriceYearCents
	}
	if amount <= 0 {
		writeJSON(w, http.StatusBadRequest, errPayload("not_for_sale", "this tier cannot be bought"))
		return
	}
	c := billing.ProductCheckout{
		UserID:      pr.UserID,
		Product:     p.ID,
		Tier:        tier.ID,
		Interval:    body.Interval,
		Label:       productLabel(p, tier),
		AmountCents: amount,
		Currency:    p.Currency,
		SuccessURL:  body.SuccessURL,
		CancelURL:   body.CancelURL,
	}
	if sub, found := h.Products.Subscription(pr.UserID, p.ID); found && sub.Live(time.Now()) && sub.StripeSubscriptionID != "" {
		if sub.Tier == tier.ID && sub.Interval == body.Interval && !sub.CancelAtPeriodEnd {
			writeJSON(w, http.StatusConflict, errPayload("already_subscribed", "you already have this plan"))
			return
		}
		if err := h.Billing.Stripe.SwapProductTier(sub.StripeSubscriptionID, c); err != nil {
			writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"updated": true})
		return
	}
	customerID, err := h.Billing.ensureCustomer(r.Context(), pr.UserID, pr.Email)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
		return
	}
	c.CustomerID = customerID
	url, err := h.Billing.Stripe.CreateProductCheckoutSession(c)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": url})
}

func productLabel(p *products.Product, t *products.Tier) string {
	name := p.Name
	if name == "" {
		name = p.ID
	}
	return name + " " + strings.ToUpper(t.ID[:1]) + t.ID[1:]
}

type productSubscriptionEvent struct {
	ID                 string            `json:"id"`
	Status             string            `json:"status"`
	CancelAtPeriodEnd  bool              `json:"cancel_at_period_end"`
	CurrentPeriodStart int64             `json:"current_period_start"`
	CurrentPeriodEnd   int64             `json:"current_period_end"`
	Metadata           map[string]string `json:"metadata"`
	Items              struct {
		Data []struct {
			CurrentPeriodStart int64 `json:"current_period_start"`
			CurrentPeriodEnd   int64 `json:"current_period_end"`
		} `json:"data"`
	} `json:"items"`
}

// HandleEvent takes every Stripe event that belongs to a product
// subscription, so the plan branch never sees it (a product renewal must not
// reset the plan allowance, a product payment failure must not mark the plan
// subscription past due).
func (h *ProductBillingHandler) HandleEvent(ctx context.Context, event stripe.Event) (bool, error) {
	if h == nil {
		return false, nil
	}
	if !h.Products.Enabled() {
		return eventIsProduct(event), nil
	}
	switch string(event.Type) {
	case "checkout.session.completed":
		var s webhookSession
		if json.Unmarshal(event.Data.Raw, &s) != nil || s.Metadata["purpose"] != billing.PurposeProductSubscription {
			return false, nil
		}
		return true, nil
	case "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted":
		var sub productSubscriptionEvent
		if json.Unmarshal(event.Data.Raw, &sub) != nil {
			return false, nil
		}
		known, isKnown := h.Products.BySubscriptionID(sub.ID)
		if sub.Metadata["purpose"] != billing.PurposeProductSubscription && !isKnown {
			return false, nil
		}
		next := products.Subscription{
			UserID:               firstNonEmpty(sub.Metadata["user_id"], known.UserID),
			Product:              firstNonEmpty(sub.Metadata["product"], known.Product),
			Tier:                 firstNonEmpty(sub.Metadata["tier"], known.Tier),
			Interval:             firstNonEmpty(sub.Metadata["interval"], known.Interval, "month"),
			Status:               sub.Status,
			StripeSubscriptionID: sub.ID,
			CancelAtPeriodEnd:    sub.CancelAtPeriodEnd,
		}
		start, end := sub.CurrentPeriodStart, sub.CurrentPeriodEnd
		if len(sub.Items.Data) > 0 {
			if sub.Items.Data[0].CurrentPeriodStart > 0 {
				start = sub.Items.Data[0].CurrentPeriodStart
			}
			if sub.Items.Data[0].CurrentPeriodEnd > 0 {
				end = sub.Items.Data[0].CurrentPeriodEnd
			}
		}
		if start > 0 {
			next.PeriodStart = time.Unix(start, 0).UTC()
		}
		if end > 0 {
			next.PeriodEnd = time.Unix(end, 0).UTC()
		}
		if string(event.Type) == "customer.subscription.deleted" {
			next.Status = "canceled"
		}
		if next.UserID == "" || h.Products.Product(next.Product) == nil {
			return true, nil
		}
		return true, h.Products.Save(ctx, next)
	case "invoice.paid", "invoice.payment_failed", "invoice.payment_succeeded", "invoice.finalized", "invoice.created", "invoice.updated":
		var inv webhookInvoice
		if json.Unmarshal(event.Data.Raw, &inv) != nil {
			return false, nil
		}
		var meta struct {
			Parent struct {
				SubscriptionDetails struct {
					Metadata map[string]string `json:"metadata"`
				} `json:"subscription_details"`
			} `json:"parent"`
			SubscriptionDetails struct {
				Metadata map[string]string `json:"metadata"`
			} `json:"subscription_details"`
		}
		_ = json.Unmarshal(event.Data.Raw, &meta)
		if meta.Parent.SubscriptionDetails.Metadata["purpose"] == billing.PurposeProductSubscription ||
			meta.SubscriptionDetails.Metadata["purpose"] == billing.PurposeProductSubscription {
			return true, nil
		}
		_, isKnown := h.Products.BySubscriptionID(inv.SubscriptionID())
		return isKnown, nil
	}
	return false, nil
}

func eventIsProduct(event stripe.Event) bool {
	var obj struct {
		Metadata map[string]string `json:"metadata"`
		Parent   struct {
			SubscriptionDetails struct {
				Metadata map[string]string `json:"metadata"`
			} `json:"subscription_details"`
		} `json:"parent"`
	}
	if json.Unmarshal(event.Data.Raw, &obj) != nil {
		return false
	}
	return obj.Metadata["purpose"] == billing.PurposeProductSubscription ||
		obj.Parent.SubscriptionDetails.Metadata["purpose"] == billing.PurposeProductSubscription
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
