package billingdb

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// StripeCustomer is the billing-side mirror of a user (gateway_stripe_customers).
// The plan itself lives in gateway_user_plans; this row backs the dashboard
// and the customer-portal link.
type StripeCustomer struct {
	UserID            string
	CustomerID        string
	SubscriptionID    string
	Status            string
	CurrentPeriodEnd  *time.Time
	CancelAtPeriodEnd bool
	// CycleResetAt is the period_start whose per_cycle quota was last reset
	// (nil = never). Written only via StampCycleReset so mirror upserts
	// never clobber it.
	CycleResetAt *time.Time
}

// StripePriceMapEntry maps a Stripe Price to a gateway plan + interval.
type StripePriceMapEntry struct {
	StripePriceID string `json:"stripe_price_id"`
	PlanID        string `json:"plan_id"`
	Interval      string `json:"interval"`
}

// BillingPlanOption is one purchasable option surfaced to the UI: a Stripe
// price tied to a (named) gateway plan + interval. UnitAmount / Currency are
// filled from Stripe at request time (0 / "" when Stripe is unconfigured or
// the price could not be fetched — the UI falls back to its own copy).
type BillingPlanOption struct {
	PriceID    string `json:"price_id"`
	PlanID     string `json:"plan_id"`
	PlanName   string `json:"plan_name"`
	Interval   string `json:"interval"`
	UnitAmount int64  `json:"unit_amount"`
	Currency   string `json:"currency"`
	// Filled from the expanded Stripe Product (empty when Stripe is
	// unconfigured — the UI falls back to its own copy).
	ProductName string            `json:"product_name"`
	Description string            `json:"description"`
	Features    []string          `json:"features"`
	Metadata    map[string]string `json:"metadata"`
}

// GetStripeCustomerByUser returns the billing row for a user, or (nil, nil)
// when the user has never started a checkout.
func (p Store) GetStripeCustomerByUser(ctx context.Context, userID string) (*StripeCustomer, error) {
	var c StripeCustomer
	c.UserID = userID
	err := p.QueryRow(ctx, `
		SELECT stripe_customer_id, COALESCE(stripe_subscription_id, ''),
		       COALESCE(subscription_status, ''), current_period_end, cancel_at_period_end
		FROM gateway_stripe_customers WHERE user_id = $1
	`, userID).Scan(&c.CustomerID, &c.SubscriptionID, &c.Status, &c.CurrentPeriodEnd, &c.CancelAtPeriodEnd)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &c, nil
}

// UserIDForStripeCustomer reverse-resolves a Stripe customer id to a user
// id. Returns "" (no error) when unknown — webhook events we created carry
// user_id in metadata, so this is the defensive fallback path.
func (p Store) UserIDForStripeCustomer(ctx context.Context, customerID string) (string, error) {
	var userID string
	err := p.QueryRow(ctx, `
		SELECT user_id FROM gateway_stripe_customers WHERE stripe_customer_id = $1
	`, customerID).Scan(&userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	return userID, nil
}

// LinkStripeCustomer records the user <-> customer mapping (called when a
// checkout session completes). It never clobbers the subscription columns.
func (p Store) LinkStripeCustomer(ctx context.Context, userID, customerID string) error {
	_, err := p.Exec(ctx, `
		INSERT INTO gateway_stripe_customers (user_id, stripe_customer_id, created_at, updated_at)
		VALUES ($1, $2, NOW(), NOW())
		ON CONFLICT (user_id) DO UPDATE
		SET stripe_customer_id = EXCLUDED.stripe_customer_id,
		    updated_at = NOW()
	`, userID, customerID)
	return err
}

// UpsertStripeSubscription writes the full subscription state from a
// customer.subscription.* webhook event.
func (p Store) UpsertStripeSubscription(ctx context.Context, c StripeCustomer) error {
	_, err := p.Exec(ctx, `
		INSERT INTO gateway_stripe_customers
			(user_id, stripe_customer_id, stripe_subscription_id, subscription_status,
			 current_period_end, cancel_at_period_end, created_at, updated_at)
		VALUES ($1, $2, NULLIF($3,''), NULLIF($4,''), $5, $6, NOW(), NOW())
		ON CONFLICT (user_id) DO UPDATE
		SET stripe_customer_id     = EXCLUDED.stripe_customer_id,
		    stripe_subscription_id = EXCLUDED.stripe_subscription_id,
		    subscription_status    = EXCLUDED.subscription_status,
		    current_period_end     = EXCLUDED.current_period_end,
		    cancel_at_period_end   = EXCLUDED.cancel_at_period_end,
		    updated_at             = NOW()
	`, c.UserID, c.CustomerID, c.SubscriptionID, c.Status, c.CurrentPeriodEnd, c.CancelAtPeriodEnd)
	return err
}

// SetStripeSubscriptionStatus updates only the status for a user (used by
// invoice.payment_failed -> past_due without touching the plan).
func (p Store) SetStripeSubscriptionStatus(ctx context.Context, customerID, status string) error {
	_, err := p.Exec(ctx, `
		UPDATE gateway_stripe_customers
		SET subscription_status = $2, updated_at = NOW()
		WHERE stripe_customer_id = $1
	`, customerID, status)
	return err
}

// StripeEventSeen reports whether a webhook event id was already processed
// (idempotency guard against Stripe's at-least-once delivery).
func (p Store) StripeEventSeen(ctx context.Context, eventID string) (bool, error) {
	var exists bool
	err := p.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM gateway_stripe_events WHERE event_id = $1)`,
		eventID).Scan(&exists)
	return exists, err
}

// MarkStripeEvent records a processed webhook event id.
func (p Store) MarkStripeEvent(ctx context.Context, eventID, eventType string) error {
	_, err := p.Exec(ctx, `
		INSERT INTO gateway_stripe_events (event_id, event_type)
		VALUES ($1, $2) ON CONFLICT (event_id) DO NOTHING
	`, eventID, eventType)
	return err
}

// ListSubscribedCustomers returns every billing row that carries a Stripe
// subscription id — the working set the reconciler walks to re-sync plans and
// the local mirror against Stripe's authoritative state.
func (p Store) ListSubscribedCustomers(ctx context.Context) ([]StripeCustomer, error) {
	rows, err := p.Query(ctx, `
		SELECT user_id, stripe_customer_id, stripe_subscription_id,
		       COALESCE(subscription_status, ''), current_period_end, cancel_at_period_end,
		       cycle_reset_at
		FROM gateway_stripe_customers
		WHERE stripe_subscription_id IS NOT NULL AND stripe_subscription_id <> ''
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StripeCustomer
	for rows.Next() {
		var c StripeCustomer
		if err := rows.Scan(&c.UserID, &c.CustomerID, &c.SubscriptionID,
			&c.Status, &c.CurrentPeriodEnd, &c.CancelAtPeriodEnd, &c.CycleResetAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// StampCycleReset records the period_start whose per_cycle quota was just
// reset. Separate from UpsertStripeSubscription so mirror upserts can't
// clobber it.
func (p Store) StampCycleReset(ctx context.Context, userID string, periodStart time.Time) error {
	_, err := p.Exec(ctx, `
		UPDATE gateway_stripe_customers
		SET cycle_reset_at = $2, updated_at = NOW()
		WHERE user_id = $1
	`, userID, periodStart.UTC())
	return err
}

// UserPlanID returns the user's currently assigned plan id, or "" if none.
func (p Store) UserPlanID(ctx context.Context, userID string) (string, error) {
	var id string
	err := p.QueryRow(ctx, `SELECT plan_id FROM gateway_user_plans WHERE user_id=$1`, userID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// SetCancelAtPeriodEnd mirrors the cancel-at-period-end flag locally so the
// UI reflects a cancel/resume immediately (the webhook is authoritative).
func (p Store) SetCancelAtPeriodEnd(ctx context.Context, customerID string, cancel bool) error {
	_, err := p.Exec(ctx, `
		UPDATE gateway_stripe_customers
		SET cancel_at_period_end = $2, updated_at = NOW()
		WHERE stripe_customer_id = $1
	`, customerID, cancel)
	return err
}

// PlanForStripePrice resolves a Stripe price id to a gateway plan + interval.
// found=false (no error) when the price is not mapped yet.
func (p Store) PlanForStripePrice(ctx context.Context, priceID string) (planID, interval string, found bool, err error) {
	err = p.QueryRow(ctx, `
		SELECT plan_id, interval FROM gateway_stripe_price_map WHERE stripe_price_id = $1
	`, priceID).Scan(&planID, &interval)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	return planID, interval, true, nil
}

// UpsertStripePriceMap seeds / updates a price -> plan mapping. The FK to
// gateway_plans rejects an unknown plan_id at the DB layer.
func (p Store) UpsertStripePriceMap(ctx context.Context, priceID, planID, interval string) error {
	_, err := p.Exec(ctx, `
		INSERT INTO gateway_stripe_price_map (stripe_price_id, plan_id, interval, created_at)
		VALUES ($1, $2, $3, NOW())
		ON CONFLICT (stripe_price_id) DO UPDATE
		SET plan_id = EXCLUDED.plan_id, interval = EXCLUDED.interval
	`, priceID, planID, interval)
	return err
}

// ListStripePriceMap returns every configured price mapping.
func (p Store) ListStripePriceMap(ctx context.Context) ([]StripePriceMapEntry, error) {
	rows, err := p.Query(ctx, `
		SELECT stripe_price_id, plan_id, interval
		FROM gateway_stripe_price_map ORDER BY plan_id, interval
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]StripePriceMapEntry, 0)
	for rows.Next() {
		var e StripePriceMapEntry
		if err := rows.Scan(&e.StripePriceID, &e.PlanID, &e.Interval); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListBillingPlanOptions returns the purchasable options (price-map joined
// with the non-archived plans) for the UI's upgrade screen.
func (p Store) ListBillingPlanOptions(ctx context.Context) ([]BillingPlanOption, error) {
	rows, err := p.Query(ctx, `
		SELECT m.stripe_price_id, m.plan_id, p.name, m.interval
		FROM gateway_stripe_price_map m
		JOIN gateway_plans p ON p.id = m.plan_id
		WHERE p.archived_at IS NULL
		ORDER BY p.name, m.interval
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BillingPlanOption, 0)
	for rows.Next() {
		var o BillingPlanOption
		if err := rows.Scan(&o.PriceID, &o.PlanID, &o.PlanName, &o.Interval); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// DefaultPlanID returns the id of the plan flagged is_default (the free
// tier a user falls back to when their subscription is canceled). Returns
// "" (no error) when no default plan is configured.
func (p Store) DefaultPlanID(ctx context.Context) (string, error) {
	var id string
	err := p.QueryRow(ctx, `
		SELECT id FROM gateway_plans
		WHERE is_default = true AND archived_at IS NULL
		ORDER BY created_at LIMIT 1
	`).Scan(&id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	return id, nil
}

// PlanExists reports whether a plan id exists (used to validate price-map seeds).
func (p Store) PlanExists(ctx context.Context, planID string) (bool, error) {
	var exists bool
	err := p.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_plans WHERE id = $1)`, planID).Scan(&exists)
	return exists, err
}
