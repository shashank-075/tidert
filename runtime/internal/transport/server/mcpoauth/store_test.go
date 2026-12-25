package mcpoauth

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	gdb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := gdb.AutoMigrate(&models.Credential{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sealer, err := NewSealer(filepath.Join(t.TempDir(), "server.key"))
	if err != nil {
		t.Fatalf("sealer: %v", err)
	}
	return NewStore(gdb, sealer)
}

func TestStore_SetGetDelete(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if tok, err := s.Get(ctx, "user-A", "google"); err != nil || tok != nil {
		t.Fatalf("expected (nil,nil) for missing, got (%v,%v)", tok, err)
	}

	want := &Token{AccessToken: "acc", RefreshToken: "ref", TokenType: "Bearer", ExpiresAt: 123, Scope: "drive"}
	if err := s.Set(ctx, "user-A", "google", want); err != nil {
		t.Fatalf("set: %v", err)
	}
	got, err := s.Get(ctx, "user-A", "google")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got == nil || !reflect.DeepEqual(*got, *want) {
		t.Fatalf("round-trip mismatch: got %+v want %+v", got, want)
	}

	want2 := &Token{AccessToken: "acc2", RefreshToken: "ref2"}
	if err := s.Set(ctx, "user-A", "google", want2); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got2, _ := s.Get(ctx, "user-A", "google")
	if got2 == nil || got2.AccessToken != "acc2" {
		t.Fatalf("upsert not applied: %+v", got2)
	}
	var count int64
	s.db.Model(&models.Credential{}).Where("user_id = ? AND provider = ?", "user-A", "google").Count(&count)
	if count != 1 {
		t.Fatalf("expected 1 row after upsert, got %d", count)
	}
}

func TestStore_DeleteIsScoped(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.Set(ctx, "user-A", "google", &Token{AccessToken: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(ctx, "user-B", "google", &Token{AccessToken: "b"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(ctx, "user-A", "github", &Token{AccessToken: "g"}); err != nil {
		t.Fatal(err)
	}

	if err := s.Delete(ctx, "user-A", "google"); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if tok, _ := s.Get(ctx, "user-A", "google"); tok != nil {
		t.Fatal("deleted token still present")
	}
	if tok, _ := s.Get(ctx, "user-B", "google"); tok == nil || tok.AccessToken != "b" {
		t.Fatal("other user's token was affected by delete")
	}
	if tok, _ := s.Get(ctx, "user-A", "github"); tok == nil || tok.AccessToken != "g" {
		t.Fatal("same user's other provider was affected by delete")
	}
}

func TestStore_OnlyTheTokenThatWasReadIsReplacedOnEachDatabase(t *testing.T) {
	stores := map[string]func(*testing.T) *Store{
		"sqlite": func(t *testing.T) *Store { s, _ := trackedService(t); return s.tokens },
		"postgres": func(t *testing.T) *Store {
			sealer, err := NewSealer(filepath.Join(t.TempDir(), "k"))
			if err != nil {
				t.Fatal(err)
			}
			return NewStore(freshPostgres(t), sealer)
		},
	}
	for name, open := range stores {
		t.Run(name, func(t *testing.T) {
			s, ctx := open(t), t.Context()
			does := func(what string, want bool, got bool, err error) {
				t.Helper()
				if err != nil || got != want {
					t.Fatalf("%s: %v, %v", what, got, err)
				}
			}
			if err := s.Set(ctx, "u", "p", &Token{AccessToken: "one"}); err != nil {
				t.Fatal(err)
			}
			_, one, err := s.read(ctx, "u", "p")
			if err != nil {
				t.Fatal(err)
			}
			ok, err := s.claim(ctx, "u", "p", one, time.Minute)
			does("the first claim", true, ok, err)
			ok, err = s.claim(ctx, "u", "p", one, time.Minute)
			does("a second claim", false, ok, err)
			if err := s.release(ctx, "u", "p", one); err != nil {
				t.Fatal(err)
			}
			ok, err = s.claim(ctx, "u", "p", one, time.Minute)
			does("a claim after a release", true, ok, err)
			ok, err = s.replace(ctx, "u", "p", one, &Token{AccessToken: "two"})
			does("the token that was read", true, ok, err)
			ok, err = s.replace(ctx, "u", "p", one, &Token{AccessToken: "three"})
			does("a token replaced since", false, ok, err)
			tok, two, err := s.read(ctx, "u", "p")
			if err != nil || tok.AccessToken != "two" {
				t.Fatalf("%+v, %v", tok, err)
			}
			ok, err = s.claim(ctx, "u", "p", two, time.Minute)
			does("a claim of the new token", true, ok, err)
		})
	}
}

func freshPostgres(t *testing.T) *gorm.DB {
	t.Helper()
	admin := os.Getenv("TIDE_TEST_PG_DSN")
	if admin == "" {
		t.Skip("TIDE_TEST_PG_DSN is not set")
	}
	open := func(dsn string) *gorm.DB {
		conn, err := db.Open(db.Options{Driver: db.DriverPostgres, DSN: dsn, LogLevel: "silent"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if sqlDB, err := conn.DB(); err == nil {
				_ = sqlDB.Close()
			}
		})
		return conn
	}
	root, name := open(admin), fmt.Sprintf("tokens_%d", time.Now().UnixNano())
	if err := root.Exec("CREATE DATABASE " + name).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)") })
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	conn := open(u.String())
	if err := conn.AutoMigrate(&models.Credential{}); err != nil {
		t.Fatal(err)
	}
	return conn
}
