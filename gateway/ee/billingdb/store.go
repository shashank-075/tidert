// Package billingdb reads and writes what billing keeps in the gateway's
// database: Stripe customers and subscriptions, processed Stripe events and
// the Stripe price to plan map. The tables themselves are created by the
// core's migrations, so a database keeps one schema whichever edition runs on
// it.
package billingdb

import "github.com/tidert/tidert/gateway/internal/db"

// Store is the gateway's database seen by billing.
type Store struct{ *db.Pool }

// New wraps the gateway's database.
func New(p *db.Pool) Store { return Store{Pool: p} }
