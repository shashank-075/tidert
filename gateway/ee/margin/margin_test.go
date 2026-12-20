package margin

import (
	"math"
	"testing"

	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/runtimesettings"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

func TestMarginIsAddedToTheCostOfACall(t *testing.T) {
	use := models.Usage{PromptTokens: 1000, CompletionTokens: 100}
	m := models.Model{CostPer1KInput: 0.0025, CostPer1KOutput: 0.01, TokenMultiplier: 1, PricingSource: "auto"}
	list := (1000*0.0025 + 100*0.01) / 1000

	twenty := 20.0
	m.MarkupPercent = &twenty
	if c := m.ChargeFor(use, 0.004); !near(c.Upstream, 0.004) || !near(c.Billed, 0.0048) {
		t.Fatalf("a 20%% margin on the reported cost: %+v", c)
	}
	m.PricingSource = "price_list"
	if c := m.ChargeFor(use, 0.004); !near(c.Upstream, 0.004) || !near(c.Billed, list*1.2) || c.Source != "price_list" {
		t.Fatalf("the developer's own prices win, the real cost is kept: %+v", c)
	}

	m.PricingSource, m.MarkupPercent, m.TokenMultiplier = "auto", nil, 2
	setting, ok := runtimesettings.Find(DefaultKey)
	if !ok {
		t.Fatal("the default margin is a runtime setting")
	}
	setting.Apply([]byte(`"10"`))
	defer setDefault(0)
	if c := m.ChargeFor(use, 0); !near(c.Upstream, list) || !near(c.Billed, list*2*1.1) || c.MarkupPercent != 10 {
		t.Fatalf("the multiplier and the default margin apply to the price list, the cost does not: %+v", c)
	}
	setting.Apply([]byte(`"not a number"`))
	if c := m.ChargeFor(use, 0); c.MarkupPercent != 10 {
		t.Fatalf("an unreadable value leaves the current margin: %+v", c)
	}
	zero := 0.0
	m.MarkupPercent = &zero
	if c := m.ChargeFor(use, 0); !near(c.Billed, list*2) {
		t.Fatalf("a model's own 0%% margin overrides the default: %+v", c)
	}
}

func BenchmarkChargeFor_WithMargin(b *testing.B) {
	m := models.Model{CostPer1KInput: 0.0025, CostPer1KOutput: 0.01, TokenMultiplier: 1, PricingSource: "auto"}
	u := models.Usage{PromptTokens: 1000, CompletionTokens: 100}
	b.ReportAllocs()
	var c models.Charge
	for i := 0; i < b.N; i++ {
		c = m.ChargeFor(u, 0.004)
	}
	_ = c
}
