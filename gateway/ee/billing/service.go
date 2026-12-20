// Package billing wraps the Stripe SDK with the few operations the gateway
// needs: create a customer, open a Checkout session (subscription mode),
// open the Customer Portal, and verify webhook signatures. All persistence
// lives in internal/db (stripe_repo.go); this package only talks to Stripe.
//
// The gateway runs fine with Stripe unconfigured: NewService with an empty
// secret key returns a Service whose Enabled() is false, and the HTTP
// handlers answer 503 (billing_disabled) instead of calling Stripe.
package billing

import (
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/stripe/stripe-go/v82"
	portalsession "github.com/stripe/stripe-go/v82/billingportal/session"
	checkoutsession "github.com/stripe/stripe-go/v82/checkout/session"
	"github.com/stripe/stripe-go/v82/customer"
	"github.com/stripe/stripe-go/v82/invoice"
	"github.com/stripe/stripe-go/v82/price"
	"github.com/stripe/stripe-go/v82/product"
	"github.com/stripe/stripe-go/v82/subscription"
	"github.com/stripe/stripe-go/v82/webhook"
)

// PaymentMethodInfo is the display subset of a customer's default payment
// method. Type is "card" | "link" | …; card fields are empty for non-card.
type PaymentMethodInfo struct {
	Type     string `json:"type"`
	Brand    string `json:"brand"`
	Last4    string `json:"last4"`
	ExpMonth int64  `json:"exp_month"`
	ExpYear  int64  `json:"exp_year"`
}

// InvoiceInfo is the display subset of a Stripe invoice. Total is in the
// currency's minor unit. HostedURL opens the invoice; PDF downloads it.
type InvoiceInfo struct {
	Number    string `json:"number"`
	Created   int64  `json:"created"`
	Total     int64  `json:"total"`
	Currency  string `json:"currency"`
	Status    string `json:"status"`
	HostedURL string `json:"hosted_url"`
	PDF       string `json:"pdf"`
}

// PriceInfo is the display-relevant subset of a Stripe Price (+ its
// Product). Amount is in the currency's minor unit (e.g. cents). Interval
// is "month" | "year". ProductName / Description / Features / Metadata come
// from the expanded Product so the UI can be driven from the Stripe
// dashboard (marketing_features + metadata) rather than hard-coded copy.
type PriceInfo struct {
	Amount      int64
	Currency    string
	Interval    string
	Active      bool
	ProductName string
	Description string
	Features    []string
	Metadata    map[string]string
}

type Service struct {
	secretKey     string
	webhookSecret string
}

// NewService configures the global Stripe key (the SDK is package-global)
// and returns the service. An empty secretKey yields a disabled service.
func NewService(secretKey, webhookSecret string) *Service {
	if secretKey != "" {
		stripe.Key = secretKey
	}
	return &Service{secretKey: secretKey, webhookSecret: webhookSecret}
}

// Enabled reports whether a Stripe secret key is configured.
func (s *Service) Enabled() bool { return s != nil && s.secretKey != "" }

// WebhookConfigured reports whether the webhook signing secret is set.
func (s *Service) WebhookConfigured() bool { return s != nil && s.webhookSecret != "" }

// CreateCustomer creates a Stripe customer carrying the gateway user id in
// metadata (so every downstream subscription event can be traced back).
func (s *Service) CreateCustomer(email, userID string) (string, error) {
	params := &stripe.CustomerParams{}
	if email != "" {
		params.Email = stripe.String(email)
	}
	params.AddMetadata("user_id", userID)
	c, err := customer.New(params)
	if err != nil {
		return "", err
	}
	return c.ID, nil
}

// CreateCheckoutSession opens a hosted Checkout session in subscription
// mode for a single price. user_id is stamped on BOTH the session and the
// resulting subscription metadata so webhook events always resolve to a
// user without a DB lookup. Returns the redirect URL.
func (s *Service) CreateCheckoutSession(customerID, priceID, successURL, cancelURL, userID string) (string, error) {
	params := &stripe.CheckoutSessionParams{
		Mode:       stripe.String(string(stripe.CheckoutSessionModeSubscription)),
		Customer:   stripe.String(customerID),
		SuccessURL: stripe.String(successURL),
		CancelURL:  stripe.String(cancelURL),
		LineItems: []*stripe.CheckoutSessionLineItemParams{
			{Price: stripe.String(priceID), Quantity: stripe.Int64(1)},
		},
		SubscriptionData: &stripe.CheckoutSessionSubscriptionDataParams{},
		BillingAddressCollection: stripe.String(
			string(stripe.CheckoutSessionBillingAddressCollectionRequired),
		),
		TaxIDCollection: &stripe.CheckoutSessionTaxIDCollectionParams{
			Enabled: stripe.Bool(true),
		},
		AllowPromotionCodes: stripe.Bool(true),
	}
	// Tax-ID + billing-address collection on an EXISTING customer require
	// letting Checkout write the collected name/address back to the customer
	// (Stripe rejects the session otherwise).
	params.CustomerUpdate = &stripe.CheckoutSessionCustomerUpdateParams{
		Name:    stripe.String("auto"),
		Address: stripe.String("auto"),
	}
	if os.Getenv("STRIPE_AUTOMATIC_TAX") == "true" {
		params.AutomaticTax = &stripe.CheckoutSessionAutomaticTaxParams{
			Enabled: stripe.Bool(true),
		}
	}
	params.AddMetadata("user_id", userID)
	params.SubscriptionData.AddMetadata("user_id", userID)
	sess, err := checkoutsession.New(params)
	if err != nil {
		return "", err
	}
	return sess.URL, nil
}

// CreateTopupCheckoutSession opens a ONE-TIME (mode=payment) Checkout session
// to buy extra usage credit that tops up the user's overage wallet. The amount
// is inline price_data in USD cents. purpose+user_id+amount_usd ride on BOTH
// the session and the payment_intent metadata so the webhook credits the right
// wallet with the right amount, once, without a DB lookup. Returns the URL.
//
// A one-time payment does NOT create an invoice by default, so we set
// InvoiceCreation.Enabled — Stripe then issues a real invoice (PDF), emails it,
// and it shows up in Settings → Billing → Invoices like any other. receipt_email
// adds a payment receipt too, so the buyer always has proof of purchase.
func (s *Service) CreateTopupCheckoutSession(customerID string, amountCents int64, successURL, cancelURL, userID, email string) (string, error) {
	return s.createCreditCheckout(customerID, amountCents, successURL, cancelURL, userID, email, "overage_topup", "Extra usage credit")
}

func (s *Service) createCreditCheckout(customerID string, amountCents int64, successURL, cancelURL, userID, email, purpose, label string) (string, error) {
	amountUSD := strconv.FormatFloat(float64(amountCents)/100.0, 'f', 2, 64)
	params := &stripe.CheckoutSessionParams{
		Mode:       stripe.String(string(stripe.CheckoutSessionModePayment)),
		Customer:   stripe.String(customerID),
		SuccessURL: stripe.String(successURL),
		CancelURL:  stripe.String(cancelURL),
		LineItems: []*stripe.CheckoutSessionLineItemParams{
			{
				Quantity: stripe.Int64(1),
				PriceData: &stripe.CheckoutSessionLineItemPriceDataParams{
					Currency:   stripe.String(string(stripe.CurrencyUSD)),
					UnitAmount: stripe.Int64(amountCents),
					ProductData: &stripe.CheckoutSessionLineItemPriceDataProductDataParams{
						Name: stripe.String(label),
					},
				},
			},
		},
		BillingAddressCollection: stripe.String(
			string(stripe.CheckoutSessionBillingAddressCollectionRequired),
		),
		// Issue a proper invoice for the one-time payment (emailed + listed).
		InvoiceCreation: &stripe.CheckoutSessionInvoiceCreationParams{
			Enabled: stripe.Bool(true),
		},
		PaymentIntentData: &stripe.CheckoutSessionPaymentIntentDataParams{},
	}
	if email != "" {
		params.PaymentIntentData.ReceiptEmail = stripe.String(email)
	}
	params.CustomerUpdate = &stripe.CheckoutSessionCustomerUpdateParams{
		Name:    stripe.String("auto"),
		Address: stripe.String("auto"),
	}
	if os.Getenv("STRIPE_AUTOMATIC_TAX") == "true" {
		params.AutomaticTax = &stripe.CheckoutSessionAutomaticTaxParams{Enabled: stripe.Bool(true)}
	}
	params.AddMetadata("purpose", purpose)
	params.AddMetadata("user_id", userID)
	params.AddMetadata("amount_usd", amountUSD)
	params.PaymentIntentData.AddMetadata("purpose", purpose)
	params.PaymentIntentData.AddMetadata("user_id", userID)
	params.PaymentIntentData.AddMetadata("amount_usd", amountUSD)
	sess, err := checkoutsession.New(params)
	if err != nil {
		return "", err
	}
	return sess.URL, nil
}

const PurposeProductSubscription = "product_subscription"

type ProductCheckout struct {
	CustomerID  string
	UserID      string
	Product     string
	Tier        string
	Interval    string
	Label       string
	AmountCents int64
	Currency    string
	SuccessURL  string
	CancelURL   string
}

func productRecurring(interval string) string {
	if interval == "year" {
		return string(stripe.PriceRecurringIntervalYear)
	}
	return string(stripe.PriceRecurringIntervalMonth)
}

func (s *Service) CreateProductCheckoutSession(c ProductCheckout) (string, error) {
	params := &stripe.CheckoutSessionParams{
		Mode:       stripe.String(string(stripe.CheckoutSessionModeSubscription)),
		Customer:   stripe.String(c.CustomerID),
		SuccessURL: stripe.String(c.SuccessURL),
		CancelURL:  stripe.String(c.CancelURL),
		LineItems: []*stripe.CheckoutSessionLineItemParams{{
			Quantity: stripe.Int64(1),
			PriceData: &stripe.CheckoutSessionLineItemPriceDataParams{
				Currency:   stripe.String(strings.ToLower(c.Currency)),
				UnitAmount: stripe.Int64(c.AmountCents),
				Recurring: &stripe.CheckoutSessionLineItemPriceDataRecurringParams{
					Interval: stripe.String(productRecurring(c.Interval)),
				},
				ProductData: &stripe.CheckoutSessionLineItemPriceDataProductDataParams{
					Name: stripe.String(c.Label),
				},
			},
		}},
		AllowPromotionCodes: stripe.Bool(true),
		SubscriptionData:    &stripe.CheckoutSessionSubscriptionDataParams{},
	}
	params.CustomerUpdate = &stripe.CheckoutSessionCustomerUpdateParams{
		Name:    stripe.String("auto"),
		Address: stripe.String("auto"),
	}
	if os.Getenv("STRIPE_AUTOMATIC_TAX") == "true" {
		params.AutomaticTax = &stripe.CheckoutSessionAutomaticTaxParams{Enabled: stripe.Bool(true)}
	}
	for k, v := range map[string]string{"purpose": PurposeProductSubscription, "user_id": c.UserID, "product": c.Product, "tier": c.Tier, "interval": c.Interval} {
		params.AddMetadata(k, v)
		params.SubscriptionData.AddMetadata(k, v)
	}
	sess, err := checkoutsession.New(params)
	if err != nil {
		return "", err
	}
	return sess.URL, nil
}

// SwapProductTier moves a live product subscription to another tier or
// interval in place (prorated), so a customer never pays two subscriptions
// for the same product.
func (s *Service) SwapProductTier(subID string, c ProductCheckout) error {
	sub, err := subscription.Get(subID, nil)
	if err != nil {
		return err
	}
	if sub.Items == nil || len(sub.Items.Data) == 0 {
		return errors.New("subscription has no items")
	}
	prod, err := product.New(&stripe.ProductParams{Name: stripe.String(c.Label)})
	if err != nil {
		return err
	}
	params := &stripe.SubscriptionParams{
		Items: []*stripe.SubscriptionItemsParams{{
			ID: stripe.String(sub.Items.Data[0].ID),
			PriceData: &stripe.SubscriptionItemPriceDataParams{
				Currency:   stripe.String(strings.ToLower(c.Currency)),
				Product:    stripe.String(prod.ID),
				UnitAmount: stripe.Int64(c.AmountCents),
				Recurring: &stripe.SubscriptionItemPriceDataRecurringParams{
					Interval: stripe.String(productRecurring(c.Interval)),
				},
			},
		}},
		ProrationBehavior: stripe.String("always_invoice"),
		CancelAtPeriodEnd: stripe.Bool(false),
	}
	params.AddMetadata("tier", c.Tier)
	params.AddMetadata("interval", c.Interval)
	_, err = subscription.Update(subID, params)
	return err
}

// CreatePortalSession opens a Customer Portal session so the user can
// manage / cancel their subscription and update payment methods.
func (s *Service) CreatePortalSession(customerID, returnURL string) (string, error) {
	params := &stripe.BillingPortalSessionParams{
		Customer:  stripe.String(customerID),
		ReturnURL: stripe.String(returnURL),
	}
	ps, err := portalsession.New(params)
	if err != nil {
		return "", err
	}
	return ps.URL, nil
}

// ChangePlanPortalURL deep-links to the portal's subscription_update_confirm
// flow so Stripe shows the proration, confirms and charges. Needs the portal
// config's subscription_update enabled for the target product.
func (s *Service) ChangePlanPortalURL(customerID, subID, newPriceID, returnURL string) (string, error) {
	sub, err := subscription.Get(subID, nil)
	if err != nil {
		return "", err
	}
	if sub.Items == nil || len(sub.Items.Data) == 0 {
		return "", errors.New("subscription has no items")
	}
	itemID := sub.Items.Data[0].ID

	params := &stripe.BillingPortalSessionParams{
		Customer:  stripe.String(customerID),
		ReturnURL: stripe.String(returnURL),
		FlowData: &stripe.BillingPortalSessionFlowDataParams{
			Type: stripe.String(string(stripe.BillingPortalSessionFlowTypeSubscriptionUpdateConfirm)),
			SubscriptionUpdateConfirm: &stripe.BillingPortalSessionFlowDataSubscriptionUpdateConfirmParams{
				Subscription: stripe.String(subID),
				Items: []*stripe.BillingPortalSessionFlowDataSubscriptionUpdateConfirmItemParams{{
					ID:    stripe.String(itemID),
					Price: stripe.String(newPriceID),
				}},
			},
			AfterCompletion: &stripe.BillingPortalSessionFlowDataAfterCompletionParams{
				Type: stripe.String("redirect"),
				Redirect: &stripe.BillingPortalSessionFlowDataAfterCompletionRedirectParams{
					ReturnURL: stripe.String(returnURL),
				},
			},
		},
	}
	ps, err := portalsession.New(params)
	if err != nil {
		return "", err
	}
	return ps.URL, nil
}

// GetPrice fetches a Stripe Price so the UI can show the real amount /
// currency / interval (single source of truth — the displayed price always
// matches what's charged).
func (s *Service) GetPrice(priceID string) (PriceInfo, error) {
	params := &stripe.PriceParams{}
	params.AddExpand("product")
	p, err := price.Get(priceID, params)
	if err != nil {
		return PriceInfo{}, err
	}
	interval := ""
	if p.Recurring != nil {
		interval = string(p.Recurring.Interval)
	}
	info := PriceInfo{
		Amount:   p.UnitAmount,
		Currency: string(p.Currency),
		Interval: interval,
		Active:   p.Active,
	}
	if p.Product != nil {
		info.ProductName = p.Product.Name
		info.Description = p.Product.Description
		info.Metadata = p.Product.Metadata
		for _, f := range p.Product.MarketingFeatures {
			if f != nil && f.Name != "" {
				info.Features = append(info.Features, f.Name)
			}
		}
	}
	return info, nil
}

// GetDefaultPaymentMethod returns the customer's default payment method
// (card brand/last4/expiry, or just the type for Link etc.). Returns
// (nil, nil) when no default payment method is set.
func (s *Service) GetDefaultPaymentMethod(customerID, subID string) (*PaymentMethodInfo, error) {
	var pm *stripe.PaymentMethod
	// Checkout attaches the card to the SUBSCRIPTION's default_payment_method,
	// not necessarily the customer's invoice default — check the subscription
	// first, then fall back to the customer.
	if subID != "" {
		sp := &stripe.SubscriptionParams{}
		sp.AddExpand("default_payment_method")
		if sub, err := subscription.Get(subID, sp); err == nil {
			pm = sub.DefaultPaymentMethod
		}
	}
	if pm == nil {
		params := &stripe.CustomerParams{}
		params.AddExpand("invoice_settings.default_payment_method")
		c, err := customer.Get(customerID, params)
		if err != nil {
			return nil, err
		}
		if c.InvoiceSettings != nil {
			pm = c.InvoiceSettings.DefaultPaymentMethod
		}
	}
	if pm == nil {
		return nil, nil
	}
	info := &PaymentMethodInfo{Type: string(pm.Type)}
	if pm.Card != nil {
		info.Brand = string(pm.Card.Brand)
		if pm.Card.DisplayBrand != "" {
			info.Brand = pm.Card.DisplayBrand
		}
		info.Last4 = pm.Card.Last4
		info.ExpMonth = pm.Card.ExpMonth
		info.ExpYear = pm.Card.ExpYear
	}
	return info, nil
}

// ListInvoices returns the customer's most recent invoices (newest first).
func (s *Service) ListInvoices(customerID string, limit int64) ([]InvoiceInfo, error) {
	params := &stripe.InvoiceListParams{Customer: stripe.String(customerID)}
	params.Limit = stripe.Int64(limit)
	it := invoice.List(params)
	out := make([]InvoiceInfo, 0)
	for it.Next() {
		inv := it.Invoice()
		out = append(out, InvoiceInfo{
			Number:    inv.Number,
			Created:   inv.Created,
			Total:     inv.Total,
			Currency:  string(inv.Currency),
			Status:    string(inv.Status),
			HostedURL: inv.HostedInvoiceURL,
			PDF:       inv.InvoicePDF,
		})
	}
	return out, it.Err()
}

// SwapSubscriptionPrice changes an existing subscription to a new price
// (prorated), instead of creating a second subscription. Used when an
// already-subscribed user picks a different plan.
func (s *Service) SwapSubscriptionPrice(subID, newPriceID string) error {
	sub, err := subscription.Get(subID, nil)
	if err != nil {
		return err
	}
	if sub.Items == nil || len(sub.Items.Data) == 0 {
		return errors.New("subscription has no items")
	}
	_, err = subscription.Update(subID, &stripe.SubscriptionParams{
		Items: []*stripe.SubscriptionItemsParams{{
			ID:    stripe.String(sub.Items.Data[0].ID),
			Price: stripe.String(newPriceID),
		}},
		ProrationBehavior: stripe.String("create_prorations"),
	})
	return err
}

// SubscriptionPriceID returns the price id the subscription is currently on.
func (s *Service) SubscriptionPriceID(subID string) (string, error) {
	sub, err := subscription.Get(subID, nil)
	if err != nil {
		return "", err
	}
	if sub.Items == nil || len(sub.Items.Data) == 0 || sub.Items.Data[0].Price == nil {
		return "", errors.New("subscription has no price")
	}
	return sub.Items.Data[0].Price.ID, nil
}

// SubSnapshot is the reconciler's view of a Stripe subscription: just the
// fields needed to bring the local mirror + plan back in sync. Found is false
// when Stripe reports the subscription no longer exists (resource_missing),
// which the reconciler treats the same as a cancellation.
type SubSnapshot struct {
	ID                 string
	Found              bool
	Status             string
	PriceID            string
	CurrentPeriodStart int64
	CurrentPeriodEnd   int64
	CancelAtPeriodEnd  bool
}

// SubscriptionSnapshot fetches the current state of a subscription from Stripe.
// A resource_missing error is not an error from the reconciler's point of view:
// it returns Found=false so the caller downgrades the user to the default plan.
func (s *Service) SubscriptionSnapshot(subID string) (SubSnapshot, error) {
	sub, err := subscription.Get(subID, nil)
	if err != nil {
		var serr *stripe.Error
		if errors.As(err, &serr) && serr.Code == stripe.ErrorCodeResourceMissing {
			return SubSnapshot{ID: subID, Found: false}, nil
		}
		return SubSnapshot{}, err
	}
	snap := SubSnapshot{
		ID:                sub.ID,
		Found:             true,
		Status:            string(sub.Status),
		CancelAtPeriodEnd: sub.CancelAtPeriodEnd || sub.CancelAt > 0,
	}
	if sub.Items != nil && len(sub.Items.Data) > 0 {
		item := sub.Items.Data[0]
		if item.Price != nil {
			snap.PriceID = item.Price.ID
		}
		// In stripe-go v82 the period moved onto the subscription item.
		snap.CurrentPeriodStart = item.CurrentPeriodStart
		snap.CurrentPeriodEnd = item.CurrentPeriodEnd
	}
	return snap, nil
}

// SetCancelAtPeriodEnd flips a subscription's cancel-at-period-end flag
// (true = cancel at the end of the current period; false = resume).
func (s *Service) SetCancelAtPeriodEnd(subID string, cancel bool) error {
	_, err := subscription.Update(subID, &stripe.SubscriptionParams{
		CancelAtPeriodEnd: stripe.Bool(cancel),
	})
	return err
}

// SetCancelAtPeriodEndUntil flips cancel-at-period-end and returns when the
// subscription now ends (unix seconds), or 0 once it renews again.
func (s *Service) SetCancelAtPeriodEndUntil(subID string, cancel bool) (int64, error) {
	sub, err := subscription.Update(subID, &stripe.SubscriptionParams{
		CancelAtPeriodEnd: stripe.Bool(cancel),
	})
	if err != nil || sub == nil || !cancel {
		return 0, err
	}
	if sub.CancelAt > 0 {
		return sub.CancelAt, nil
	}
	if sub.Items != nil {
		for _, it := range sub.Items.Data {
			if it != nil && it.CurrentPeriodEnd > 0 {
				return it.CurrentPeriodEnd, nil
			}
		}
	}
	return 0, nil
}

// CancelNow cancels a subscription immediately (not at period end). Used on
// account deletion, where "cancel at period end" would outlive the account.
// A subscription that is already gone is treated as success — the goal is only
// to guarantee no further billing.
func (s *Service) CancelNow(subID string) error {
	_, err := subscription.Cancel(subID, nil)
	if err != nil {
		var serr *stripe.Error
		if errors.As(err, &serr) && serr.Code == stripe.ErrorCodeResourceMissing {
			return nil
		}
	}
	return err
}

// StopCharging ends a subscription now and voids its unpaid invoices. A
// past_due subscription set to cancel at period end keeps its open invoice,
// and Stripe keeps retrying the card: a customer who asked to cancel would be
// charged again. Already-gone subscriptions and invoices are not errors.
func (s *Service) StopCharging(subID string) error {
	if err := s.CancelNow(subID); err != nil {
		return err
	}
	return voidOpenInvoices(subID)
}

// Unpaid reports a subscription whose latest charge failed: cancelling it at
// period end would leave Stripe retrying the card.
func Unpaid(status string) bool {
	return status == "past_due" || status == "unpaid" || status == "incomplete"
}

// ending reports a subscription Stripe will never bill again.
func ending(status string) bool {
	return status == "canceled" || status == "incomplete_expired"
}

// voidOpenInvoices voids every unpaid invoice of a subscription: an open
// invoice is what Stripe keeps retrying after a cancellation.
func voidOpenInvoices(subID string) error {
	it := invoice.List(&stripe.InvoiceListParams{Subscription: stripe.String(subID), Status: stripe.String("open")})
	for it.Next() {
		if _, err := invoice.VoidInvoice(it.Invoice().ID, nil); err != nil {
			var serr *stripe.Error
			if errors.As(err, &serr) && serr.Code == stripe.ErrorCodeResourceMissing {
				continue
			}
			return err
		}
	}
	return it.Err()
}

// ScheduleCancel is THE way a customer cancels: after it, Stripe never charges
// the card again. A paid-up subscription runs to the end of the period it was
// paid for (endsAt) and stops; one whose last charge failed stops now
// (stoppedNow). Any unpaid invoice is voided either way.
func (s *Service) ScheduleCancel(subID string) (endsAt int64, stoppedNow bool, err error) {
	sub, err := subscription.Get(subID, nil)
	if err != nil {
		var serr *stripe.Error
		if errors.As(err, &serr) && serr.Code == stripe.ErrorCodeResourceMissing {
			return 0, true, nil
		}
		return 0, false, err
	}
	status := string(sub.Status)
	if ending(status) {
		return 0, true, voidOpenInvoices(subID)
	}
	if Unpaid(status) {
		return 0, true, s.StopCharging(subID)
	}
	endsAt, err = s.SetCancelAtPeriodEndUntil(subID, true)
	if err != nil {
		return 0, false, err
	}
	return endsAt, false, voidOpenInvoices(subID)
}

// StopAllForCustomer stops every subscription of a Stripe customer (plan,
// numbers, products, duplicates) and voids their unpaid invoices.
func (s *Service) StopAllForCustomer(customerID string) (int, error) {
	n := 0
	var errs []error
	it := subscription.List(&stripe.SubscriptionListParams{Customer: stripe.String(customerID), Status: stripe.String("all")})
	for it.Next() {
		sub := it.Subscription()
		if ending(string(sub.Status)) {
			continue
		}
		if err := s.StopCharging(sub.ID); err != nil {
			errs = append(errs, err)
			continue
		}
		n++
	}
	if err := it.Err(); err != nil {
		errs = append(errs, err)
	}
	return n, errors.Join(errs...)
}

// OtherLiveSubscriptions lists a customer's live subscriptions besides keep
// (a second plan subscription would otherwise keep billing after a cancel).
func (s *Service) OtherLiveSubscriptions(customerID, keep string) ([]SubSnapshot, error) {
	var out []SubSnapshot
	it := subscription.List(&stripe.SubscriptionListParams{Customer: stripe.String(customerID), Status: stripe.String("all")})
	for it.Next() {
		sub := it.Subscription()
		if sub.ID == keep || ending(string(sub.Status)) {
			continue
		}
		snap := SubSnapshot{ID: sub.ID, Found: true, Status: string(sub.Status), CancelAtPeriodEnd: sub.CancelAtPeriodEnd || sub.CancelAt > 0}
		if sub.Items != nil && len(sub.Items.Data) > 0 && sub.Items.Data[0].Price != nil {
			snap.PriceID = sub.Items.Data[0].Price.ID
		}
		out = append(out, snap)
	}
	return out, it.Err()
}

// SweepCanceledUnpaid finds, across the whole Stripe account, every
// subscription the customer asked to cancel whose charge failed, and stops
// it: whatever path the cancellation took (our app, the customer portal, a
// phone number, a product), Stripe must not retry the card.
func (s *Service) SweepCanceledUnpaid() (int, error) {
	n := 0
	var errs []error
	for _, status := range []string{"past_due", "unpaid"} {
		it := subscription.List(&stripe.SubscriptionListParams{Status: stripe.String(status)})
		for it.Next() {
			sub := it.Subscription()
			if !sub.CancelAtPeriodEnd && sub.CancelAt == 0 {
				continue
			}
			if err := s.StopCharging(sub.ID); err != nil {
				errs = append(errs, err)
				continue
			}
			n++
		}
		if err := it.Err(); err != nil {
			errs = append(errs, err)
		}
	}
	return n, errors.Join(errs...)
}

// ConstructEvent verifies the Stripe-Signature header and returns the
// parsed event. The caller passes the RAW request body (no JSON decode
// before this, or the signature check fails).
func (s *Service) ConstructEvent(payload []byte, sigHeader string) (stripe.Event, error) {
	// IgnoreAPIVersionMismatch: the account's webhook API version may differ
	// from the one stripe-go was built against. We deserialize the event
	// payload ourselves (into our own minimal structs from event.Data.Raw),
	// so stripe-go's object-deserialization caveat doesn't apply — we only
	// need the signature + timestamp checked. Tolerance stays at the default.
	return webhook.ConstructEventWithOptions(payload, sigHeader, s.webhookSecret, webhook.ConstructEventOptions{
		IgnoreAPIVersionMismatch: true,
	})
}
