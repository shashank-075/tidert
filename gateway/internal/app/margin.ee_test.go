package app

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/config"
	"github.com/tidert/tidert/gateway/internal/models"
)

func TestMargin_TheDeveloperSetsWhereTheCostComesFromAndTheirMargin(t *testing.T) {
	const reported = 0.004321
	list := (1000*2.50 + 100*10.00) / 1e6
	cases := []struct {
		name           string
		model          map[string]any
		defaultMarkup  any
		billed, upstrm float64
	}{
		{"no margin", nil, nil, reported, reported},
		{"model margin", map[string]any{"markup_percent": 20}, nil, reported * 1.2, reported},
		{"default margin", nil, 10, reported * 1.1, reported},
		{"model margin beats default", map[string]any{"markup_percent": 0}, 10, reported, reported},
		{"own prices", map[string]any{"pricing_source": "price_list", "markup_percent": 50}, nil, list * 1.5, reported},
		{"discount", map[string]any{"markup_percent": -25}, nil, reported * 0.75, reported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := newIssuer(t)
			up := newUpstream(t)
			g := newGateway(t, func(c *config.Config) { id.trust(c) })
			g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
			g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
			if tc.model != nil {
				if code, out := g.do("PATCH", "/admin/models/m1", tc.model, g.adminAuth...); code != 200 {
					t.Fatalf("patch model: %d %s", code, out)
				}
			}
			if tc.defaultMarkup != nil {
				if code, out := g.do("PUT", "/admin/settings/runtime", map[string]any{"key": "default_markup_percent", "value": tc.defaultMarkup}, g.adminAuth...); code != 200 {
					t.Fatalf("default margin: %d %s", code, out)
				}
				defer g.do("PUT", "/admin/settings/runtime", map[string]any{"key": "default_markup_percent", "value": 0}, g.adminAuth...)
			}
			up.reply = usageCostReply(false, reported)
			if code, out := g.do("POST", "/v1/chat/completions", chatOf("hello"), bearer(id.token(t, "buyer"))...); code != 200 {
				t.Fatalf("%d %s", code, out)
			}
			billed, upstream := g.chargeOf("buyer")
			if math.Abs(billed-tc.billed) > 1e-12 || math.Abs(upstream-tc.upstrm) > 1e-12 {
				t.Fatalf("billed %.9f upstream %.9f, want %.9f and %.9f", billed, upstream, tc.billed, tc.upstrm)
			}
			if s := g.spent(); math.Abs(s-tc.upstrm) > 1e-12 {
				t.Fatalf("the spend cap counts the provider cost %.9f, got %.9f", tc.upstrm, s)
			}
		})
	}
}

func TestMargin_ImpossibleSettingsAreRefused(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	for _, body := range []map[string]any{{"markup_percent": -150}, {"markup_percent": 5000}, {"pricing_source": "guess"}, {"markup_percent": "a lot"}} {
		if code, _ := g.do("PATCH", "/admin/models/m1", body, g.adminAuth...); code != 400 {
			t.Errorf("%v accepted: %d", body, code)
		}
	}
	for _, v := range []any{-101, "x", 2000} {
		if code, _ := g.do("PUT", "/admin/settings/runtime", map[string]any{"key": "default_markup_percent", "value": v}, g.adminAuth...); code != 400 {
			t.Errorf("default margin %v accepted: %d", v, code)
		}
	}
}

func TestMargin_TheModelListShowsEachModelsPricing(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	g.do("PATCH", "/admin/models/m1", map[string]any{"pricing_source": "price_list", "markup_percent": 15}, g.adminAuth...)
	_, out := g.do("GET", "/admin/models", nil, g.adminAuth...)
	var list struct {
		Rows []struct {
			Alias         string   `json:"alias"`
			PricingSource string   `json:"pricing_source"`
			MarkupPercent *float64 `json:"markup_percent"`
		} `json:"rows"`
	}
	_ = json.Unmarshal(out, &list)
	if len(list.Rows) != 1 || list.Rows[0].PricingSource != "price_list" || list.Rows[0].MarkupPercent == nil || *list.Rows[0].MarkupPercent != 15 {
		t.Fatalf("%s", out)
	}
}

func TestMargin_TheSummaryShowsWhatWasBilledPaidAndEarned(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.routePriced(up, "m1", "gpt-4o", "openai_compat", gpt4o)
	g.do("PATCH", "/admin/models/m1", map[string]any{"markup_percent": 25}, g.adminAuth...)
	up.reply = usageCostReply(false, 0.004)
	for i := 0; i < 3; i++ {
		g.do("POST", "/v1/chat/completions", chatOf("q"), bearer(id.token(t, "c1"))...)
	}
	var s struct {
		ActiveUsers int `json:"active_users"`
		Totals      struct {
			Requests float64 `json:"requests"`
			Tokens   float64 `json:"tokens_total"`
			Cost     float64 `json:"cost_usd"`
			Billed   float64 `json:"billed_usd"`
			Upstream float64 `json:"upstream_cost_usd"`
			Margin   float64 `json:"margin_usd"`
		} `json:"totals"`
	}
	eventually(t, "three billed calls", func() bool {
		_, out := g.do("GET", "/admin/usage/summary", nil, g.adminAuth...)
		_ = json.Unmarshal(out, &s)
		return math.Abs(s.Totals.Upstream-0.012) < 1e-9
	})
	if math.Abs(s.Totals.Billed-0.015) > 1e-9 || math.Abs(s.Totals.Margin-0.003) > 1e-9 {
		t.Fatalf("%+v", s.Totals)
	}
	if s.Totals.Requests != 3 || s.Totals.Tokens != 3*1100 || math.Abs(s.Totals.Cost-0.015) > 1e-9 || s.ActiveUsers != 1 {
		t.Fatalf("three calls of one user: %+v, %d active users", s.Totals, s.ActiveUsers)
	}
}

func TestMargin_ADefaultSavedByAnotherInstanceIsReadFromTheDatabase(t *testing.T) {
	g := newGateway(t, nil)
	repo := models.NewRepo(g.pool, time.Minute)
	defer func() {
		_, _ = g.pool.Exec(context.Background(), `UPDATE gateway_runtime_settings SET value = '0' WHERE key = 'default_markup_percent'`)
		repo.ReloadSettings(context.Background())
	}()
	if _, err := g.pool.Exec(context.Background(), `INSERT INTO gateway_runtime_settings (key, value) VALUES ('default_markup_percent', '30')`); err != nil {
		t.Fatal(err)
	}
	m := models.Model{CostPer1KInput: 1, TokenMultiplier: 1}
	if c := m.ChargeFor(models.Usage{PromptTokens: 1000}, 0); c.MarkupPercent != 0 {
		t.Fatalf("before the reload: %+v", c)
	}
	repo.ReloadSettings(context.Background())
	if c := m.ChargeFor(models.Usage{PromptTokens: 1000}, 0); c.MarkupPercent != 30 || math.Abs(c.Billed-1.3) > 1e-12 {
		t.Fatalf("after the reload: %+v", c)
	}
}
