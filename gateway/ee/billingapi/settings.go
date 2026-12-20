package billingapi

import (
	"os"
	"strconv"
	"time"
)

// settings are billing's own environment variables. The core gateway does not
// read them.
type settings struct {
	stripeSecretKey     string
	stripeWebhookSecret string
	products            string
	reconcileInterval   time.Duration
}

func loadSettings() settings {
	s := settings{
		stripeSecretKey:     os.Getenv("TIDE_GATEWAY_STRIPE_SECRET_KEY"),
		stripeWebhookSecret: os.Getenv("TIDE_GATEWAY_STRIPE_WEBHOOK_SECRET"),
		products:            os.Getenv("TIDE_GATEWAY_PRODUCTS"),
		reconcileInterval:   900 * time.Second,
	}
	if v := os.Getenv("TIDE_GATEWAY_STRIPE_RECONCILE_S"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			s.reconcileInterval = time.Duration(n) * time.Second
		}
	}
	return s
}
