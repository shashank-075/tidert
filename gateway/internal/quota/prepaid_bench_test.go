package quota

import (
	"context"
	"testing"
)

func BenchmarkAdmit_PrepaidWallet(b *testing.B) {
	tr := true
	for name, balance := range map[string]float64{"small": 2, "funded": 50} {
		b.Run(name, func(b *testing.B) {
			e := syncTestEngine(&Definition{PrepaidOnly: &tr})
			e.SetOverageBalance("u1", balance)
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_, _, release := e.Admit(context.Background(), "u1")
				release()
			}
		})
	}
}

func BenchmarkWalletHold_WholePath(b *testing.B) {
	e := prepaidEngine(50)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		h := admitHold(b, e)
		h.Reserve(context.Background(), 0.01, 0.000002, 32_000, false)
		h.Release()
	}
}
