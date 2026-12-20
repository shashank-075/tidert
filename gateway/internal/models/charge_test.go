package models

import (
	"math"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-12 }

func TestChargeFor_CostAndMultiplier(t *testing.T) {
	m := Model{CostPer1KInput: 0.0025, CostPer1KOutput: 0.01, TokenMultiplier: 1, PricingSource: "auto"}
	list := (1000*0.0025 + 100*0.01) / 1000

	c := m.ChargeFor(Usage{PromptTokens: 1000, CompletionTokens: 100, CacheReadTokens: 0, CacheWriteTokens: 0, AudioSeconds: 0}, 0)
	if !near(c.Upstream, list) || !near(c.Billed, list) || c.Source != "price_list" {
		t.Fatalf("no reported cost, no margin: %+v", c)
	}

	c = m.ChargeFor(Usage{PromptTokens: 1000, CompletionTokens: 100, CacheReadTokens: 0, CacheWriteTokens: 0, AudioSeconds: 0}, 0.004)
	if !near(c.Upstream, 0.004) || !near(c.Billed, 0.004) || c.Source != "provider" || !near(c.ListPrice, list) {
		t.Fatalf("the reported cost is billed: %+v", c)
	}

	m.PricingSource = "price_list"
	c = m.ChargeFor(Usage{PromptTokens: 1000, CompletionTokens: 100, CacheReadTokens: 0, CacheWriteTokens: 0, AudioSeconds: 0}, 0.004)
	if !near(c.Upstream, 0.004) || !near(c.Billed, list) || c.Source != "price_list" {
		t.Fatalf("the developer's own prices win, the real cost is kept: %+v", c)
	}

	m.PricingSource, m.TokenMultiplier = "auto", 2
	c = m.ChargeFor(Usage{PromptTokens: 1000, CompletionTokens: 100}, 0)
	if !near(c.Upstream, list) || !near(c.Billed, list*2) {
		t.Fatalf("the multiplier applies to the price, not to the cost: %+v", c)
	}
}

func TestChargeFor_WithoutAnExtensionAStoredMarginIsNotAppliedAndNoneIsAccepted(t *testing.T) {
	twenty := 20.0
	m := Model{CostPer1KInput: 0.0025, TokenMultiplier: 1, MarkupPercent: &twenty}
	if c := m.ChargeFor(Usage{PromptTokens: 1000}, 0.004); !near(c.Billed, 0.004) || c.MarkupPercent != 0 {
		t.Fatalf("%+v", c)
	}
	if CheckMargin(20) == "" {
		t.Fatal("a margin that would not be applied must be refused")
	}
}
