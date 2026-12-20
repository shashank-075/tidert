package billing

import (
	"context"
	"errors"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/ee/billingdb"
	"github.com/tidert/tidert/gateway/internal/db"
)

type ClosedBilling struct {
	Plan bool `json:"plan"`
}

func CloseAccountBilling(ctx context.Context, pool *db.Pool, svc *Service, userID string) (ClosedBilling, error) {
	var out ClosedBilling
	var errs []error
	cust, err := billingdb.New(pool).GetStripeCustomerByUser(ctx, userID)
	if err != nil {
		return out, err
	}
	if cust != nil && cust.SubscriptionID != "" && cust.Status != "canceled" && cust.Status != "incomplete_expired" {
		if err := cancelSubscription(svc, cust.SubscriptionID); err != nil {
			errs = append(errs, err)
		} else {
			_ = billingdb.New(pool).SetStripeSubscriptionStatus(ctx, cust.CustomerID, "canceled")
			out.Plan = true
		}
	}
	// Whatever else the customer has on Stripe (products, a duplicate plan
	// subscription) stops too: a deleted account is never billed again.
	if cust != nil && cust.CustomerID != "" && svc != nil && svc.Enabled() {
		if _, err := svc.StopAllForCustomer(cust.CustomerID); err != nil {
			errs = append(errs, err)
		}
	}
	return out, errors.Join(errs...)
}

func cancelSubscription(svc *Service, subID string) error {
	if svc == nil || !svc.Enabled() {
		return nil
	}
	return svc.StopCharging(subID)
}

func (rc *Reconciler) CancelOrphans(ctx context.Context) {
	orphans, err := billingdb.New(rc.DB).OrphanSubscriptions(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("billing: listing subscriptions of deleted accounts failed")
		return
	}
	for _, o := range orphans {
		if err := cancelSubscription(rc.Stripe, o.SubscriptionID); err != nil {
			log.Warn().Err(err).Str("user", o.UserID).Str("sub", o.SubscriptionID).Str("kind", o.Kind).Msg("billing: canceling the subscription of a deleted account failed, retrying next pass")
			continue
		}
		_ = billingdb.New(rc.DB).SetStripeSubscriptionStatus(ctx, o.CustomerID, "canceled")
		log.Info().Str("user", o.UserID).Str("sub", o.SubscriptionID).Str("kind", o.Kind).Msg("billing: subscription of a deleted account canceled")
	}
}
