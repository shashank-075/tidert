package dbtest

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/tidert/tidert/gateway/internal/db"
)

func Dialect() string {
	if strings.EqualFold(os.Getenv("GATEWAY_TEST_DIALECT"), "sqlite") {
		return "sqlite"
	}
	return "postgres"
}

func DSN(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	if Dialect() == "sqlite" {
		return "sqlite:" + filepath.Join(t.TempDir(), "gateway.db")
	}
	if admin := os.Getenv("GATEWAY_TEST_PG_ADMIN_DSN"); admin != "" {
		return freshDatabase(t, ctx, admin)
	}
	return container(t, ctx)
}

func Open(t *testing.T) (*db.Pool, context.Context) {
	t.Helper()
	ctx := context.Background()
	if os.Getenv("TIDE_GATEWAY_DB_MAX_CONNS") == "" {
		// Packages tested at the same time share one server, whose limit is 100 connections.
		_ = os.Setenv("TIDE_GATEWAY_DB_MAX_CONNS", "25")
	}
	pool, err := db.New(ctx, DSN(t))
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := db.ApplyEmbeddedMigrations(ctx, pool); err != nil {
		t.Fatalf("migrations: %v", err)
	}
	return pool, ctx
}

func freshDatabase(t *testing.T, ctx context.Context, admin string) string {
	t.Helper()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("admin connect: %v", err)
	}
	defer conn.Close(ctx)
	name := fmt.Sprintf("gwtest_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), admin)
		if err == nil {
			_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			_ = c.Close(context.Background())
		}
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatalf("admin dsn: %v", err)
	}
	u.Path = "/" + name
	return u.String()
}

func container(t *testing.T, ctx context.Context) string {
	t.Helper()
	c, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("gw_test"),
		tcpostgres.WithUsername("gw"),
		tcpostgres.WithPassword("gw"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).WithStartupTimeout(60*time.Second)),
	)
	if err != nil {
		t.Fatalf("postgres start: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(ctx) })
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("dsn: %v", err)
	}
	return dsn
}
