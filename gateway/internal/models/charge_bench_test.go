package models

import "testing"

var chargeSink Charge

func BenchmarkChargeFor(b *testing.B) {
	m := Model{CostPer1KInput: 0.0025, CostPer1KOutput: 0.01, TokenMultiplier: 1, PricingSource: "auto"}
	u := Usage{PromptTokens: 1000, CompletionTokens: 100}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		chargeSink = m.ChargeFor(u, 0.004)
	}
}
