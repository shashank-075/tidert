package billingapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/stripe/stripe-go/v82"

	"github.com/tidert/tidert/gateway/ee/billing"
	"github.com/tidert/tidert/gateway/ee/billingdb"
	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/quota"
)

// BillingHandler serves the user-facing Stripe endpoints (/v1/billing/*)
// and the Stripe webhook (/webhooks/stripe). The admin price-map endpoints
// live on PriceMapHandler (further down this file) because they only need
// DB access and the admin gate, not the Stripe client.
type BillingHandler struct {
	DB       *db.Pool
	Plans    *quota.Registry
	Quota    *quota.Engine
	Stripe   *billing.Service
	Products *ProductBillingHandler
}

// ── User endpoints ───────────────────────────────────────────────────

type checkoutReq struct {
	PriceID    string `json:"price_id"`
	SuccessURL string `json:"success_url"`
	CancelURL  string `json:"cancel_url"`
}

type portalReq struct {
	ReturnURL string `json:"return_url"`
}

func validateBillingRedirectURL(rawURL string) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return fmt.Errorf("redirect url is required")
	}
	if strings.ContainsAny(trimmed, "\\\r\n\x00") {
		return fmt.Errorf("redirect url contains invalid characters")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil {
		return fmt.Errorf("redirect url must be a valid absolute URL without credentials")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	isLocal := host == "localhost" || host == "127.0.0.1"
	if scheme != "https" && !(scheme == "http" && isLocal) {
		return fmt.Errorf("redirect url must use https")
	}
	allowedRaw := strings.TrimSpace(os.Getenv("TIDE_GATEWAY_BILLING_ALLOWED_ORIGINS"))
	if allowedRaw == "" {
		allowedRaw = strings.TrimSpace(os.Getenv("TIDE_GATEWAY_CORS_ALLOW_ORIGINS"))
	}
	if allowedRaw != "" {
		origin := scheme + "://" + strings.ToLower(u.Host)
		matched := false
		for _, item := range strings.Split(allowedRaw, ",") {
			cand := strings.TrimRight(strings.ToLower(strings.TrimSpace(item)), "/")
			if cand == "" || cand == "*" {
				continue
			}
			if cand == origin {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("redirect url origin is not in allowed origins")
		}
	}
	return nil
}

func (h *BillingHandler) CreateCheckout(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "authentication_required"))
		return
	}
	if !h.Stripe.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("billing_disabled", "stripe not configured"))
		return
	}
	var body checkoutReq
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.PriceID == "" || body.SuccessURL == "" || body.CancelURL == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "price_id, success_url, cancel_url required"))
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

	// Already subscribed? Change the EXISTING subscription's price (prorated)
	// instead of creating a second subscription (which would double-bill).
	cust, err := billingdb.New(h.DB).GetStripeCustomerByUser(r.Context(), p.UserID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if cust != nil && cust.SubscriptionID != "" && isLiveStatus(cust.Status) {
		if err := h.Stripe.SwapSubscriptionPrice(cust.SubscriptionID, body.PriceID); err != nil {
			writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
			return
		}
		// No redirect: the change is applied in place; the webhook
		// (customer.subscription.updated) reconciles the plan + mirror.
		writeJSON(w, http.StatusOK, map[string]any{"updated": true})
		return
	}

	customerID, err := h.ensureCustomer(r.Context(), p.UserID, p.Email)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
		return
	}
	url, err := h.Stripe.CreateCheckoutSession(customerID, body.PriceID, body.SuccessURL, body.CancelURL, p.UserID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": url})
}

type topupReq struct {
	AmountUSD  float64 `json:"amount_usd"`
	SuccessURL string  `json:"success_url"`
	CancelURL  string  `json:"cancel_url"`
}

// Guardrails for a self-service top-up (real money): reject dust and cap the
// single-purchase amount. Presets live in the client; this is the server floor.
const (
	topupMinUSD = 5.0
	topupMaxUSD = 500.0
)

// CreateTopup (POST /v1/billing/topup) opens a ONE-TIME Checkout session to buy
// extra usage credit that tops up the user's overage wallet. On payment, the
// Stripe webhook credits the wallet (exactly once) and lifts the block. Lazily
// creates the Stripe customer on first use, like CreateCheckout.
func (h *BillingHandler) CreateTopup(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "authentication_required"))
		return
	}
	if !h.Stripe.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("billing_disabled", "stripe not configured"))
		return
	}
	var body topupReq
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.SuccessURL == "" || body.CancelURL == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "success_url, cancel_url required"))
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
	if body.AmountUSD < topupMinUSD || body.AmountUSD > topupMaxUSD {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_amount",
			fmt.Sprintf("amount_usd must be between %.0f and %.0f", topupMinUSD, topupMaxUSD)))
		return
	}
	// Round to whole cents to avoid float dust reaching Stripe.
	amountCents := int64(math.Round(body.AmountUSD * 100))

	customerID, err := h.ensureCustomer(r.Context(), p.UserID, p.Email)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
		return
	}
	url, err := h.Stripe.CreateTopupCheckoutSession(customerID, amountCents, body.SuccessURL, body.CancelURL, p.UserID, p.Email)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": url})
}

// isLiveStatus reports whether a subscription status counts as "the user is
// currently subscribed" (so a plan pick should swap, not create a new sub).
func isLiveStatus(status string) bool {
	switch status {
	case "active", "trialing", "past_due":
		return true
	default:
		return false
	}
}

// CreatePortal (POST /v1/billing/portal) opens the Customer Portal for the
// authenticated user. Requires an existing Stripe customer.
func (h *BillingHandler) CreatePortal(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "authentication_required"))
		return
	}
	if !h.Stripe.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("billing_disabled", "stripe not configured"))
		return
	}
	var body portalReq
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.ReturnURL == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "return_url required"))
		return
	}
	if err := validateBillingRedirectURL(body.ReturnURL); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_redirect_url", "return_url: "+err.Error()))
		return
	}
	cust, err := billingdb.New(h.DB).GetStripeCustomerByUser(r.Context(), p.UserID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if cust == nil {
		writeJSON(w, http.StatusBadRequest, errPayload("no_customer", "no subscription to manage"))
		return
	}
	url, err := h.Stripe.CreatePortalSession(cust.CustomerID, body.ReturnURL)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": url})
}

type changePlanReq struct {
	PriceID   string `json:"price_id"`
	ReturnURL string `json:"return_url"`
}

// ChangePlan (POST /v1/billing/change-plan) returns a portal URL that confirms
// and charges a plan change on Stripe. Requires an active subscription.
func (h *BillingHandler) ChangePlan(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "authentication_required"))
		return
	}
	if !h.Stripe.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("billing_disabled", "stripe not configured"))
		return
	}
	var body changePlanReq
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.PriceID == "" || body.ReturnURL == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "price_id, return_url required"))
		return
	}
	if err := validateBillingRedirectURL(body.ReturnURL); err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_redirect_url", "return_url: "+err.Error()))
		return
	}
	cust, err := billingdb.New(h.DB).GetStripeCustomerByUser(r.Context(), p.UserID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if cust == nil || cust.SubscriptionID == "" || !isLiveStatus(cust.Status) {
		writeJSON(w, http.StatusBadRequest, errPayload("no_subscription", "no active subscription"))
		return
	}
	url, err := h.Stripe.ChangePlanPortalURL(cust.CustomerID, cust.SubscriptionID, body.PriceID, body.ReturnURL)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": url})
}

// GetSubscription (GET /v1/billing/subscription) returns the user's current
// billing state + effective plan. Works even when Stripe is disabled (it
// just reports the plan with no subscription details).
func (h *BillingHandler) GetSubscription(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "authentication_required"))
		return
	}
	_, planID, _, _, _ := h.Plans.UserPlanSnapshot(r.Context(), p.UserID)

	resp := map[string]any{
		"plan_id":          planID,
		"has_subscription": false,
		"status":           "",
	}
	cust, err := billingdb.New(h.DB).GetStripeCustomerByUser(r.Context(), p.UserID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if cust != nil {
		resp["has_subscription"] = cust.SubscriptionID != ""
		resp["status"] = cust.Status
		resp["cancel_at_period_end"] = cust.CancelAtPeriodEnd
		if cust.CurrentPeriodEnd != nil {
			resp["current_period_end"] = cust.CurrentPeriodEnd.UTC().Format(time.RFC3339)
		}
		// Report the plan the Stripe subscription is actually on (mapped from
		// its live price), not just the quota snapshot — which can lag behind a
		// plan change until the webhook reconciles (e.g. local dev with no
		// webhook forwarding). Keeps the billing UI's up/down-grade state and
		// the change-plan flow correct.
		if cust.SubscriptionID != "" && isLiveStatus(cust.Status) && h.Stripe.Enabled() {
			if priceID, e := h.Stripe.SubscriptionPriceID(cust.SubscriptionID); e == nil && priceID != "" {
				if opts, e2 := billingdb.New(h.DB).ListBillingPlanOptions(r.Context()); e2 == nil {
					for _, o := range opts {
						if o.PriceID == priceID {
							resp["plan_id"] = o.PlanID
							resp["price_id"] = o.PriceID
							resp["interval"] = o.Interval
							break
						}
					}
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// ListPlans (GET /v1/billing/plans) returns the purchasable options the UI
// renders on its upgrade screen. Empty until the operator seeds the
// price-map (PUT /admin/billing/price-map).
func (h *BillingHandler) ListPlans(w http.ResponseWriter, r *http.Request) {
	options, err := billingdb.New(h.DB).ListBillingPlanOptions(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	// Enrich with the real Stripe amount/currency so the UI never shows a
	// price that differs from what's charged. Best-effort: a failed fetch
	// leaves the option at 0/"" and the UI falls back to its own copy.
	if h.Stripe.Enabled() {
		for i := range options {
			if pi, perr := h.Stripe.GetPrice(options[i].PriceID); perr == nil {
				options[i].UnitAmount = pi.Amount
				options[i].Currency = pi.Currency
				options[i].ProductName = pi.ProductName
				options[i].Description = pi.Description
				options[i].Features = pi.Features
				options[i].Metadata = pi.Metadata
				if pi.Interval != "" {
					options[i].Interval = pi.Interval
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": options})
}

// PaymentMethod (GET /v1/billing/payment-method) — the user's default
// payment method (or null when none on file).
func (h *BillingHandler) PaymentMethod(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "authentication_required"))
		return
	}
	if !h.Stripe.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("billing_disabled", "stripe not configured"))
		return
	}
	cust, err := billingdb.New(h.DB).GetStripeCustomerByUser(r.Context(), p.UserID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if cust == nil {
		writeJSON(w, http.StatusOK, map[string]any{"payment_method": nil})
		return
	}
	pm, err := h.Stripe.GetDefaultPaymentMethod(cust.CustomerID, cust.SubscriptionID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"payment_method": pm})
}

// Invoices (GET /v1/billing/invoices) — the user's recent invoices.
func (h *BillingHandler) Invoices(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "authentication_required"))
		return
	}
	if !h.Stripe.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("billing_disabled", "stripe not configured"))
		return
	}
	cust, err := billingdb.New(h.DB).GetStripeCustomerByUser(r.Context(), p.UserID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if cust == nil {
		writeJSON(w, http.StatusOK, map[string]any{"data": []any{}})
		return
	}
	invs, err := h.Stripe.ListInvoices(cust.CustomerID, 12)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": invs})
}

// Cancel (POST /v1/billing/cancel) — schedule cancellation at period end.
func (h *BillingHandler) Cancel(w http.ResponseWriter, r *http.Request) {
	h.setCancel(w, r, true)
}

// Resume (POST /v1/billing/resume) — undo a scheduled cancellation.
func (h *BillingHandler) Resume(w http.ResponseWriter, r *http.Request) {
	h.setCancel(w, r, false)
}

func (h *BillingHandler) setCancel(w http.ResponseWriter, r *http.Request, cancel bool) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "authentication_required"))
		return
	}
	if !h.Stripe.Enabled() {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("billing_disabled", "stripe not configured"))
		return
	}
	cust, err := billingdb.New(h.DB).GetStripeCustomerByUser(r.Context(), p.UserID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if cust == nil || cust.SubscriptionID == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("no_subscription", "no active subscription"))
		return
	}
	if cancel {
		// One path for every cancellation: after it Stripe never charges the
		// card again (paid-up: ends at period end; unpaid: stops now).
		endsAt, stoppedNow, err := h.Stripe.ScheduleCancel(cust.SubscriptionID)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
			return
		}
		h.cancelOtherPlanSubscriptions(r.Context(), cust.CustomerID, cust.SubscriptionID)
		if stoppedNow {
			_ = h.downgradeToDefault(r.Context(), p.UserID, cust.CustomerID, "canceled", "user:cancel")
			writeJSON(w, http.StatusOK, map[string]any{"cancel_at_period_end": true, "canceled_now": true})
			return
		}
		_ = billingdb.New(h.DB).SetCancelAtPeriodEnd(r.Context(), cust.CustomerID, true)
		writeJSON(w, http.StatusOK, map[string]any{"cancel_at_period_end": true, "ends_at": endsAt})
		return
	}
	if err := h.Stripe.SetCancelAtPeriodEnd(cust.SubscriptionID, cancel); err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
		return
	}
	// Mirror the flag locally so the UI reflects it immediately; the
	// authoritative update still arrives via customer.subscription.updated.
	_ = billingdb.New(h.DB).SetCancelAtPeriodEnd(r.Context(), cust.CustomerID, cancel)
	writeJSON(w, http.StatusOK, map[string]any{"cancel_at_period_end": cancel})
}

// CancelNow (POST /v1/billing/cancel-now) — cancel the caller's subscription
// immediately (not at period end). Used by account deletion, so a paid plan
// can't outlive a deleted account. A no-op success when there is nothing to
// cancel, so deleting a free-plan account is never blocked.
func (h *BillingHandler) CancelNow(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, errPayload("unauthorized", "authentication_required"))
		return
	}
	closed, err := billing.CloseAccountBilling(r.Context(), h.DB, h.Stripe, p.UserID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errPayload("stripe_error", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"canceled": closed.Plan, "plan": closed.Plan})
}

// creditTopup applies a paid overage top-up to the user's wallet, exactly once.
// Uses amount_total (what Stripe actually charged) as the authoritative amount,
// credits via the idempotent session-id ledger, then mirrors the new balance in
// the engine RAM and clears any sticky block so the user is unblocked at once.
func (h *BillingHandler) creditTopup(ctx context.Context, s webhookSession) error {
	userID := h.resolveUserID(ctx, s.Metadata, s.Customer)
	amountUSD := float64(s.AmountTotal) / 100.0
	if userID == "" || s.ID == "" || amountUSD <= 0 {
		log.Warn().Str("session", s.ID).Str("user", userID).Float64("usd", amountUSD).
			Msg("billing: overage top-up missing user/amount — skipping (no retry)")
		return nil // permanent: nothing to act on
	}
	newBalance, credited, err := h.DB.CreditOverageTopupOnce(ctx, s.ID, userID, amountUSD)
	if err != nil {
		return err // transient → Stripe retries
	}
	if !credited {
		return nil // already applied (idempotent)
	}
	if h.Quota != nil {
		h.Quota.SetOverageBalance(userID, newBalance) // RAM mirror for the hot path
		h.Quota.ClearBlock(userID)                    // unblock immediately
	}
	// A project is paid with its creator's Stripe customer: linking that
	// customer to the project would steer the creator's own billing events to it.
	if s.Customer != "" && !db.IsProjectAccount(userID) {
		_ = billingdb.New(h.DB).LinkStripeCustomer(ctx, userID, s.Customer)
	}
	log.Info().Str("user", userID).Float64("usd", amountUSD).Float64("balance", newBalance).
		Msg("billing: overage wallet topped up")
	return nil
}

func (h *BillingHandler) ensureCustomer(ctx context.Context, userID, email string) (string, error) {
	cust, err := billingdb.New(h.DB).GetStripeCustomerByUser(ctx, userID)
	if err != nil {
		return "", err
	}
	if cust != nil && cust.CustomerID != "" {
		return cust.CustomerID, nil
	}
	customerID, err := h.Stripe.CreateCustomer(email, userID)
	if err != nil {
		return "", err
	}
	if linkErr := billingdb.New(h.DB).LinkStripeCustomer(ctx, userID, customerID); linkErr != nil {
		return "", linkErr
	}
	return customerID, nil
}

// ── Webhook ──────────────────────────────────────────────────────────

// Minimal, version-robust views of the Stripe objects we react to. The
// SDK verifies the signature (ConstructEvent); we then decode the raw JSON
// ourselves so a future Stripe API field reshuffle can't break the build.
type webhookSession struct {
	ID            string            `json:"id"`
	Customer      string            `json:"customer"`
	Subscription  string            `json:"subscription"`
	AmountTotal   int64             `json:"amount_total"`   // cents actually charged
	PaymentStatus string            `json:"payment_status"` // "paid" when settled
	Metadata      map[string]string `json:"metadata"`
}

type webhookSubscription struct {
	ID                string `json:"id"`
	Customer          string `json:"customer"`
	Status            string `json:"status"`
	CancelAtPeriodEnd bool   `json:"cancel_at_period_end"`
	CancelAt          int64  `json:"cancel_at"`
	CurrentPeriodEnd  int64  `json:"current_period_end"`
	Items             struct {
		Data []struct {
			CurrentPeriodEnd int64 `json:"current_period_end"`
			Price            struct {
				ID string `json:"id"`
			} `json:"price"`
		} `json:"data"`
	} `json:"items"`
	Metadata map[string]string `json:"metadata"`
}

type webhookInvoice struct {
	Customer      string `json:"customer"`
	BillingReason string `json:"billing_reason"`
	Subscription  string `json:"subscription"`
	Parent        struct {
		SubscriptionDetails struct {
			Subscription string `json:"subscription"`
		} `json:"subscription_details"`
	} `json:"parent"`
}

func (inv webhookInvoice) SubscriptionID() string {
	if inv.Subscription != "" {
		return inv.Subscription
	}
	return inv.Parent.SubscriptionDetails.Subscription
}

// Webhook (POST /webhooks/stripe) — PUBLIC route. Auth is the Stripe
// signature, verified against the configured signing secret. Reads the
// RAW body (no middleware may consume it first).
func (h *BillingHandler) Webhook(w http.ResponseWriter, r *http.Request) {
	if !h.Stripe.Enabled() || !h.Stripe.WebhookConfigured() {
		writeJSON(w, http.StatusServiceUnavailable, errPayload("billing_disabled", "stripe webhook not configured"))
		return
	}
	payload, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errPayload("bad_body", err.Error()))
		return
	}
	sigHeader := r.Header.Get("Stripe-Signature")
	event, err := h.Stripe.ConstructEvent(payload, sigHeader)
	if err != nil {
		log.Warn().
			Int("payload_len", len(payload)).
			Int("sig_len", len(sigHeader)).
			Bool("secret_set", h.Stripe.WebhookConfigured()).
			Err(err).
			Msg("billing: webhook signature verify failed")
		// 400 so Stripe retries; a bad signature is never a server fault.
		writeJSON(w, http.StatusBadRequest, errPayload("bad_signature", err.Error()))
		return
	}

	// Idempotency: Stripe delivers at-least-once. If we've already processed
	// this event id, acknowledge with 200 and do nothing.
	if seen, derr := billingdb.New(h.DB).StripeEventSeen(r.Context(), event.ID); derr == nil && seen {
		writeJSON(w, http.StatusOK, map[string]any{"received": true, "duplicate": true})
		return
	}

	if err := h.processEvent(r.Context(), event); err != nil {
		// Transient failure (DB, etc.). Return 500 WITHOUT marking the event
		// processed, so Stripe retries it later.
		log.Error().Err(err).Str("event", event.ID).Str("type", string(event.Type)).
			Msg("billing: webhook processing failed (will retry)")
		writeJSON(w, http.StatusInternalServerError, errPayload("processing_error", err.Error()))
		return
	}

	if e := billingdb.New(h.DB).MarkStripeEvent(r.Context(), event.ID, string(event.Type)); e != nil {
		log.Warn().Err(e).Str("event", event.ID).Msg("billing: mark event processed failed")
	}
	writeJSON(w, http.StatusOK, map[string]any{"received": true})
}

// processEvent dispatches a verified event. Returns an error ONLY for
// transient failures worth retrying (DB errors); permanent "can't act" cases
// (malformed payload, unknown user, unmapped price) are logged and return nil
// so Stripe stops retrying.
func (h *BillingHandler) processEvent(ctx context.Context, event stripe.Event) error {
	h.guardCanceledUnpaid(event)
	if handled, err := h.Products.HandleEvent(ctx, event); handled {
		return err
	}
	switch string(event.Type) {
	case "checkout.session.completed":
		var s webhookSession
		if err := json.Unmarshal(event.Data.Raw, &s); err != nil {
			return nil
		}
		// Self-service overage top-up (one-time payment). Credit the wallet
		// EXACTLY once (session_id ledger) with what was ACTUALLY paid
		// (amount_total, authoritative), then lift the block.
		if s.Metadata != nil && s.Metadata["purpose"] == "overage_topup" && s.PaymentStatus == "paid" {
			return h.creditTopup(ctx, s)
		}
		userID := h.resolveUserID(ctx, s.Metadata, s.Customer)
		if userID != "" && s.Customer != "" && !db.IsProjectAccount(userID) {
			return billingdb.New(h.DB).LinkStripeCustomer(ctx, userID, s.Customer)
		}
		return nil
	case "customer.subscription.created":
		var sub webhookSubscription
		if err := json.Unmarshal(event.Data.Raw, &sub); err != nil {
			return nil
		}
		return h.applySubscription(ctx, sub, true) // new sub → fresh allowance
	case "customer.subscription.updated":
		var sub webhookSubscription
		if err := json.Unmarshal(event.Data.Raw, &sub); err != nil {
			return nil
		}
		return h.applySubscription(ctx, sub, false) // reset only if plan changed
	case "customer.subscription.deleted":
		var sub webhookSubscription
		if err := json.Unmarshal(event.Data.Raw, &sub); err != nil {
			return nil
		}
		return h.revertSubscription(ctx, sub)
	case "invoice.payment_failed":
		var inv webhookInvoice
		if err := json.Unmarshal(event.Data.Raw, &inv); err == nil && inv.Customer != "" {
			if stopped, err := h.stopIfCanceled(ctx, inv); stopped || err != nil {
				return err
			}
			if err := billingdb.New(h.DB).SetStripeSubscriptionStatus(ctx, inv.Customer, "past_due"); err != nil {
				return err
			}
			return h.revokeOnFailedCharge(ctx, inv)
		}
		return nil
	case "invoice.paid":
		// Renewal payment → start a fresh usage period for the user.
		// (The first invoice — billing_reason "subscription_create" — is
		// already handled by subscription.created, so only reset on cycles.)
		var inv webhookInvoice
		if err := json.Unmarshal(event.Data.Raw, &inv); err == nil &&
			inv.Customer != "" && inv.BillingReason == "subscription_cycle" {
			uid := h.resolveUserID(ctx, nil, inv.Customer)
			if uid != "" {
				if e := quota.ResetUserCycle(ctx, h.DB, h.Quota, uid); e != nil {
					return e
				}
				// Stamp the marker so the reconciler won't re-reset this cycle.
				if e := billingdb.New(h.DB).StampCycleReset(ctx, uid, time.Now().UTC()); e != nil {
					return e
				}
				return nil
			}
		}
		return nil
	default:
		return nil
	}
}

// applySubscription mirrors an active/updated subscription into the billing
// table and, when the price maps to a plan and the subscription is live,
// updates the user's plan through the shared write path.
func (h *BillingHandler) applySubscription(ctx context.Context, sub webhookSubscription, isNew bool) error {
	userID := h.resolveUserID(ctx, sub.Metadata, sub.Customer)
	if userID == "" {
		log.Warn().Str("subscription", sub.ID).Msg("billing: subscription event with no resolvable user")
		return nil // can't map — not retryable
	}

	priceID := ""
	periodEnd := sub.CurrentPeriodEnd
	if len(sub.Items.Data) > 0 {
		priceID = sub.Items.Data[0].Price.ID
		if periodEnd == 0 {
			periodEnd = sub.Items.Data[0].CurrentPeriodEnd
		}
	}

	var pe *time.Time
	if periodEnd > 0 {
		t := time.Unix(periodEnd, 0).UTC()
		pe = &t
	}
	if e := billingdb.New(h.DB).UpsertStripeSubscription(ctx, billingdb.StripeCustomer{
		UserID:            userID,
		CustomerID:        sub.Customer,
		SubscriptionID:    sub.ID,
		Status:            sub.Status,
		CurrentPeriodEnd:  pe,
		CancelAtPeriodEnd: sub.CancelAtPeriodEnd,
	}); e != nil {
		return e // transient DB error — retry
	}

	// Terminal, non-paying status (unpaid / canceled / incomplete_expired) →
	// drop to the default (free) plan now, so a failed renewal can never leave
	// a paid plan active for free — whatever Stripe's dunning config does. When
	// the user later PAYS, Stripe flips the status back to active and the block
	// below re-grants the paid plan with a fresh allowance (currentPlan != plan
	// → ResetUserQuota), so recovery is clean and automatic.
	if isTerminalStatus(sub.Status) {
		return h.downgradeToDefault(ctx, userID, sub.Customer, sub.Status, "stripe:"+sub.Status)
	}
	// A failed charge revokes the paid plan at once: no usage is served on
	// credit. The subscription stays (Stripe retries); a successful payment
	// flips it back to active and the block below re-grants the plan.
	if sub.Status == "past_due" {
		return h.revokePaidPlan(ctx, userID, "stripe:past_due")
	}

	// Only live subscriptions grant a paid plan. past_due keeps the plan (grace
	// window) until Stripe recovers the payment or gives up.
	if priceID == "" || (sub.Status != "active" && sub.Status != "trialing") {
		return nil
	}
	planID, _, found, err := billingdb.New(h.DB).PlanForStripePrice(ctx, priceID)
	if err != nil {
		return err // transient DB error — retry
	}
	if !found {
		log.Warn().Str("price", priceID).Msg("billing: no plan mapped for price — skipping plan update")
		return nil // unmapped price — not retryable
	}

	// New subscription OR a plan change → start a fresh usage period so the
	// user is never blocked by past consumption (e.g. upgrading while at the
	// cap must unblock immediately).
	currentPlan, _ := billingdb.New(h.DB).UserPlanID(ctx, userID)
	if isNew || currentPlan != planID {
		if e := quota.ResetUserQuota(ctx, h.DB, h.Quota, userID); e != nil {
			return e
		}
	}
	return quota.AssignUserPlan(ctx, h.DB, h.Plans, h.Quota, userID, planID, nil, "stripe", "stripe", "stripe:"+sub.Status)
}

// revertSubscription downgrades the user to the default (free) plan when
// their subscription is canceled, and clears the billing mirror.
func (h *BillingHandler) revertSubscription(ctx context.Context, sub webhookSubscription) error {
	userID := h.resolveUserID(ctx, sub.Metadata, sub.Customer)
	if userID == "" {
		return nil
	}
	return h.downgradeToDefault(ctx, userID, sub.Customer, "canceled", "stripe:subscription_deleted")
}

// isTerminalStatus reports a subscription status that means "no longer paying" —
// the account must drop to the default (free) plan. Covers a Stripe account
// configured to CANCEL after failed retries AND one configured to mark UNPAID.
// past_due is deliberately NOT here: it's the grace window where we keep access
// while Stripe retries the card.
func isTerminalStatus(status string) bool {
	switch status {
	case "canceled", "unpaid", "incomplete_expired":
		return true
	default:
		return false
	}
}

// downgradeToDefault drops the user to the default (free) plan and records the
// terminal status in the mirror. Used by the deletion webhook AND when an
// update arrives with a terminal (unpaid/canceled) status, so a non-paying user
// can never keep a paid plan for free — regardless of the Stripe dunning config.
func (h *BillingHandler) downgradeToDefault(ctx context.Context, userID, customerID, status, reason string) error {
	defID, err := billingdb.New(h.DB).DefaultPlanID(ctx)
	if err != nil {
		return err
	}
	if defID != "" {
		if e := quota.AssignUserPlan(ctx, h.DB, h.Plans, h.Quota, userID, defID, nil, "stripe", "stripe", reason); e != nil {
			return e
		}
	}
	return billingdb.New(h.DB).UpsertStripeSubscription(ctx, billingdb.StripeCustomer{
		UserID:     userID,
		CustomerID: customerID,
		Status:     status,
	})
}

// resolveUserID prefers the user_id we stamped in metadata; falls back to
// the customer -> user mapping recorded at checkout.
func (h *BillingHandler) resolveUserID(ctx context.Context, metadata map[string]string, customerID string) string {
	if metadata != nil {
		if uid := metadata["user_id"]; uid != "" {
			return uid
		}
	}
	if customerID == "" {
		return ""
	}
	uid, err := billingdb.New(h.DB).UserIDForStripeCustomer(ctx, customerID)
	if err != nil {
		log.Warn().Err(err).Str("customer", customerID).Msg("billing: customer->user lookup failed")
		return ""
	}
	return uid
}

// ── Admin price-map endpoints ────────────────

// PriceMapHandler maps Stripe prices to plans.
type PriceMapHandler struct {
	DB           *db.Pool
	RequireAdmin func(http.ResponseWriter, *http.Request) bool
}

func (h *PriceMapHandler) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if h.RequireAdmin == nil {
		writeJSON(w, http.StatusForbidden, errPayload("forbidden", "admin only"))
		return false
	}
	return h.RequireAdmin(w, r)
}

type priceMapReq struct {
	StripePriceID string `json:"stripe_price_id"`
	PlanID        string `json:"plan_id"`
	Interval      string `json:"interval"`
}

// PutStripePriceMap (PUT /admin/billing/price-map) seeds / updates a Stripe
// price -> plan mapping.
func (h *PriceMapHandler) PutStripePriceMap(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	var body priceMapReq
	if err := decodeJSON(r, &body); err != nil {
		badJSON(w, err)
		return
	}
	if body.StripePriceID == "" || body.PlanID == "" {
		writeJSON(w, http.StatusBadRequest, errPayload("missing_field", "stripe_price_id + plan_id required"))
		return
	}
	interval := body.Interval
	if interval == "" {
		interval = "month"
	}
	if interval != "month" && interval != "year" {
		writeJSON(w, http.StatusBadRequest, errPayload("invalid_field", "interval must be 'month' or 'year'"))
		return
	}
	exists, err := billingdb.New(h.DB).PlanExists(r.Context(), body.PlanID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	if !exists {
		writeJSON(w, http.StatusNotFound, errPayload("not_found", "plan_not_found: "+body.PlanID))
		return
	}
	if err := billingdb.New(h.DB).UpsertStripePriceMap(r.Context(), body.StripePriceID, body.PlanID, interval); err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"stripe_price_id": body.StripePriceID,
		"plan_id":         body.PlanID,
		"interval":        interval,
	})
}

// ListStripePriceMap (GET /admin/billing/price-map) returns every mapping.
func (h *PriceMapHandler) ListStripePriceMap(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}
	entries, err := billingdb.New(h.DB).ListStripePriceMap(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errPayload("db", err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": entries})
}

// stopIfCanceled handles a failed renewal of a subscription the customer has
// already asked to cancel: instead of letting Stripe retry the card until
// period end, the subscription ends now and the invoice is voided.
func (h *BillingHandler) stopIfCanceled(ctx context.Context, inv webhookInvoice) (bool, error) {
	subID := inv.Subscription
	if subID == "" {
		subID = inv.Parent.SubscriptionDetails.Subscription
	}
	if subID == "" {
		return false, nil
	}
	snap, err := h.Stripe.SubscriptionSnapshot(subID)
	if err != nil {
		return false, err
	}
	if !snap.Found || !snap.CancelAtPeriodEnd {
		return false, nil
	}
	if err := h.Stripe.StopCharging(subID); err != nil {
		return false, err
	}
	userID := h.resolveUserID(ctx, nil, inv.Customer)
	if userID != "" {
		if cust, _ := billingdb.New(h.DB).GetStripeCustomerByUser(ctx, userID); cust != nil && cust.SubscriptionID == subID {
			if err := h.downgradeToDefault(ctx, userID, inv.Customer, "canceled", "stripe:canceled_unpaid"); err != nil {
				return true, err
			}
		}
	}
	log.Info().Str("subscription", subID).Str("customer", inv.Customer).Msg("billing: renewal failed after the customer canceled — stopped, invoice voided")
	return true, nil
}

// revokePaidPlan drops the user to the default plan without touching the
// subscription mirror (it stays past_due, so a later payment restores it).
func (h *BillingHandler) revokePaidPlan(ctx context.Context, userID, reason string) error {
	defID, err := billingdb.New(h.DB).DefaultPlanID(ctx)
	if err != nil || defID == "" {
		return err
	}
	if cur, _ := billingdb.New(h.DB).UserPlanID(ctx, userID); cur == defID {
		return nil
	}
	return quota.AssignUserPlan(ctx, h.DB, h.Plans, h.Quota, userID, defID, nil, "stripe", "stripe", reason)
}

// revokeOnFailedCharge revokes the paid plan when the failed invoice is the
// plan's own subscription (a product bills separately).
func (h *BillingHandler) revokeOnFailedCharge(ctx context.Context, inv webhookInvoice) error {
	subID := inv.Subscription
	if subID == "" {
		subID = inv.Parent.SubscriptionDetails.Subscription
	}
	userID := h.resolveUserID(ctx, nil, inv.Customer)
	if userID == "" || subID == "" {
		return nil
	}
	cust, err := billingdb.New(h.DB).GetStripeCustomerByUser(ctx, userID)
	if err != nil {
		return err
	}
	if cust == nil || cust.SubscriptionID != subID {
		return nil
	}
	return h.revokePaidPlan(ctx, userID, "stripe:payment_failed")
}

// cancelOtherPlanSubscriptions cancels any second plan subscription the
// customer may have on Stripe (only the tracked one is known locally; another
// one would keep billing after the customer cancelled).
func (h *BillingHandler) cancelOtherPlanSubscriptions(ctx context.Context, customerID, keep string) {
	if customerID == "" {
		return
	}
	others, err := h.Stripe.OtherLiveSubscriptions(customerID, keep)
	if err != nil {
		log.Warn().Err(err).Str("customer", customerID).Msg("billing: listing other subscriptions on cancel failed")
		return
	}
	for _, o := range others {
		if o.PriceID == "" {
			continue
		}
		if _, _, found, _ := billingdb.New(h.DB).PlanForStripePrice(ctx, o.PriceID); !found {
			continue // a product subscription: cancelled on its own
		}
		if _, _, err := h.Stripe.ScheduleCancel(o.ID); err != nil {
			log.Warn().Err(err).Str("subscription", o.ID).Msg("billing: cancelling a second plan subscription failed")
			continue
		}
		log.Info().Str("subscription", o.ID).Str("customer", customerID).Msg("billing: second plan subscription cancelled with the first")
	}
}

// guardCanceledUnpaid: a subscription the customer asked to cancel (here, in
// the Stripe portal, for a number or a product) whose charge failed is
// stopped at once, so Stripe never retries the card.
func (h *BillingHandler) guardCanceledUnpaid(event stripe.Event) {
	t := string(event.Type)
	if t != "customer.subscription.updated" && t != "customer.subscription.created" {
		return
	}
	var sub webhookSubscription
	if json.Unmarshal(event.Data.Raw, &sub) != nil || sub.ID == "" {
		return
	}
	if (sub.CancelAtPeriodEnd || sub.CancelAt > 0) && billing.Unpaid(sub.Status) {
		if err := h.Stripe.StopCharging(sub.ID); err != nil {
			log.Warn().Err(err).Str("subscription", sub.ID).Msg("billing: stopping a cancelled unpaid subscription failed (the sweep retries)")
			return
		}
		log.Info().Str("subscription", sub.ID).Msg("billing: cancelled + unpaid subscription stopped, invoice voided")
	}
}
