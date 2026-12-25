package db

import (
	"database/sql"
	"path/filepath"
	"testing"

	"gorm.io/gorm"
)

func TestKeyVersion_AWriteMovesItsKeyAndAnUnnamedOneMovesAll(t *testing.T) {
	WatchKeys("keyed_rows", "owner")
	g, err := Open(Options{Driver: DriverSQLite, DSN: filepath.Join(t.TempDir(), "k.db"), LogLevel: "silent"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Exec("CREATE TABLE keyed_rows (owner text, name text)").Error; err != nil {
		t.Fatal(err)
	}
	ann, bob := KeyVersion("keyed_rows", "ann"), KeyVersion("keyed_rows", "bob")
	if err := WriteKey(g, "keyed_rows", "ann", func(tx *gorm.DB) error {
		return tx.Exec("UPDATE keyed_rows SET name = 'x' WHERE owner = 'ann'").Error
	}); err != nil {
		t.Fatal(err)
	}
	if KeyVersion("keyed_rows", "ann") == ann || KeyVersion("keyed_rows", "bob") != bob {
		t.Fatal("a write to ann's rows moves ann's version alone")
	}
	ann = KeyVersion("keyed_rows", "ann")
	if err := g.Exec("DELETE FROM keyed_rows").Error; err != nil {
		t.Fatal(err)
	}
	if KeyVersion("keyed_rows", "ann") == ann || KeyVersion("keyed_rows", "bob") == bob {
		t.Fatal("a write that names no key moves every version")
	}
}

// The writes come from a plain connection, as another instance's do: only the change feed can tell of them.
func TestKeyVersion_FollowsAnotherInstance(t *testing.T) {
	dsn := freshPostgres(t)
	WatchKeys("keyed_feed", "owner")
	g, err := Open(Options{Driver: DriverPostgres, DSN: dsn, LogLevel: "silent"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Exec("CREATE TABLE keyed_feed (owner text, name text)").Error; err != nil {
		t.Fatal(err)
	}
	TrustAbsence(g)
	other, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	bob := KeyVersion("keyed_feed", "bob")
	for _, write := range []string{
		"INSERT INTO keyed_feed VALUES ('ann', 'x')",
		"UPDATE keyed_feed SET name = 'y' WHERE owner = 'ann'",
		"DELETE FROM keyed_feed WHERE owner = 'ann'",
	} {
		ann := KeyVersion("keyed_feed", "ann")
		if _, err := other.Exec(write); err != nil {
			t.Fatal(err)
		}
		eventually(t, write, func() bool { return KeyVersion("keyed_feed", "ann") != ann })
	}
	if KeyVersion("keyed_feed", "bob") != bob {
		t.Fatal("ann's changes moved bob's version")
	}
}
