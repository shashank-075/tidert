//go:build integration

package middleware

import (
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/db/dbtest"
	"github.com/tidert/tidert/gateway/internal/quota"
)

func TestBenchRequireQuota_EngineUnderLimit(t *testing.T) {
	pool, ctx := dbtest.Open(t)
	if _, err := pool.Exec(ctx, `
		INSERT INTO gateway_plans (id, name, is_default, quota_def)
		VALUES ('pro','Pro',true,'{"tokens_total":{"per_cycle":{"limit":1000000000}}}'::jsonb)
	`); err != nil {
		t.Fatalf("seed plan: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO gateway_user_plans (user_id, plan_id) VALUES ('user-1','pro')`); err != nil {
		t.Fatalf("seed user plan: %v", err)
	}
	reg := quota.NewRegistry(pool, time.Minute, time.Minute)
	if err := reg.ReloadPlans(ctx); err != nil {
		t.Fatalf("reload plans: %v", err)
	}
	eng := quota.NewEngine(pool, reg)
	gate := RequireQuota(eng, nil)
	for i := 0; i < 6; i++ {
		res := testing.Benchmark(func(b *testing.B) { benchQuotaGate(b, gate, "other-app") })
		t.Logf("BenchmarkRequireQuota_EngineUnderLimit %d ns/op %d B/op %d allocs/op", res.NsPerOp(), res.AllocedBytesPerOp(), res.AllocsPerOp())
	}
}
