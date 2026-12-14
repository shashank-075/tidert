//go:build integration

package db_test

import (
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/db/dbtest"
)

func TestIntegration_AMediaUsageKeepsItsCostWithoutABreakdown(t *testing.T) {
	pool, ctx := dbtest.Open(t)
	repo := db.NewUsageRepo(pool)
	if err := repo.Insert(ctx, db.UsageEvent{UserID: "u-media", Provider: "fal", Model: "flux", TotalCostUSD: 0.75}); err != nil {
		t.Fatal(err)
	}
	if err := repo.Insert(ctx, db.UsageEvent{UserID: "u-chat", Provider: "openai", Model: "gpt", PromptTokens: 100, CompletionTokens: 20, TotalCostUSD: 0.5,
		CostBreakdown: map[string]any{"openai": map[string]any{"total_usd": 0.5}}}); err != nil {
		t.Fatal(err)
	}
	for user, want := range map[string]float64{"u-media": 0.75, "u-chat": 0.5} {
		var got float64
		if err := pool.QueryRow(ctx, `SELECT total_cost_usd FROM gateway_usage_events WHERE user_id = $1`, user).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s: stored cost %v, want %v", user, got, want)
		}
	}
	var tokens int64
	if err := pool.QueryRow(ctx, `SELECT total_tokens FROM gateway_usage_events WHERE user_id = 'u-chat'`).Scan(&tokens); err != nil || tokens != 120 {
		t.Fatalf("total_tokens is computed from prompt and completion tokens: %d %v", tokens, err)
	}
}

func TestIntegration_ACallIsStoredWithTheTraceOfTheTurnThatMadeIt(t *testing.T) {
	pool, ctx := dbtest.Open(t)
	repo := db.NewUsageRepo(pool)
	trace, parent, sid := "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7", "s-trace"
	one := db.UsageEvent{UserID: "u-trace", Provider: "anthropic", Model: "m", PromptTokens: 10, ExternalSID: &sid, TraceID: &trace, ParentSpanID: &parent}
	if err := repo.Insert(ctx, one); err != nil {
		t.Fatal(err)
	}
	if err := repo.InsertBatch(ctx, []db.UsageEvent{one, {UserID: "u-trace", Provider: "anthropic", Model: "m", PromptTokens: 5}}); err != nil {
		t.Fatal(err)
	}
	var traced, untraced int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events WHERE external_sid = $1 AND trace_id = $2 AND parent_span_id = $3`, sid, trace, parent).Scan(&traced); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events WHERE user_id = 'u-trace' AND trace_id IS NULL`).Scan(&untraced); err != nil {
		t.Fatal(err)
	}
	if traced != 2 || untraced != 1 {
		t.Fatalf("traced rows = %d (want 2), untraced = %d (want 1)", traced, untraced)
	}
}

func TestIntegration_AUsageRowKeepsTheTimeOfItsCall(t *testing.T) {
	pool, ctx := dbtest.Open(t)
	repo := db.NewUsageRepo(pool)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	if err := repo.Insert(ctx, db.UsageEvent{UserID: "u-one", Provider: "openai", Model: "m", At: at}); err != nil {
		t.Fatal(err)
	}
	if err := repo.InsertBatch(ctx, []db.UsageEvent{
		{UserID: "u-batch", Provider: "openai", Model: "m", At: at.Add(time.Second)},
		{UserID: "u-batch", Provider: "openai", Model: "m", At: at.Add(2 * time.Second)},
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `SELECT created_at FROM gateway_usage_events WHERE user_id IN ('u-one', 'u-batch') ORDER BY created_at`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []time.Time
	for rows.Next() {
		var ts time.Time
		if err := rows.Scan(&ts); err != nil {
			t.Fatal(err)
		}
		got = append(got, ts.UTC())
	}
	want := []time.Time{at, at.Add(time.Second), at.Add(2 * time.Second)}
	if len(got) != len(want) {
		t.Fatalf("rows: %v", got)
	}
	for i := range want {
		if !got[i].Truncate(time.Millisecond).Equal(want[i]) {
			t.Errorf("row %d is stored at %v, the time of its call is %v", i, got[i], want[i])
		}
	}
}
