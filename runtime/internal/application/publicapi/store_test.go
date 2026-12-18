package publicapi

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.PublicProject{}, &models.PublicProjectKey{}, &models.PublicEndUser{}, &models.PublicEndUserSession{}, &models.PublicUsage{}, &models.PublicPlan{}); err != nil {
		t.Fatal(err)
	}
	return New(db)
}

func enabledProject(t *testing.T, s *Store, owner string) *models.PublicProject {
	t.Helper()
	ctx := context.Background()
	p, err := s.CreateProject(ctx, owner, "u1", "Accueil")
	if err != nil {
		t.Fatal(err)
	}
	on := true
	p, err = s.UpdateProject(ctx, owner, p.ID, ProjectPatch{Enabled: &on})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEndUserIdsAreCheckedAndNeverShared(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	p := enabledProject(t, s, "user:a")
	for _, bad := range []string{"", "a b", strings.Repeat("x", 129), "x\ny", "<script>"} {
		if _, err := s.EnsureEndUser(ctx, p.ID, bad, UserToken, ""); !errors.Is(err, ErrBadInput) {
			t.Errorf("id %q accepted: %v", bad, err)
		}
	}
	if _, err := s.EnsureEndUser(ctx, p.ID, "ok-1", UserToken, "not an email"); !errors.Is(err, ErrBadInput) {
		t.Errorf("bad e-mail accepted: %v", err)
	}
	// An account made by e-mail sign-in can never be reached by a token naming its id.
	if _, err := s.EnsureEndUser(ctx, p.ID, EmailExternalID("awa@x.fr"), UserManaged, "awa@x.fr"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnsureEndUser(ctx, p.ID, EmailExternalID("awa@x.fr"), UserToken, ""); !errors.Is(err, ErrBadInput) {
		t.Errorf("a token took over an e-mail account: %v", err)
	}
}

func TestProjectsAreScopedToTheirOwner(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	p := enabledProject(t, s, "user:a")
	name := "x"
	if _, err := s.GetProject(ctx, "user:b", p.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("other owner get: %v", err)
	}
	if _, err := s.UpdateProject(ctx, "user:b", p.ID, ProjectPatch{Name: &name}); !errors.Is(err, ErrNotFound) {
		t.Errorf("other owner update: %v", err)
	}
	if err := s.DeleteProject(ctx, "user:b", p.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("other owner delete: %v", err)
	}
	if _, _, err := s.CreateKey(ctx, "user:b", p.ID, KeyPublic); !errors.Is(err, ErrNotFound) {
		t.Errorf("other owner mint key: %v", err)
	}
	if list, _ := s.ListProjects(ctx, "user:b"); len(list) != 0 {
		t.Errorf("other owner lists %d projects", len(list))
	}
}

func TestKeysResolveOnlyWhileValid(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	p := enabledProject(t, s, "user:a")
	raw, k, err := s.CreateKey(ctx, "user:a", p.ID, KeyPublic)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(raw, "pk_") || k.Hash == raw || strings.Contains(k.Hash, raw) || k.Prefix != raw[:12] {
		t.Fatalf("key stored badly: raw=%q prefix=%q", raw, k.Prefix)
	}
	got, kind, err := s.ResolveKey(ctx, raw)
	if err != nil || got.ID != p.ID || kind != KeyPublic {
		t.Fatalf("resolve valid key: %v %v %v", got, kind, err)
	}

	for _, bad := range []string{"pk_unknown", "dk_" + raw[3:], raw[3:], ""} {
		if _, _, err := s.ResolveKey(ctx, bad); err == nil {
			t.Errorf("resolved a key that must not exist: %q", bad)
		}
	}

	off := false
	if _, err := s.UpdateProject(ctx, "user:a", p.ID, ProjectPatch{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ResolveKey(ctx, raw); !errors.Is(err, ErrDisabled) {
		t.Errorf("disabled project: %v", err)
	}
	on := true
	_, _ = s.UpdateProject(ctx, "user:a", p.ID, ProjectPatch{Enabled: &on})
	if err := s.RevokeKey(ctx, "user:a", p.ID, k.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ResolveKey(ctx, raw); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoked key: %v", err)
	}
}

func TestOriginsAreExact(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	p := enabledProject(t, s, "user:a")
	for _, bad := range [][]string{{"*"}, {"https://*.client.fr"}, {"https://client.fr/app"}, {"ftp://client.fr"}, {"client.fr"}} {
		if _, err := s.UpdateProject(ctx, "user:a", p.ID, ProjectPatch{Origins: &bad}); !errors.Is(err, ErrBadInput) {
			t.Errorf("origin %v accepted", bad)
		}
	}
	ok := []string{"https://App.Client.fr/", "http://localhost:5173", "tauri://localhost"}
	p, err := s.UpdateProject(ctx, "user:a", p.ID, ProjectPatch{Origins: &ok})
	if err != nil {
		t.Fatal(err)
	}
	for origin, want := range map[string]bool{
		"https://app.client.fr": true,
		"http://localhost:5173": true,
		"tauri://localhost":     true,
		"https://client.fr":     false,
		"http://app.client.fr":  false,
		"https://evil.example":  false,
		"http://localhost:3000": false,
	} {
		if got := AllowsOrigin(p, origin); got != want {
			t.Errorf("AllowsOrigin(%s)=%v want %v", origin, got, want)
		}
	}
}

func TestEndUsersAreIsolatedPerProject(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	p1 := enabledProject(t, s, "user:a")
	p2 := enabledProject(t, s, "user:a")
	u1, err := s.EnsureEndUser(ctx, p1.ID, "ext-42", UserToken, "")
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.EnsureEndUser(ctx, p1.ID, "ext-42", UserToken, "")
	if err != nil || again.ID != u1.ID {
		t.Fatalf("same external id must be the same end user: %v %v", again, err)
	}
	u2, err := s.EnsureEndUser(ctx, p2.ID, "ext-42", UserToken, "")
	if err != nil || u2.ID == u1.ID {
		t.Fatalf("same external id in another project must be another end user")
	}
	if pr := EndUserPrincipal(u1); !strings.HasPrefix(pr, "eu_") || strings.ContainsAny(pr, ":/") {
		t.Errorf("principal %q must be eu_-prefixed and path-safe", pr)
	}
	if err := s.SetEndUserDisabled(ctx, "user:b", p1.ID, u1.ID, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("other owner disabled an end user: %v", err)
	}
	if err := s.SetEndUserDisabled(ctx, "user:a", p1.ID, u1.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnsureEndUser(ctx, p1.ID, "ext-42", UserToken, ""); !errors.Is(err, ErrDisabled) {
		t.Errorf("disabled end user: %v", err)
	}
}

func TestDeleteProjectCascades(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	p := enabledProject(t, s, "user:a")
	raw, _, _ := s.CreateKey(ctx, "user:a", p.ID, KeySecret)
	_, _ = s.EnsureEndUser(ctx, p.ID, "g1", UserGuest, "")
	if err := s.DeleteProject(ctx, "user:a", p.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ResolveKey(ctx, raw); err == nil {
		t.Error("key of a deleted project still resolves")
	}
	var n int64
	s.db.Model(&models.PublicEndUser{}).Where("project_id = ?", p.ID).Count(&n)
	if n != 0 {
		t.Errorf("%d end users left after delete", n)
	}
}

// e2e 15/12: twelve first requests of the same new user at once; the ones that lost the race to create it answered
// 500 (UNIQUE constraint failed). Each of them now gets the user the winner created.
func TestEnsureEndUser_FirstRequestsAtOnceGetTheSameUser(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/race.db?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.PublicProject{}, &models.PublicProjectKey{}, &models.PublicEndUser{}, &models.PublicEndUserSession{}, &models.PublicUsage{}, &models.PublicPlan{}); err != nil {
		t.Fatal(err)
	}
	s := New(db)
	p := enabledProject(t, s, "o1")
	ids := make([]string, 12)
	errs := make([]error, 12)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			u, err := s.EnsureEndUser(context.Background(), p.ID, "u-race", UserToken, "")
			errs[i] = err
			if u != nil {
				ids[i] = u.ID
			}
		})
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatalf("request %d: %v, user %q, want %q", i, errs[i], ids[i], ids[0])
		}
	}
}
