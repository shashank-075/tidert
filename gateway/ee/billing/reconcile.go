package billing

// The reconciler is the safety net behind the Stripe webhook. Webhooks are the
// primary, real-time path (subscription created/updated/deleted, invoice paid),
// but they can be missed: an endpoint outage, a signing-secret rotation, a
// deploy gap, or simply local dev without `stripe listen`. Left uncorrected, a
// missed event desyncs the user — e.g. they upgraded on Stripe but the gateway
// still enforces the old plan's quota.
//
// This loop polls Stripe for every subscribed customer and brings the local
// plan + billing mirror back in line with Stripe's authoritative state. It is
// idempotent and only mutates a user's plan when it actually differs, so a
// timer-driven pass never clears a legitimate quota block on an unchanged plan.

import (
	"context"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/ee/billingdb"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/quota"
)

// Reconciler re-syncs local billing state against Stripe on a timer.
type Reconciler struct {
	DB       *db.Pool
	Stripe   *Service
	Plans    *quota.Registry
	Quota    *quota.Engine
	Interval time.Duration
}

// ReconcileStats summarizes one pass for logging.
type ReconcileStats struct {
	Checked       int
	PlanChanged   int
	Reverted      int
	MirrorUpdated int
	CycleReset    int
	Errors        int
}

// NewReconciler builds a reconciler. interval <= 0 disables it (Run returns).
func NewReconciler(pool *db.Pool, svc *Service, plans *quota.Registry, eng *quota.Engine, interval time.Duration) *Reconciler {
	return &Reconciler{DB: pool, Stripe: svc, Plans: plans, Quota: eng, Interval: interval}
}

// Run blocks until ctx is canceled, reconciling on a ticker. It runs one pass
// shortly after start so a gateway that booted into a missed-event window
// converges quickly, then every Interval.
func (rc *Reconciler) Run(ctx context.Context) {
	if rc == nil || rc.Stripe == nil || !rc.Stripe.Enabled() || rc.Interval <= 0 {
		log.Info().Msg("billing: reconciler disabled")
		return
	}
	log.Info().Dur("interval", rc.Interval).Msg("billing: reconciler started")

	// Small initial delay so boot isn't slammed with Stripe calls.
	select {
	case <-ctx.Done():
		return
	case <-time.After(30 * time.Second):
	}
	rc.pass(ctx)

	t := time.NewTicker(rc.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			rc.pass(ctx)
		}
	}
}

func (rc *Reconciler) pass(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	rc.CancelOrphans(cctx)
	// Backstop for every product: nobody who cancelled is ever retried.
	if n, err := rc.Stripe.SweepCanceledUnpaid(); err != nil {
		log.Warn().Err(err).Msg("billing: sweep of cancelled unpaid subscriptions failed")
	} else if n > 0 {
		log.Info().Int("stopped", n).Msg("billing: cancelled unpaid subscriptions stopped")
	}
	st, err := rc.ReconcileOnce(cctx)
	if err != nil {
		log.Warn().Err(err).Msg("billing: reconcile pass failed")
		return
	}
	// Quiet when nothing drifted; speak up when we corrected something.
	if st.PlanChanged > 0 || st.Reverted > 0 || st.MirrorUpdated > 0 || st.CycleReset > 0 || st.Errors > 0 {
		log.Info().
			Int("checked", st.Checked).
			Int("plan_changed", st.PlanChanged).
			Int("reverted", st.Reverted).
			Int("mirror", st.MirrorUpdated).
			Int("cycle_reset", st.CycleReset).
			Int("errors", st.Errors).
			Msg("billing: reconcile pass")
	}
}

// ReconcileOnce walks every subscribed customer once. Per-customer failures are
// logged and counted, not fatal — one bad subscription never blocks the rest.
func (rc *Reconciler) ReconcileOnce(ctx context.Context) (ReconcileStats, error) {
	var st ReconcileStats
	if rc.Stripe == nil || !rc.Stripe.Enabled() {
		return st, nil
	}
	custs, err := billingdb.New(rc.DB).ListSubscribedCustomers(ctx)
	if err != nil {
		return st, err
	}
	ids := make([]string, 0, len(custs))
	for _, c := range custs {
		ids = append(ids, c.UserID)
	}
	alive, err := billingdb.New(rc.DB).ExistingUserIDs(ctx, ids)
	if err != nil {
		return st, err
	}
	defID, _ := billingdb.New(rc.DB).DefaultPlanID(ctx)
	for _, c := range custs {
		if !alive[c.UserID] {
			continue
		}
		select {
		case <-ctx.Done():
			return st, ctx.Err()
		default:
		}
		st.Checked++
		action, err := rc.reconcileCustomer(ctx, c, defID)
		if err != nil {
			st.Errors++
			log.Warn().Err(err).Str("user", c.UserID).Str("sub", c.SubscriptionID).
				Msg("billing: reconcile customer failed")
			continue
		}
		switch action {
		case "plan_changed":
			st.PlanChanged++
		case "reverted":
			st.Reverted++
		case "mirror":
			st.MirrorUpdated++
		case "cycle_reset":
			st.CycleReset++
		}
	}
	return st, nil
}

// reconcileCustomer brings one customer in line with Stripe. Returns the action
// taken ("plan_changed" | "reverted" | "mirror" | "") for stats.
func (rc *Reconciler) reconcileCustomer(ctx context.Context, c billingdb.StripeCustomer, defID string) (string, error) {
	snap, err := rc.Stripe.SubscriptionSnapshot(c.SubscriptionID)
	if err != nil {
		return "", err // transient Stripe/network error — retry next pass
	}

	// Gone or terminally inactive → downgrade to the default plan + clear the
	// mirror (mirrors revertSubscription in the webhook path). "unpaid" is
	// included so a failed renewal never leaves a paid plan active for free,
	// even if the webhook was missed — a later payment flips the sub back to
	// active and the live branch below re-grants the paid plan.
	// The customer asked to cancel but the last charge failed: Stripe would
	// keep retrying the card until period end. Stop it now (catches anyone
	// left in that state before this rule existed, and missed webhooks).
	if snap.Found && snap.CancelAtPeriodEnd && Unpaid(snap.Status) {
		if err := rc.Stripe.StopCharging(c.SubscriptionID); err != nil {
			return "", err
		}
		snap.Status = "canceled"
	}
	canceled := !snap.Found || snap.Status == "canceled" ||
		snap.Status == "incomplete_expired" || snap.Status == "unpaid"
	if canceled {
		reverted := false
		cur, _ := billingdb.New(rc.DB).UserPlanID(ctx, c.UserID)
		if defID != "" && cur != defID {
			if e := quota.AssignUserPlan(ctx, rc.DB, rc.Plans, rc.Quota, c.UserID, defID, nil, "stripe", "stripe", "reconcile:canceled"); e != nil {
				return "", e
			}
			reverted = true
		}
		if c.Status != "canceled" {
			if e := billingdb.New(rc.DB).UpsertStripeSubscription(ctx, billingdb.StripeCustomer{
				UserID:     c.UserID,
				CustomerID: c.CustomerID,
				Status:     "canceled",
			}); e != nil {
				return "", e
			}
		}
		if reverted {
			return "reverted", nil
		}
		return "", nil
	}

	// A failed charge: no paid plan until Stripe collects (a later payment
	// flips the subscription to active and the plan sync below restores it).
	if snap.Status == "past_due" && defID != "" {
		if cur, _ := billingdb.New(rc.DB).UserPlanID(ctx, c.UserID); cur != defID {
			if e := quota.AssignUserPlan(ctx, rc.DB, rc.Plans, rc.Quota, c.UserID, defID, nil, "stripe", "stripe", "reconcile:past_due"); e != nil {
				return "", e
			}
		}
	}

	// Refresh the local mirror when status / period end / cancel flag drifted.
	var pe *time.Time
	if snap.CurrentPeriodEnd > 0 {
		t := time.Unix(snap.CurrentPeriodEnd, 0).UTC()
		pe = &t
	}
	mirrorDrift := c.Status != snap.Status ||
		c.CancelAtPeriodEnd != snap.CancelAtPeriodEnd ||
		!sameInstant(c.CurrentPeriodEnd, pe)
	if mirrorDrift {
		if e := billingdb.New(rc.DB).UpsertStripeSubscription(ctx, billingdb.StripeCustomer{
			UserID:            c.UserID,
			CustomerID:        c.CustomerID,
			SubscriptionID:    snap.ID,
			Status:            snap.Status,
			CurrentPeriodEnd:  pe,
			CancelAtPeriodEnd: snap.CancelAtPeriodEnd,
		}); e != nil {
			return "", e
		}
	}

	// Plan sync: only for a live subscription on a mapped price, and only when
	// the plan actually differs (a missed upgrade/downgrade webhook). Changing
	// the plan starts a fresh usage period so a user who upgraded while capped
	// is unblocked immediately — exactly like the webhook path.
	live := snap.Status == "active" || snap.Status == "trialing"
	if live && snap.PriceID != "" {
		planID, _, found, e := billingdb.New(rc.DB).PlanForStripePrice(ctx, snap.PriceID)
		if e != nil {
			return "", e
		}
		if found {
			cur, _ := billingdb.New(rc.DB).UserPlanID(ctx, c.UserID)
			if cur != planID {
				if e := quota.ResetUserQuota(ctx, rc.DB, rc.Quota, c.UserID); e != nil {
					return "", e
				}
				if e := quota.AssignUserPlan(ctx, rc.DB, rc.Plans, rc.Quota, c.UserID, planID, nil, "stripe", "stripe", "reconcile:plan_sync"); e != nil {
					return "", e
				}
				rc.stampCycle(ctx, c.UserID, snap.CurrentPeriodStart)
				return "plan_changed", nil
			}

			// Safety net for a missed invoice.paid webhook: reset per_cycle
			// when Stripe rolled into a new period we haven't reset yet.
			if did, e := rc.reconcileCycle(ctx, c, snap.CurrentPeriodStart); e != nil {
				return "", e
			} else if did {
				return "cycle_reset", nil
			}
		}
	}

	if mirrorDrift {
		return "mirror", nil
	}
	return "", nil
}

// reconcileCycle resets per_cycle iff the subscription rolled into a new
// period not yet reset. First observation backfills the marker without
// resetting, so a deploy never mass-resets mid-cycle subscribers.
func (rc *Reconciler) reconcileCycle(ctx context.Context, c billingdb.StripeCustomer, periodStart int64) (bool, error) {
	switch cycleAction(periodStart, c.CycleResetAt) {
	case cycleBackfill:
		return false, billingdb.New(rc.DB).StampCycleReset(ctx, c.UserID, time.Unix(periodStart, 0).UTC())
	case cycleReset:
		start := time.Unix(periodStart, 0).UTC()
		if e := quota.ResetUserCycle(ctx, rc.DB, rc.Quota, c.UserID); e != nil {
			return false, e
		}
		if e := billingdb.New(rc.DB).StampCycleReset(ctx, c.UserID, start); e != nil {
			return false, e
		}
		return true, nil
	default:
		return false, nil
	}
}

type cycleDecision int

const (
	cycleSkip cycleDecision = iota
	cycleBackfill
	cycleReset
)

// cycleAction is the pure rollover decision, split out for unit testing.
func cycleAction(periodStart int64, marker *time.Time) cycleDecision {
	if periodStart <= 0 {
		return cycleSkip
	}
	if marker == nil {
		return cycleBackfill
	}
	if time.Unix(periodStart, 0).UTC().After(*marker) {
		return cycleReset
	}
	return cycleSkip
}

// stampCycle records the reset marker best-effort (a failure only risks one
// redundant reset next pass, so it must not fail the plan change).
func (rc *Reconciler) stampCycle(ctx context.Context, userID string, periodStart int64) {
	if periodStart <= 0 {
		return
	}
	if e := billingdb.New(rc.DB).StampCycleReset(ctx, userID, time.Unix(periodStart, 0).UTC()); e != nil {
		log.Warn().Err(e).Str("user", userID).Msg("billing: stamp cycle marker failed")
	}
}

// sameInstant compares the stored period end to the fresh one at second
// precision (Stripe timestamps are whole seconds; the DB keeps sub-second).
func sameInstant(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Unix() == b.Unix()
}
