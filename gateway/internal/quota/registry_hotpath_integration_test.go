//go:build integration

package quota

import (
	"context"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/db/dbtest"
)

func registryWithPlans(t *testing.T, userTTL time.Duration) (*Registry, *db.Pool, context.Context) {
	t.Helper()
	pool, ctx := dbtest.Open(t)
	for _, p := range []struct{ id, def string }{
		{"pro", `{"requests":{"per_day":{"limit":100}}}`},
		{"basic", `{"requests":{"per_day":{"limit":10}}}`},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO gateway_plans (id, name, quota_def) VALUES ($1, $1, $2)`, p.id, p.def); err != nil {
			t.Fatal(err)
		}
	}
	r := NewRegistry(pool, userTTL, time.Hour)
	if err := r.ReloadPlans(ctx); err != nil {
		t.Fatal(err)
	}
	return r, pool, ctx
}

func planOf(t *testing.T, r *Registry, ctx context.Context, user string) string {
	t.Helper()
	_, id, err := r.ResolveForUser(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestRegistry_AUserWithoutAPlanIsRememberedToo(t *testing.T) {
	r, pool, ctx := registryWithPlans(t, time.Hour)
	if planOf(t, r, ctx, "nobody") != "" {
		t.Fatal("no plan, no default")
	}
	_, _ = pool.Exec(ctx, `INSERT INTO gateway_user_plans (user_id, plan_id) VALUES ('nobody', 'pro')`)
	if got := planOf(t, r, ctx, "nobody"); got != "" {
		t.Fatalf("the answer was remembered, the database was not read again: got %q", got)
	}
}

func TestRegistry_ReloadingPlansDoesNotSendEveryUserBackToTheDatabase(t *testing.T) {
	r, pool, ctx := registryWithPlans(t, time.Hour)
	_, _ = pool.Exec(ctx, `INSERT INTO gateway_user_plans (user_id, plan_id) VALUES ('u1', 'pro')`)
	if planOf(t, r, ctx, "u1") != "pro" {
		t.Fatal("u1 is on pro")
	}
	_, _ = pool.Exec(ctx, `UPDATE gateway_user_plans SET plan_id = 'basic' WHERE user_id = 'u1'`)
	_, _ = pool.Exec(ctx, `UPDATE gateway_plans SET quota_def = '{"requests":{"per_day":{"limit":500}}}' WHERE id = 'pro'`)
	if err := r.ReloadPlans(ctx); err != nil {
		t.Fatal(err)
	}
	def, id, _ := r.ResolveForUser(ctx, "u1")
	if id != "pro" {
		t.Fatalf("a plan reload re-read the user's row: %q", id)
	}
	if def.Requests.PerDay.Limit != 500 {
		t.Fatalf("the user's limits follow the reloaded plan: %v", def.Requests.PerDay.Limit)
	}
	r.InvalidateUser("u1")
	if planOf(t, r, ctx, "u1") != "basic" {
		t.Fatal("an invalidated user is read again")
	}
}

func TestRegistry_AStaleUserIsServedAtOnceAndRefreshedInTheBackground(t *testing.T) {
	r, pool, ctx := registryWithPlans(t, 20*time.Millisecond)
	_, _ = pool.Exec(ctx, `INSERT INTO gateway_user_plans (user_id, plan_id) VALUES ('u2', 'pro')`)
	planOf(t, r, ctx, "u2")
	_, _ = pool.Exec(ctx, `UPDATE gateway_user_plans SET plan_id = 'basic' WHERE user_id = 'u2'`)
	time.Sleep(40 * time.Millisecond)
	if got := planOf(t, r, ctx, "u2"); got != "pro" {
		t.Fatalf("a stale answer is served without waiting for the database: %q", got)
	}
	deadline := time.Now().Add(3 * time.Second)
	for planOf(t, r, ctx, "u2") != "basic" {
		if time.Now().After(deadline) {
			t.Fatal("the background refresh never landed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRegistry_IdleUsersLeaveTheCache(t *testing.T) {
	r, _, ctx := registryWithPlans(t, time.Hour)
	planOf(t, r, ctx, "idle")
	planOf(t, r, ctx, "busy")
	time.Sleep(30 * time.Millisecond)
	planOf(t, r, ctx, "busy")
	if n := r.Sweep(20 * time.Millisecond); n != 1 {
		t.Fatalf("swept %d, want the idle user only", n)
	}
	idle := r.hasCachedUser("idle")
	busy := r.hasCachedUser("busy")
	if idle || !busy {
		t.Fatalf("idle kept=%v busy kept=%v", idle, busy)
	}
}
