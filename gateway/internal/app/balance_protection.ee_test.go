package app

import (
	"testing"

	"github.com/tidert/tidert/gateway/internal/config"
)

func TestBalances_NoBurstSpendsMoreThanTheProductCreditsLeft(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		t.Setenv("TIDE_GATEWAY_PRODUCTS", `[{"id":"shop","apps":["shop-app"],"trial_days":3,"trial_tier":"try","credits_per_usd":1000,"tiers":[{"id":"try","credits":100}]}]`)
	})
	g.routeAs(up, "m1", "up-model", id.token(t, "admin-1", "roles", []string{"admin"}))
	burst(t, g, up, append(bearer(id.token(t, "dora")), "X-Runtime-App-Id", "shop-app"))
}
