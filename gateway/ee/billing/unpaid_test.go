package billing

import "testing"

func TestUnpaid(t *testing.T) {
	for _, s := range []string{"past_due", "unpaid", "incomplete"} {
		if !Unpaid(s) {
			t.Errorf("%s: a failed charge Stripe would retry", s)
		}
	}
	for _, s := range []string{"active", "trialing", "canceled", "incomplete_expired", ""} {
		if Unpaid(s) {
			t.Errorf("%s: nothing left to retry", s)
		}
	}
}

func TestEnding(t *testing.T) {
	for _, s := range []string{"canceled", "incomplete_expired"} {
		if !ending(s) {
			t.Errorf("%s is never billed again", s)
		}
	}
	for _, s := range []string{"active", "trialing", "past_due", "unpaid", "incomplete", "paused"} {
		if ending(s) {
			t.Errorf("%s may still be billed: it must be stopped on cancel", s)
		}
	}
}
