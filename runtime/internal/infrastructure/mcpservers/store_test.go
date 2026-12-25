package mcpservers

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	gdb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := gdb.AutoMigrate(&models.ManagedMCPServer{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sealer, err := mcpoauth.NewSealer(filepath.Join(t.TempDir(), "test.key"))
	if err != nil {
		t.Fatalf("sealer: %v", err)
	}
	return NewStore(gdb, sealer)
}

func TestInstallListGetRedaction(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	srv, err := s.Install(ctx, "user-A", Spec{
		ServerID: "GitHub", DisplayName: "GitHub", Source: "catalog", Transport: "stdio",
		Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-github"},
		Secrets:  map[string]string{"GITHUB_PERSONAL_ACCESS_TOKEN": "ghp_secret_value"},
		AuthType: "token", Package: "@modelcontextprotocol/server-github",
	})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if srv.ServerID != "github" {
		t.Fatalf("server_id=%q want github", srv.ServerID)
	}
	if srv.ID == "" || srv.CreatedAt.IsZero() {
		t.Fatalf("missing id/timestamps: %+v", srv)
	}
	if len(srv.SecretKeys) != 1 || srv.SecretKeys[0] != "GITHUB_PERSONAL_ACCESS_TOKEN" {
		t.Fatalf("secret_keys=%v", srv.SecretKeys)
	}

	list, err := s.List(ctx, "user-A")
	if err != nil || len(list) != 1 {
		t.Fatalf("list=%d err=%v", len(list), err)
	}

	got, found, err := s.Get(ctx, "user-A", "github")
	if err != nil || !found {
		t.Fatalf("get found=%v err=%v", found, err)
	}
	if got.Command != "npx" {
		t.Fatalf("command=%q", got.Command)
	}
}

func TestRevealUnsealsSecrets(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.Install(ctx, "user-A", Spec{
		ServerID: "mail", Transport: "stdio", Command: "npx", Args: []string{"-y", "mcp-mail-server"},
		Env:     map[string]string{"SMTP_HOST": "smtp.example.com"},
		Secrets: map[string]string{"EMAIL_PASS": "p@ss-w0rd"},
	}); err != nil {
		t.Fatalf("install: %v", err)
	}
	view, secrets, found, err := s.Reveal(ctx, "user-A", "mail")
	if err != nil || !found {
		t.Fatalf("reveal found=%v err=%v", found, err)
	}
	if secrets["EMAIL_PASS"] != "p@ss-w0rd" {
		t.Fatalf("revealed secret mismatch: %v", secrets)
	}
	if view.Env["SMTP_HOST"] != "smtp.example.com" {
		t.Fatalf("non-secret env lost: %v", view.Env)
	}
	if len(view.SecretKeys) != 1 || view.SecretKeys[0] != "EMAIL_PASS" {
		t.Fatalf("secret_keys=%v", view.SecretKeys)
	}
}

func TestUpdateRotatesSecret(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	first, _ := s.Install(ctx, "user-A", Spec{
		ServerID: "github", Transport: "stdio", Command: "npx",
		Secrets: map[string]string{"GITHUB_PERSONAL_ACCESS_TOKEN": "old"},
	})
	newName := "GitHub prod"
	newSecrets := map[string]string{"GITHUB_PERSONAL_ACCESS_TOKEN": "rotated"}
	upd, err := s.Update(ctx, "user-A", "github", Patch{DisplayName: &newName, Secrets: &newSecrets})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if upd.DisplayName != "GitHub prod" {
		t.Fatalf("display_name=%q", upd.DisplayName)
	}
	if upd.UpdatedAt.Before(first.UpdatedAt) {
		t.Fatalf("updated_at went backwards")
	}
	_, secrets, _, _ := s.Reveal(ctx, "user-A", "github")
	if secrets["GITHUB_PERSONAL_ACCESS_TOKEN"] != "rotated" {
		t.Fatalf("secret not rotated: %v", secrets)
	}
}

func TestConflictAndIsolationAndValidation(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	base := Spec{ServerID: "github", Transport: "stdio", Command: "npx"}
	if _, err := s.Install(ctx, "user-A", base); err != nil {
		t.Fatalf("install: %v", err)
	}
	if _, err := s.Install(ctx, "user-A", base); !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
	if _, err := s.Install(ctx, "user-B", base); err != nil {
		t.Fatalf("isolation install: %v", err)
	}
	if list, _ := s.List(ctx, "user-A"); len(list) != 1 {
		t.Fatalf("user-A list=%d want 1", len(list))
	}
	if _, err := s.Install(ctx, "user-A", Spec{ServerID: "Bad Id!", Command: "x"}); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("want ErrInvalidID, got %v", err)
	}
	if _, err := s.Install(ctx, "user-A", Spec{ServerID: "nocmd", Transport: "stdio"}); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("want ErrInvalidSpec, got %v", err)
	}
	if err := s.Delete(ctx, "user-A", "github"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := s.Delete(ctx, "user-A", "github"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

// trackedStore runs on a database opened as the daemon opens it, and counts what it reads.
func trackedStore(tb testing.TB) (*Store, *atomic.Int64) {
	tb.Helper()
	WatchTables()
	conn, err := db.Open(db.Options{Driver: db.DriverSQLite, DSN: filepath.Join(tb.TempDir(), "t.db"), LogLevel: "silent"}, nil)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if sqlDB, err := conn.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := conn.AutoMigrate(&models.ManagedMCPServer{}); err != nil {
		tb.Fatal(err)
	}
	reads := new(atomic.Int64)
	if err := conn.Callback().Query().After("gorm:query").Register("test:reads", func(*gorm.DB) { reads.Add(1) }); err != nil {
		tb.Fatal(err)
	}
	sealer, err := mcpoauth.NewSealer(filepath.Join(tb.TempDir(), "test.key"))
	if err != nil {
		tb.Fatal(err)
	}
	return NewStore(conn, sealer), reads
}

func secretOf(t *testing.T, s *Store, user string) string {
	t.Helper()
	_, secrets, _, err := s.Reveal(t.Context(), user, "shop")
	if err != nil {
		t.Fatal(err)
	}
	return secrets["KEY"]
}

func TestInstalledServers_ACallReadsNoDatabaseAndAChangeCountsAtOnce(t *testing.T) {
	s, reads := trackedStore(t)
	for _, user := range []string{"ann", "bob"} {
		if _, err := s.Install(t.Context(), user, Spec{ServerID: "shop", Transport: "stdio", Command: "npx", Secrets: map[string]string{"KEY": user + "-1"}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []string{"ann", "bob", "nobody"} {
		secretOf(t, s, user)
	}
	before := reads.Load()
	for range 10 {
		if a, b, n := secretOf(t, s, "ann"), secretOf(t, s, "bob"), secretOf(t, s, "nobody"); a != "ann-1" || b != "bob-1" || n != "" {
			t.Fatalf("each user has their own secret: %q %q %q", a, b, n)
		}
		if list, err := s.List(t.Context(), "ann"); err != nil || len(list) != 1 {
			t.Fatalf("%v %v", list, err)
		}
	}
	if n := reads.Load() - before; n != 0 {
		t.Fatalf("%d reads of the database for servers that did not change", n)
	}

	if _, err := s.Update(t.Context(), "ann", "shop", Patch{Secrets: &map[string]string{"KEY": "ann-2"}}); err != nil {
		t.Fatal(err)
	}
	if got := secretOf(t, s, "ann"); got != "ann-2" {
		t.Fatalf("a changed secret counts at once, got %q", got)
	}
	if err := s.Delete(t.Context(), "ann", "shop"); err != nil {
		t.Fatal(err)
	}
	if got := secretOf(t, s, "ann"); got != "" {
		t.Fatalf("a removed server keeps no secret, got %q", got)
	}
	if _, err := s.Install(t.Context(), "nobody", Spec{ServerID: "shop", Transport: "stdio", Command: "npx", Secrets: map[string]string{"KEY": "new"}}); err != nil {
		t.Fatal(err)
	}
	if got := secretOf(t, s, "nobody"); got != "new" {
		t.Fatalf("a first server is seen at once, got %q", got)
	}
}

func TestInstalledServers_WhatAReaderChangesStaysTheirs(t *testing.T) {
	s, _ := trackedStore(t)
	if _, err := s.Install(t.Context(), "ann", Spec{ServerID: "shop", Transport: "stdio", Command: "npx", Args: []string{"a"}, Env: map[string]string{"E": "1"}, Secrets: map[string]string{"KEY": "k"}}); err != nil {
		t.Fatal(err)
	}
	srv, secrets, _, err := s.Reveal(t.Context(), "ann", "shop")
	if err != nil {
		t.Fatal(err)
	}
	srv.Args[0], srv.Env["E"], secrets["KEY"] = "x", "x", "x"
	srv, secrets, _, _ = s.Reveal(t.Context(), "ann", "shop")
	if srv.Args[0] != "a" || srv.Env["E"] != "1" || secrets["KEY"] != "k" {
		t.Fatalf("what is remembered changed: %v %v", srv, secrets)
	}
}

func TestInstall_AServerWhoseToolsCannotBeNamedIsRefused(t *testing.T) {
	s := newTestStore(t)
	for _, id := range []string{"my__shop", "shop_"} {
		if _, err := s.Install(t.Context(), "ann", Spec{ServerID: id, Transport: "stdio", Command: "npx"}); !errors.Is(err, ErrInvalidID) {
			t.Errorf("%s: %v", id, err)
		}
	}
}

func BenchmarkReveal(b *testing.B) {
	s, _ := trackedStore(b)
	if _, err := s.Install(b.Context(), "ann", Spec{ServerID: "shop", Transport: "stdio", Command: "npx", Secrets: map[string]string{"KEY": "k"}}); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, _, ok, err := s.Reveal(b.Context(), "ann", "shop"); err != nil || !ok {
			b.Fatal(err)
		}
	}
}
