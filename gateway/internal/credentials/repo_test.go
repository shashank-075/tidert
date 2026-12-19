package credentials

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tidert/tidert/gateway/internal/db"
)

const testMasterKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

var errSimulatedDBDown = errors.New("simulated database outage")

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

type faultStore struct {
	inner     *db.Pool
	failReads atomic.Bool
	reads     atomic.Int64
}

func (f *faultStore) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	f.reads.Add(1)
	if f.failReads.Load() {
		return errRow{err: errSimulatedDBDown}
	}
	return f.inner.QueryRow(ctx, sql, args...)
}

func (f *faultStore) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	f.reads.Add(1)
	if f.failReads.Load() {
		return nil, errSimulatedDBDown
	}
	return f.inner.Query(ctx, sql, args...)
}

func (f *faultStore) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return f.inner.Exec(ctx, sql, args...)
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type testHarness struct {
	ctx    context.Context
	pool   *db.Pool
	store  *faultStore
	cipher *Cipher
	repo   *Repo
	clock  *fakeClock
	ttl    time.Duration
}

func newTestHarness(t *testing.T) *testHarness {
	t.Helper()
	ctx := context.Background()
	pool, err := db.New(ctx, "sqlite:"+filepath.Join(t.TempDir(), "creds.db"))
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := db.ApplyEmbeddedMigrations(ctx, pool); err != nil {
		t.Fatalf("migrations: %v", err)
	}
	ciph, err := NewCipher(testMasterKey)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	ttl := time.Minute
	clk := newFakeClock()
	fs := &faultStore{inner: pool}
	repo := NewRepo(pool, ciph, ttl)
	repo.store = fs
	repo.now = clk.Now
	t.Cleanup(repo.refreshWG.Wait)
	return &testHarness{
		ctx:    ctx,
		pool:   pool,
		store:  fs,
		cipher: ciph,
		repo:   repo,
		clock:  clk,
		ttl:    ttl,
	}
}

func (h *testHarness) seedProvider(t *testing.T, slug string) {
	t.Helper()
	_, err := h.pool.Exec(h.ctx, `
		INSERT INTO gateway_providers (slug, name, compat, auth_type)
		VALUES ($1, $2, 'openai', 'api_key')
		ON CONFLICT (slug) DO NOTHING
	`, slug, slug)
	if err != nil {
		t.Fatalf("seedProvider: %v", err)
	}
}

func (h *testHarness) seedCredential(t *testing.T, providerSlug, label, secret string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	enc, err := h.cipher.Encrypt(secret)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	_, err = h.pool.Exec(h.ctx, `
		INSERT INTO gateway_credentials (id, provider_slug, label, encrypted_value, status)
		VALUES ($1, $2, $3, $4, 'active')
	`, id, providerSlug, label, enc)
	if err != nil {
		t.Fatalf("seedCredential: %v", err)
	}
	return id
}

func (h *testHarness) updateCredentialSecret(t *testing.T, id uuid.UUID, secret string) {
	t.Helper()
	enc, err := h.cipher.Encrypt(secret)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if _, err := h.pool.Exec(h.ctx, `UPDATE gateway_credentials SET encrypted_value = $1 WHERE id = $2`, enc, id); err != nil {
		t.Fatalf("updateCredentialSecret: %v", err)
	}
}

func (h *testHarness) disableCredential(t *testing.T, id uuid.UUID) {
	t.Helper()
	if _, err := h.pool.Exec(h.ctx, `UPDATE gateway_credentials SET status = 'disabled' WHERE id = $1`, id); err != nil {
		t.Fatalf("disableCredential: %v", err)
	}
}

func (h *testHarness) seedRoute(t *testing.T, alias, providerSlug, realModel string, credID uuid.UUID) {
	t.Helper()
	if _, err := h.pool.Exec(h.ctx, `
		INSERT INTO gateway_models (alias, provider_slug, real_model_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (alias) DO NOTHING
	`, alias, providerSlug, realModel); err != nil {
		t.Fatalf("seedModel: %v", err)
	}
	_, err := h.pool.Exec(h.ctx, `
		INSERT INTO gateway_routes (id, model_alias, credential_id, priority, provider_slug, real_model_id, compat)
		VALUES ($1, $2, $3, 0, $4, $5, 'openai')
	`, uuid.New(), alias, credID, providerSlug, realModel)
	if err != nil {
		t.Fatalf("seedRoute: %v", err)
	}
}

func TestRepo_Invalidation(t *testing.T) {
	cases := []struct {
		name       string
		invalidate func(r *Repo, credID uuid.UUID)
	}{
		{
			name: "Invalidate by credential id evicts alias route and provider caches",
			invalidate: func(r *Repo, credID uuid.UUID) {
				r.Invalidate("cred:" + credID.String())
			},
		},
		{
			name: "InvalidateRoutes by alias evicts alias route and provider caches",
			invalidate: func(r *Repo, _ uuid.UUID) {
				r.InvalidateRoutes("gpt-4o")
			},
		},
		{
			name: "InvalidateAll clears every cache",
			invalidate: func(r *Repo, _ uuid.UUID) {
				r.InvalidateAll()
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHarness(t)
			h.seedProvider(t, "openai")
			credID := h.seedCredential(t, "openai", "primary", "sk-key-v1")
			h.seedRoute(t, "gpt-4o", "openai", "gpt-4o-2024-11-20", credID)

			res, err := h.repo.Resolve(h.ctx, "gpt-4o")
			if err != nil || res.APIKey != "sk-key-v1" {
				t.Fatalf("initial Resolve = (%+v, %v), want sk-key-v1", res, err)
			}
			routes, err := h.repo.ResolveAllRoutesForAlias(h.ctx, "gpt-4o")
			if err != nil || len(routes) != 1 || routes[0].APIKey != "sk-key-v1" {
				t.Fatalf("initial ResolveAllRoutesForAlias = (%+v, %v)", routes, err)
			}
			active, err := h.repo.ListActiveForProvider(h.ctx, "openai")
			if err != nil || len(active) != 1 || active[0].APIKey != "sk-key-v1" {
				t.Fatalf("initial ListActiveForProvider = (%+v, %v)", active, err)
			}

			h.updateCredentialSecret(t, credID, "sk-key-v2")

			if got, err := h.repo.Resolve(h.ctx, "gpt-4o"); err != nil || got.APIKey != "sk-key-v1" {
				t.Fatalf("cached Resolve before invalidation = (%+v, %v), want sk-key-v1", got, err)
			}

			tc.invalidate(h.repo, credID)

			if got, err := h.repo.Resolve(h.ctx, "gpt-4o"); err != nil || got.APIKey != "sk-key-v2" {
				t.Fatalf("Resolve after invalidation = (%+v, %v), want sk-key-v2", got, err)
			}
			if got, err := h.repo.ResolveAllRoutesForAlias(h.ctx, "gpt-4o"); err != nil || len(got) != 1 || got[0].APIKey != "sk-key-v2" {
				t.Fatalf("ResolveAllRoutesForAlias after invalidation = (%+v, %v), want sk-key-v2", got, err)
			}
			if got, err := h.repo.ListActiveForProvider(h.ctx, "openai"); err != nil || len(got) != 1 || got[0].APIKey != "sk-key-v2" {
				t.Fatalf("ListActiveForProvider after invalidation = (%+v, %v), want sk-key-v2", got, err)
			}
		})
	}
}

func TestRepo_RefreshDropsDeletedOrDisabledCredential(t *testing.T) {
	h := newTestHarness(t)
	h.seedProvider(t, "openai")
	credID := h.seedCredential(t, "openai", "leaked-key", "sk-leaked")
	h.seedRoute(t, "gpt-4o", "openai", "gpt-4o", credID)

	if _, err := h.repo.ResolveForProvider(h.ctx, "gpt-4o", "openai"); err != nil {
		t.Fatalf("warm ResolveForProvider: %v", err)
	}
	if _, err := h.repo.ResolveForProvider(h.ctx, "unrouted-model", "openai"); err != nil {
		t.Fatalf("warm fallback ResolveForProvider: %v", err)
	}
	if routes, err := h.repo.ResolveAllRoutesForAlias(h.ctx, "gpt-4o"); err != nil || len(routes) != 1 {
		t.Fatalf("warm ResolveAllRoutesForAlias: (%v, %v)", routes, err)
	}
	if creds, err := h.repo.ListActiveForProvider(h.ctx, "openai"); err != nil || len(creds) != 1 {
		t.Fatalf("warm ListActiveForProvider: (%v, %v)", creds, err)
	}

	h.disableCredential(t, credID)
	h.clock.Advance(h.ttl + time.Millisecond)

	if got, err := h.repo.ResolveForProvider(h.ctx, "gpt-4o", "openai"); err != nil || got.APIKey != "sk-leaked" {
		t.Fatalf("expected single SWR stale return while triggering refresh, got (%+v, %v)", got, err)
	}
	if got, err := h.repo.ResolveForProvider(h.ctx, "unrouted-model", "openai"); err != nil || got.APIKey != "sk-leaked" {
		t.Fatalf("expected single SWR stale fallback return while triggering refresh, got (%+v, %v)", got, err)
	}
	if got, err := h.repo.ResolveAllRoutesForAlias(h.ctx, "gpt-4o"); err != nil || len(got) != 1 {
		t.Fatalf("expected single SWR stale routes return while triggering refresh, got (%+v, %v)", got, err)
	}
	if got, err := h.repo.ListActiveForProvider(h.ctx, "openai"); err != nil || len(got) != 1 {
		t.Fatalf("expected single SWR stale provider return while triggering refresh, got (%+v, %v)", got, err)
	}

	h.repo.refreshWG.Wait()

	if got, err := h.repo.ResolveForProvider(h.ctx, "gpt-4o", "openai"); err == nil {
		t.Fatalf("disabled credential must be dropped after refresh, still served %+v", got)
	}
	if got, err := h.repo.ResolveForProvider(h.ctx, "unrouted-model", "openai"); err == nil {
		t.Fatalf("disabled fallback credential must be dropped after refresh, still served %+v", got)
	}
	if got, err := h.repo.ResolveAllRoutesForAlias(h.ctx, "gpt-4o"); err != nil || len(got) != 0 {
		t.Fatalf("disabled route must be dropped after refresh, got (%+v, %v)", got, err)
	}
	if got, err := h.repo.ListActiveForProvider(h.ctx, "openai"); err != nil || len(got) != 0 {
		t.Fatalf("disabled provider credential must be dropped after refresh, got (%+v, %v)", got, err)
	}
}

func TestRepo_DBErrorDuringRefreshServesStaleUntilRecovery(t *testing.T) {
	h := newTestHarness(t)
	h.seedProvider(t, "anthropic")
	credID := h.seedCredential(t, "anthropic", "prod", "sk-ant-v1")
	h.seedRoute(t, "claude-sonnet", "anthropic", "claude-sonnet-4-6", credID)

	if _, err := h.repo.Resolve(h.ctx, "claude-sonnet"); err != nil {
		t.Fatalf("warm Resolve: %v", err)
	}
	if _, err := h.repo.ResolveAllRoutesForAlias(h.ctx, "claude-sonnet"); err != nil {
		t.Fatalf("warm ResolveAllRoutesForAlias: %v", err)
	}
	if _, err := h.repo.ListActiveForProvider(h.ctx, "anthropic"); err != nil {
		t.Fatalf("warm ListActiveForProvider: %v", err)
	}

	h.updateCredentialSecret(t, credID, "sk-ant-v2")
	h.store.failReads.Store(true)
	h.clock.Advance(h.ttl + 10*time.Millisecond)

	if got, err := h.repo.Resolve(h.ctx, "claude-sonnet"); err != nil || got.APIKey != "sk-ant-v1" {
		t.Fatalf("Resolve during transient DB error = (%+v, %v), want sk-ant-v1", got, err)
	}
	if got, err := h.repo.ResolveAllRoutesForAlias(h.ctx, "claude-sonnet"); err != nil || len(got) != 1 || got[0].APIKey != "sk-ant-v1" {
		t.Fatalf("ResolveAllRoutesForAlias during transient DB error = (%+v, %v)", got, err)
	}
	if got, err := h.repo.ListActiveForProvider(h.ctx, "anthropic"); err != nil || len(got) != 1 || got[0].APIKey != "sk-ant-v1" {
		t.Fatalf("ListActiveForProvider during transient DB error = (%+v, %v)", got, err)
	}
	h.repo.refreshWG.Wait()

	if got, err := h.repo.Resolve(h.ctx, "claude-sonnet"); err != nil || got.APIKey != "sk-ant-v1" {
		t.Fatalf("Resolve after failed refresh within 2x TTL = (%+v, %v), want sk-ant-v1", got, err)
	}
	h.repo.refreshWG.Wait()

	h.store.failReads.Store(false)
	_, _ = h.repo.Resolve(h.ctx, "claude-sonnet")
	_, _ = h.repo.ResolveAllRoutesForAlias(h.ctx, "claude-sonnet")
	_, _ = h.repo.ListActiveForProvider(h.ctx, "anthropic")
	h.repo.refreshWG.Wait()

	if got, err := h.repo.Resolve(h.ctx, "claude-sonnet"); err != nil || got.APIKey != "sk-ant-v2" {
		t.Fatalf("Resolve after DB recovery = (%+v, %v), want sk-ant-v2", got, err)
	}
	if got, err := h.repo.ResolveAllRoutesForAlias(h.ctx, "claude-sonnet"); err != nil || len(got) != 1 || got[0].APIKey != "sk-ant-v2" {
		t.Fatalf("ResolveAllRoutesForAlias after DB recovery = (%+v, %v), want sk-ant-v2", got, err)
	}
	if got, err := h.repo.ListActiveForProvider(h.ctx, "anthropic"); err != nil || len(got) != 1 || got[0].APIKey != "sk-ant-v2" {
		t.Fatalf("ListActiveForProvider after DB recovery = (%+v, %v), want sk-ant-v2", got, err)
	}
}

func TestRepo_MaxStaleAgeBlocksOnDB(t *testing.T) {
	t.Run("DB outage past 2x TTL fails closed instead of serving stale key", func(t *testing.T) {
		h := newTestHarness(t)
		h.seedProvider(t, "openai")
		credID := h.seedCredential(t, "openai", "prod", "sk-old")
		h.seedRoute(t, "gpt-4o", "openai", "gpt-4o", credID)

		if _, err := h.repo.Resolve(h.ctx, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		if _, err := h.repo.ResolveAllRoutesForAlias(h.ctx, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		if _, err := h.repo.ListActiveForProvider(h.ctx, "openai"); err != nil {
			t.Fatal(err)
		}

		h.store.failReads.Store(true)
		h.clock.Advance(2 * h.ttl)

		if got, err := h.repo.Resolve(h.ctx, "gpt-4o"); !errors.Is(err, errSimulatedDBDown) {
			t.Fatalf("Resolve past 2x TTL = (%+v, %v), want errSimulatedDBDown", got, err)
		}
		if got, err := h.repo.ResolveAllRoutesForAlias(h.ctx, "gpt-4o"); !errors.Is(err, errSimulatedDBDown) {
			t.Fatalf("ResolveAllRoutesForAlias past 2x TTL = (%+v, %v), want errSimulatedDBDown", got, err)
		}
		if got, err := h.repo.ListActiveForProvider(h.ctx, "openai"); !errors.Is(err, errSimulatedDBDown) {
			t.Fatalf("ListActiveForProvider past 2x TTL = (%+v, %v), want errSimulatedDBDown", got, err)
		}
	})

	t.Run("disabled credential idle past 2x TTL is never served even once", func(t *testing.T) {
		h := newTestHarness(t)
		h.seedProvider(t, "openai")
		credID := h.seedCredential(t, "openai", "revoked", "sk-revoked")
		h.seedRoute(t, "gpt-4o", "openai", "gpt-4o", credID)

		if _, err := h.repo.Resolve(h.ctx, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		if _, err := h.repo.ResolveAllRoutesForAlias(h.ctx, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		if _, err := h.repo.ListActiveForProvider(h.ctx, "openai"); err != nil {
			t.Fatal(err)
		}

		h.disableCredential(t, credID)
		h.clock.Advance(2 * h.ttl)

		if got, err := h.repo.Resolve(h.ctx, "gpt-4o"); err == nil {
			t.Fatalf("disabled credential served past 2x TTL: %+v", got)
		}
		if got, err := h.repo.ResolveAllRoutesForAlias(h.ctx, "gpt-4o"); err != nil || len(got) != 0 {
			t.Fatalf("disabled route served past 2x TTL: (%+v, %v)", got, err)
		}
		if got, err := h.repo.ListActiveForProvider(h.ctx, "openai"); err != nil || len(got) != 0 {
			t.Fatalf("disabled provider credential served past 2x TTL: (%+v, %v)", got, err)
		}
	})
}
