package models

// Margin is what an extension adds on top of the cost of every call.
type Margin struct {
	// Percent is the margin of a model, given the model's own margin (nil
	// when it has none).
	Percent func(own *float64) float64
	// Check returns why a model's own margin is refused, "" when it is
	// accepted.
	Check func(percent float64) string
}

var margin *Margin

// SetMargin makes every call carry a margin. Call it from an init function.
func SetMargin(m Margin) { margin = &m }

// CheckMargin returns why a model's own margin is refused, "" when it is
// accepted. Without an extension that applies margins, none is.
func CheckMargin(percent float64) string {
	if margin == nil {
		return "markup_percent is a TideRT Enterprise feature, absent from this build"
	}
	return margin.Check(percent)
}

// Charge is what one call cost the developer and what their user is billed.
type Charge struct {
	// Upstream is what the provider charged: its reported cost, else the
	// price list without margin.
	Upstream float64
	// Billed is what the user pays: the cost the model's pricing source
	// picks, times the token multiplier, plus the margin.
	Billed float64
	// MarkupPercent is the margin applied, 0 without one.
	MarkupPercent float64
	// Source is where the cost came from: "provider" or "price_list".
	Source string
	// ListPrice is the price list applied to the tokens, with the multiplier.
	ListPrice float64
}

// ChargeFor prices a call from what it consumed and the cost the provider
// reported (0 when none).
func (m Model) ChargeFor(u Usage, reported float64) Charge {
	mult := m.TokenMultiplier
	if mult <= 0 {
		mult = 1
	}
	plain := m
	plain.TokenMultiplier = 1
	pureList := plain.ListPrice(u)
	list := m.ListPrice(u)

	c := Charge{Upstream: pureList, ListPrice: list, Source: "price_list"}
	base := list
	if reported > 0 {
		c.Upstream = reported
		if m.PricingSource != "price_list" {
			base = reported * mult
			c.Source = "provider"
		}
	}
	if margin != nil {
		c.MarkupPercent = margin.Percent(m.MarkupPercent)
	}
	c.Billed = base * (1 + c.MarkupPercent/100)
	return c
}
