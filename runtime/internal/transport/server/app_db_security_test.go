package server

import (
	"context"
	"path/filepath"
	"testing"
)

func TestAppDB_BlocksAttachVacuumIntoAndDangerousPragmas(t *testing.T) {
	home := t.TempDir()
	secretDB := filepath.Join(t.TempDir(), "tide.db")
	db, err := openAppDB(home)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, err := runOnAppDB(ctx, db, "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT)", nil); err != nil {
		t.Fatalf("create table failed: %v", err)
	}
	if _, err := runOnAppDB(ctx, db, "INSERT INTO notes (body) VALUES (?)", []any{"hello"}); err != nil {
		t.Fatalf("insert failed: %v", err)
	}
	res, err := runOnAppDB(ctx, db, "SELECT body FROM notes", nil)
	if err != nil || len(res.Rows) != 1 {
		t.Fatalf("select failed: err=%v rows=%v", err, res)
	}

	for _, forbidden := range []string{
		"ATTACH DATABASE '" + secretDB + "' AS stolen",
		"/* comment */ attach '" + secretDB + "' as s",
		"VACUUM INTO '" + filepath.Join(t.TempDir(), "dump.sqlite") + "'",
		"SELECT load_extension('/tmp/evil.so')",
		"PRAGMA writable_schema = ON",
		"PRAGMA trusted_schema = 1",
		"PRAGMA database_list",
	} {
		if _, err := runOnAppDB(ctx, db, forbidden, nil); err == nil {
			t.Fatalf("forbidden SQL %q succeeded on app database", forbidden)
		}
	}
}
