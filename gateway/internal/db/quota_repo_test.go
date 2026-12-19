package db

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestDedupQuotaCounters_PreservesLastValueAndOrder(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	in := []QuotaCounter{
		{UserID: "u1", Metric: "tokens", WindowKey: "2026-12-19", Value: 10, ResetAt: t0},
		{UserID: "u2", Metric: "tokens", WindowKey: "2026-12-19", Value: 20, ResetAt: t0},
		{UserID: "u1", Metric: "tokens", WindowKey: "2026-12-19", Value: 45, ResetAt: t1},
	}
	got := dedupQuotaCounters(in)
	if len(got) != 2 {
		t.Fatalf("len(dedup) = %d, want 2", len(got))
	}
	if got[0].UserID != "u1" || got[0].Value != 45 || !got[0].ResetAt.Equal(t1) {
		t.Fatalf("got[0] = %+v, want updated u1=45", got[0])
	}
	if got[1].UserID != "u2" || got[1].Value != 20 {
		t.Fatalf("got[1] = %+v, want u2=20", got[1])
	}
}

func TestQuotaRepo_UpsertBatchSQLiteWithDuplicates(t *testing.T) {
	ctx := context.Background()
	pool, err := New(ctx, "sqlite:"+filepath.Join(t.TempDir(), "quota.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := ApplyEmbeddedMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}

	repo := NewQuotaRepo(pool)
	reset := time.Now().UTC().Add(24 * time.Hour)
	batch := make([]QuotaCounter, 0, 120)
	for i := range 60 {
		uid := "user-" + strconv.Itoa(i)
		batch = append(batch,
			QuotaCounter{UserID: uid, Metric: "requests", WindowKey: "daily", Value: 1, ResetAt: reset},
			QuotaCounter{UserID: uid, Metric: "requests", WindowKey: "daily", Value: float64(i + 10), ResetAt: reset},
		)
	}
	if err := repo.UpsertBatch(ctx, batch); err != nil {
		t.Fatalf("UpsertBatch: %v", err)
	}
	active, err := repo.ActiveForUser(ctx, "user-42")
	if err != nil {
		t.Fatalf("ActiveForUser: %v", err)
	}
	if len(active) != 1 || active[0].Value != 52 {
		t.Fatalf("active for user-42 = %+v, want 1 row with Value=52", active)
	}
}
