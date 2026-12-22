// Package channeltestdb opens a database for the tests of the channels: Postgres when TIDE_TEST_PG_DSN is set, else SQLite.
package channeltestdb

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func Open(t testing.TB) *gorm.DB {
	t.Helper()
	config := &gorm.Config{Logger: logger.Discard}
	dsn := os.Getenv("TIDE_TEST_PG_DSN")
	if dsn == "" {
		file := filepath.Join(t.TempDir(), "channels.db")
		return opened(t, sqlite.Open(file+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"), config, 1)
	}
	schema := "channel_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	admin, err := gorm.Open(postgres.Open(dsn), config)
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.Exec("DROP SCHEMA " + schema + " CASCADE")
		if sql, err := admin.DB(); err == nil {
			_ = sql.Close()
		}
	})
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return opened(t, postgres.Open(fmt.Sprintf("%s%ssearch_path=%s", dsn, sep, schema)), config, 16)
}

func opened(t testing.TB, d gorm.Dialector, config *gorm.Config, conns int) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(d, config)
	if err != nil {
		t.Fatal(err)
	}
	sql, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sql.SetMaxOpenConns(conns)
	sql.SetMaxIdleConns(conns)
	t.Cleanup(func() { _ = sql.Close() })
	return db
}
