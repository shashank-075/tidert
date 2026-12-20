package app

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/tidert/tidert/gateway/internal/config"
)

func (g *gateway) chargeOf(user string) (billed, upstream float64) {
	g.t.Helper()
	eventually(g.t, "usage row of "+user, func() bool {
		return g.pool.QueryRow(context.Background(), `SELECT total_cost_usd, upstream_cost_usd FROM gateway_usage_events WHERE user_id = $1`, user).Scan(&billed, &upstream) == nil
	})
	return
}

func (g *gateway) spent() float64 {
	g.t.Helper()
	var s struct {
		Spent float64 `json:"spent_usd"`
	}
	_, out := g.do("GET", "/admin/cost-cap", nil, g.adminAuth...)
	_ = json.Unmarshal(out, &s)
	return s.Spent
}

func TestPricing_AnUnknownCostSourceIsRefused(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	if code, _ := g.do("PATCH", "/admin/models/m1", map[string]any{"pricing_source": "guess"}, g.adminAuth...); code != 400 {
		t.Fatalf("accepted: %d", code)
	}
	if code, out := g.do("PATCH", "/admin/models/m1", map[string]any{"pricing_source": "price_list", "markup_percent": nil}, g.adminAuth...); code != 200 {
		t.Fatalf("a model without a margin is saved in every edition: %d %s", code, out)
	}
}
