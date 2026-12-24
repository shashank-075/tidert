package db_test

import (
	"context"
	"testing"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/db/dbtest"
)

// The gateway and gateway-modal share one database. Two pools of the default
// size must leave room on the server, stock PostgreSQL's 100 included.
func TestPool_TheSizeFollowsTheSettingOrTheServer(t *testing.T) {
	if dbtest.Dialect() == "sqlite" {
		t.Skip("SQLite has no connection limit")
	}
	ctx := context.Background()
	dsn := dbtest.DSN(t)
	open := func(asked int32) *db.Pool {
		t.Helper()
		pool, err := db.NewSized(ctx, dsn, asked)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	asked := open(7)
	if got := asked.Postgres().Config().MaxConns; got != 7 {
		t.Fatalf("asked 7 connections, the pool may open %d", got)
	}
	var accepted int32
	if err := asked.QueryRow(ctx, `SELECT current_setting('max_connections')::int`).Scan(&accepted); err != nil {
		t.Fatal(err)
	}
	chosen := open(0).Postgres().Config().MaxConns
	if chosen < 1 || chosen*2 >= accepted {
		t.Fatalf("the server accepts %d connections, two services may open %d each", accepted, chosen)
	}
}
