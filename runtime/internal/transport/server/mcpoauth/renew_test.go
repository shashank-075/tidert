package mcpoauth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

// trackedService runs on a database opened as the daemon opens it, and counts what it reads.
func trackedService(t *testing.T) (*Service, *atomic.Int64) {
	t.Helper()
	WatchTables()
	conn, err := db.Open(db.Options{Driver: db.DriverSQLite, DSN: filepath.Join(t.TempDir(), "t.db"), LogLevel: "silent"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sqlDB, err := conn.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := conn.AutoMigrate(&models.Credential{}, &models.OAuthState{}, &models.OAuthClient{}); err != nil {
		t.Fatal(err)
	}
	reads := new(atomic.Int64)
	if err := conn.Callback().Query().After("gorm:query").Register("test:reads", func(*gorm.DB) { reads.Add(1) }); err != nil {
		t.Fatal(err)
	}
	sealer, err := NewSealer(filepath.Join(t.TempDir(), "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	return NewService(conn, sealer), reads
}

func signInServer(t *testing.T, answer http.HandlerFunc) func(string, string) *schema.MCPAuthConfig {
	t.Helper()
	srv := httptest.NewServer(answer)
	t.Cleanup(srv.Close)
	return func(string, string) *schema.MCPAuthConfig {
		return &schema.MCPAuthConfig{Type: schema.MCPAuthOAuth2, Provider: "custom", ClientID: "c", AuthorizeURL: srv.URL, TokenURL: srv.URL}
	}
}

func sent(t *testing.T, s *Service, user string) string {
	t.Helper()
	ac, _, err := s.ResolveAuth(t.Context(), user, "app", "mcp", "mcp_srv__do")
	if err != nil {
		t.Fatal(err)
	}
	if ac == nil {
		return ""
	}
	return ac.Token
}

func in(d time.Duration) int64 { return time.Now().Add(d).Unix() }

func TestTokens_ACallReadsNoDatabaseAndAChangeCountsAtOnce(t *testing.T) {
	s, reads := trackedService(t)
	s.SetServerAuthLookup(signInServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	for _, user := range []string{"ann", "bob"} {
		if err := s.tokens.Set(t.Context(), user, "custom", &Token{AccessToken: user + "-1", ExpiresAt: in(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		if got := sent(t, s, user); got != user+"-1" {
			t.Fatalf("%s is called with %q", user, got)
		}
	}
	reads.Store(0)
	for range 100 {
		sent(t, s, "ann")
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("100 calls read the database %d times", n)
	}
	if err := s.tokens.Set(t.Context(), "bob", "custom", &Token{AccessToken: "bob-2", ExpiresAt: in(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if got := sent(t, s, "ann"); got != "ann-1" || reads.Load() != 0 {
		t.Fatalf("another user's new token cost this one %d reads (%q)", reads.Load(), got)
	}
	if got := sent(t, s, "bob"); got != "bob-2" {
		t.Fatalf("the new token does not count at once: %q", got)
	}
	if err := s.Revoke(t.Context(), s.serverAuth("app", "srv"), "ann", "app", "srv"); err != nil {
		t.Fatal(err)
	}
	if got := sent(t, s, "ann"); got != "" {
		t.Fatalf("a user who signed out is still called with %q", got)
	}
	if err := s.tokens.db.Exec("DELETE FROM credentials").Error; err != nil {
		t.Fatal(err)
	}
	if got := sent(t, s, "bob"); got != "" {
		t.Fatalf("a token deleted by other means is still sent: %q", got)
	}
}

func TestTokens_AreReadFromTheDatabaseWhenItsChangesAreNotFollowed(t *testing.T) {
	s := newTestService(t)
	for _, tok := range []string{"one", "two"} {
		if err := s.tokens.Set(t.Context(), "u", "p", &Token{AccessToken: tok}); err != nil {
			t.Fatal(err)
		}
		if got, err := s.tokens.Get(t.Context(), "u", "p"); err != nil || got.AccessToken != tok {
			t.Fatalf("%+v, %v", got, err)
		}
	}
	if _, kept := s.tokens.known.Get(tokenKey("u", "p"), db.KeyVersion(tableTokens, "u")); kept {
		t.Fatal("a token was kept although nothing says when it changes")
	}
}

func TestRenewal_ManyCallsSpendTheRefreshTokenOnce(t *testing.T) {
	s, _ := trackedService(t)
	var asked atomic.Int64
	s.SetServerAuthLookup(signInServer(t, func(w http.ResponseWriter, _ *http.Request) {
		if asked.Add(1) > 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		time.Sleep(50 * time.Millisecond)
		_, _ = w.Write([]byte(`{"access_token":"new","refresh_token":"r2","expires_in":3600}`))
	}))
	if err := s.tokens.Set(t.Context(), "u", "custom", &Token{AccessToken: "old", RefreshToken: "r1", ExpiresAt: 1}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if ac, _, err := s.ResolveAuth(t.Context(), "u", "app", "mcp", "mcp_srv__do"); err != nil || ac == nil || ac.Token != "new" {
				t.Errorf("called with %+v, %v", ac, err)
			}
		})
	}
	wg.Wait()
	if n := asked.Load(); n != 1 {
		t.Fatalf("the refresh token was spent %d times", n)
	}
}

func TestRenewal_ACallDoesNotWaitWhileTheTokenIsGood(t *testing.T) {
	s, _ := trackedService(t)
	release := make(chan struct{})
	s.SetServerAuthLookup(signInServer(t, func(w http.ResponseWriter, _ *http.Request) {
		<-release
		_, _ = w.Write([]byte(`{"access_token":"new","expires_in":3600}`))
	}))
	if err := s.tokens.Set(t.Context(), "u", "custom", &Token{AccessToken: "old", RefreshToken: "r1", ExpiresAt: in(3 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	ctx, end := context.WithCancel(t.Context())
	if ac, _, err := s.ResolveAuth(ctx, "u", "app", "mcp", "mcp_srv__do"); err != nil || ac == nil || ac.Token != "old" {
		t.Fatalf("%+v, %v", ac, err)
	}
	end()
	close(release)
	for deadline := time.Now().Add(5 * time.Second); sent(t, s, "u") != "new"; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the renewal stopped with the call that started it")
		}
	}
	if tok, _ := s.tokens.Get(t.Context(), "u", "custom"); tok.RefreshToken != "r1" {
		t.Fatalf("the refresh token that is still good was lost: %+v", tok)
	}
}

func TestRenewal_NeverUndoesASignOutOrANewSignIn(t *testing.T) {
	for want, during := range map[string]func(*Service) error{
		"": func(s *Service) error { return s.tokens.Delete(context.Background(), "u", "custom") },
		"other account": func(s *Service) error {
			return s.tokens.Set(context.Background(), "u", "custom", &Token{AccessToken: "other account", ExpiresAt: in(time.Hour)})
		},
	} {
		t.Run("then "+want, func(t *testing.T) {
			s, _ := trackedService(t)
			s.SetServerAuthLookup(signInServer(t, func(w http.ResponseWriter, _ *http.Request) {
				if err := during(s); err != nil {
					t.Error(err)
				}
				_, _ = w.Write([]byte(`{"access_token":"renewed","refresh_token":"r2","expires_in":3600}`))
			}))
			if err := s.tokens.Set(t.Context(), "u", "custom", &Token{AccessToken: "old", RefreshToken: "r1", ExpiresAt: 1}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if got := sent(t, s, "u"); got != want {
					t.Fatalf("called with %q", got)
				}
			}
		})
	}
}

func TestRenewal_AnotherInstanceDidItFirst(t *testing.T) {
	s, _ := trackedService(t)
	s.SetServerAuthLookup(signInServer(t, func(w http.ResponseWriter, _ *http.Request) {
		if err := s.tokens.Set(context.Background(), "u", "custom", &Token{AccessToken: "theirs", RefreshToken: "r2", ExpiresAt: in(time.Hour)}); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
	}))
	if err := s.tokens.Set(t.Context(), "u", "custom", &Token{AccessToken: "old", RefreshToken: "r1", ExpiresAt: 1}); err != nil {
		t.Fatal(err)
	}
	if got := sent(t, s, "u"); got != "theirs" {
		t.Fatalf("called with %q", got)
	}
}

func TestRenewal_TwoInstancesSpendTheRefreshTokenOnce(t *testing.T) {
	a, _ := trackedService(t)
	b := NewService(a.tokens.db, a.tokens.sealer)
	var asked atomic.Int64
	server := signInServer(t, func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(`{"access_token":"new","refresh_token":"r2","expires_in":3600}`))
	})
	a.SetServerAuthLookup(server)
	b.SetServerAuthLookup(server)
	if err := a.tokens.Set(t.Context(), "u", "custom", &Token{AccessToken: "old", RefreshToken: "r1", ExpiresAt: 1}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, s := range []*Service{a, b, a, b} {
		wg.Go(func() {
			if ac, _, err := s.ResolveAuth(t.Context(), "u", "app", "mcp", "mcp_srv__do"); err != nil || ac == nil || ac.Token != "new" {
				t.Errorf("called with %+v, %v", ac, err)
			}
		})
	}
	wg.Wait()
	if n := asked.Load(); n != 1 {
		t.Fatalf("the refresh token was spent %d times", n)
	}
}

func TestRenewal_AFailureOrAStoppedInstanceDoesNotBlockTheNextOne(t *testing.T) {
	s, _ := trackedService(t)
	var failing atomic.Bool
	failing.Store(true)
	s.SetServerAuthLookup(signInServer(t, func(w http.ResponseWriter, _ *http.Request) {
		if failing.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"new","refresh_token":"r2","expires_in":3600}`))
	}))
	expired := &Token{AccessToken: "old", RefreshToken: "r1", ExpiresAt: 1}
	if err := s.tokens.Set(t.Context(), "u", "custom", expired); err != nil {
		t.Fatal(err)
	}
	if got := sent(t, s, "u"); got != "" {
		t.Fatalf("called with %q", got)
	}
	failing.Store(false)
	if got := sent(t, s, "u"); got != "new" {
		t.Fatalf("after a failure: %q", got)
	}

	if err := s.tokens.Set(t.Context(), "u", "custom", expired); err != nil {
		t.Fatal(err)
	}
	_, sealed, _ := s.tokens.read(t.Context(), "u", "custom")
	if mine, err := s.tokens.claim(t.Context(), "u", "custom", sealed, -time.Second); err != nil || !mine {
		t.Fatal(mine, err)
	}
	if got := sent(t, s, "u"); got != "new" {
		t.Fatalf("after an instance stopped: %q", got)
	}
}

func TestDiscovery_WhatIsKnownIsServedWhileItIsAskedAgain(t *testing.T) {
	var down atomic.Bool
	var asked atomic.Int64
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if down.Load() || r.URL.Path != "/.well-known/oauth-authorization-server" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":%q,"token_endpoint":%q}`, srv.URL, srv.URL+"/a", srv.URL+"/t")
	}))
	t.Cleanup(srv.Close)
	d := newDiscoverer()
	d.client = srv.Client()
	if _, err := d.discover(t.Context(), srv.URL); err != nil {
		t.Fatal(err)
	}
	down.Store(true)
	d.ttl = 0
	before := asked.Load()
	auth, err := d.discover(t.Context(), srv.URL)
	if err != nil || auth.meta.TokenEndpoint != srv.URL+"/t" {
		t.Fatalf("%+v, %v", auth, err)
	}
	for deadline := time.Now().Add(5 * time.Second); asked.Load() == before; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the server is not asked again")
		}
	}
}

func TestRenewal_AnAnswerWithNoTokenAsksToSignInAgain(t *testing.T) {
	s, _ := trackedService(t)
	s.SetServerAuthLookup(signInServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"token_type":"Bearer","expires_in":3600}`))
	}))
	if err := s.tokens.Set(t.Context(), "u", "custom", &Token{AccessToken: "old", RefreshToken: "r1", ExpiresAt: 1}); err != nil {
		t.Fatal(err)
	}
	if ac, challenge, err := s.ResolveAuth(t.Context(), "u", "app", "mcp", "mcp_srv__do"); err != nil || ac != nil || challenge == nil {
		t.Fatalf("%+v, %+v, %v", ac, challenge, err)
	}
}
