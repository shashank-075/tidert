package quota

import (
	"context"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/db/dbtest"
)

func TestModelLimits_CallsInFlightCountSoABurstCannotPassTheLimit(t *testing.T) {
	e := syncTestEngine(&Definition{Models: map[string]*ModelOverride{"big": {Requests: &Metric{PerDay: &Rule{Limit: 2}}}}})
	ctx := context.Background()
	var releases []func()
	for i := range 2 {
		b, release := e.AdmitModel(ctx, "u1", "big")
		if b != nil {
			t.Fatalf("call %d: %+v", i+1, b)
		}
		releases = append(releases, release)
	}
	if b, _ := e.AdmitModel(ctx, "u1", "big"); b == nil || b.Model != "big" {
		t.Fatalf("two calls in flight fill a limit of two: %+v", b)
	}
	if b, release := e.AdmitModel(ctx, "u1", "small"); b != nil {
		t.Fatalf("another model is free: %+v", b)
	} else {
		release()
	}
	for _, r := range releases {
		r()
	}
	if b, release := e.AdmitModel(ctx, "u1", "big"); b != nil {
		t.Fatalf("calls that ended without being recorded free their place: %+v", b)
	} else {
		release()
	}
}

func TestModelLimits_TokensAreCountedPerModelOnly(t *testing.T) {
	e := syncTestEngine(&Definition{Models: map[string]*ModelOverride{"big": {TokensTotal: &Metric{PerDay: &Rule{Limit: 1000}}}}})
	ctx := context.Background()
	e.RecordModel(ctx, "u1", "small", []Increment{{Metric: "tokens_total", Delta: 5000}})
	if b := e.CheckModel(ctx, "u1", "big"); b != nil {
		t.Fatalf("tokens spent on small do not count for big: %+v", b)
	}
	e.RecordModel(ctx, "u1", "big", []Increment{{Metric: "tokens_total", Delta: 1000}})
	if b := e.CheckModel(ctx, "u1", "big"); b == nil || b.Metric != "tokens_total" || b.Actual != 1000 {
		t.Fatalf("1000 tokens on big reach its limit: %+v", b)
	}
	counters, _ := e.Snapshot("u1")
	for _, c := range counters {
		if c.Metric == ModelMetric("tokens_total", "small") {
			t.Fatal("a model without a limit keeps no counter")
		}
	}
}

func TestModelLimits_ALongModelNameIsSavedAndReadBack(t *testing.T) {
	pool, ctx := dbtest.Open(t)
	reg := NewRegistry(pool, time.Hour, time.Hour)
	reg.plansLoaded = time.Now()
	alias := "anthropic/claude-sonnet-4-5-20250929-with-a-long-route-name"
	seedUser(reg, "u1", "capped", &Definition{Models: map[string]*ModelOverride{alias: {TokensOutput: &Metric{PerMonth: &Rule{Limit: 10}}}}})
	e := NewEngine(pool, reg)
	e.RecordModel(ctx, "u1", alias, []Increment{{Metric: "tokens_output", Delta: 7}})
	if err := e.flushOnce(ctx); err != nil {
		t.Fatalf("the counter must be saved: %v", err)
	}
	var stored float64
	if err := pool.QueryRow(ctx, `SELECT value FROM gateway_quota_counters WHERE user_id = 'u1' AND metric = $1 AND window_key LIKE '%|per_month|%'`, ModelMetric("tokens_output", alias)).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 7 {
		t.Fatalf("stored %v, want 7", stored)
	}
	again := NewEngine(pool, reg)
	if err := again.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	again.RecordModel(ctx, "u1", alias, []Increment{{Metric: "tokens_output", Delta: 3}})
	if b := again.CheckModel(ctx, "u1", alias); b == nil {
		t.Fatal("after a restart, the saved 7 and 3 more reach the limit of 10")
	}
}

func TestOverrides_AUsersOwnModelAndConversationLimitsAreApplied(t *testing.T) {
	plan := &Definition{Models: map[string]*ModelOverride{"big": {Requests: &Metric{PerDay: &Rule{Limit: 50}}}}}
	merged := mergeDefs(plan, &Definition{
		ConcurrentSessions: ptrInt(4),
		SessionIdleSecs:    ptrInt(60),
		Models: map[string]*ModelOverride{
			"big":   {CostUSD: &Metric{PerMonth: &Rule{Limit: 5}}},
			"small": {Requests: &Metric{PerDay: &Rule{Limit: 1}}},
		},
	})
	if *merged.ConcurrentSessions != 4 || *merged.SessionIdleSecs != 60 {
		t.Fatalf("conversation limits: %+v", merged)
	}
	if merged.Models["big"].Requests.PerDay.Limit != 50 || merged.Models["big"].CostUSD.PerMonth.Limit != 5 || merged.Models["small"].Requests.PerDay.Limit != 1 {
		t.Fatalf("models: %+v", merged.Models)
	}
	if plan.Models["big"].CostUSD != nil || len(plan.Models) != 1 {
		t.Fatal("the plan shared by every user must not change")
	}
}
