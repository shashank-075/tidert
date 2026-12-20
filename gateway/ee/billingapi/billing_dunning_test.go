package billingapi

import "testing"

// Pins exactly which subscription statuses drop the account to the free plan.
// past_due is not terminal: the subscription survives while Stripe retries
// (the paid plan is revoked separately, see applySubscription);
// unpaid/canceled/incomplete_expired must (a failed renewal can never keep a
// paid plan active for free, whatever Stripe's dunning config chooses).
func TestIsTerminalStatus(t *testing.T) {
	terminal := []string{"canceled", "unpaid", "incomplete_expired"}
	keep := []string{"active", "trialing", "past_due", "paused", "incomplete", ""}

	for _, s := range terminal {
		if !isTerminalStatus(s) {
			t.Errorf("%q must be terminal (downgrade to free)", s)
		}
	}
	for _, s := range keep {
		if isTerminalStatus(s) {
			t.Errorf("%q must NOT be terminal (keep current plan)", s)
		}
	}
}
