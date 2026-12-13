package db

import (
	"context"
	"embed"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

//go:embed embedded_migrations/*.sql
var embeddedMigrations embed.FS

//go:embed sqlite_migrations/*.sql
var sqliteMigrations embed.FS

// ApplyEmbeddedMigrations runs every .sql file in
// internal/db/embedded_migrations in lexical order, inside its own
// timeout-bounded transaction. Each .sql is expected to be idempotent
// (CREATE TABLE IF NOT EXISTS, ALTER TABLE ADD COLUMN IF NOT EXISTS,
// ON CONFLICT DO NOTHING for seed rows) so re-runs at boot are safe.
//
// Logs are info-level for "applied" and warn-level for "failed"; a
// failure aborts the boot so the operator sees the problem
// immediately rather than starting on a half-migrated schema.
func ApplyEmbeddedMigrations(ctx context.Context, p *Pool) error {
	if p == nil {
		return nil
	}
	if p.lite != nil {
		return applySQLiteMigrations(ctx, p)
	}
	entries, err := embeddedMigrations.ReadDir("embedded_migrations")
	if err != nil {
		return fmt.Errorf("migrations: read embedded dir: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		buf, err := embeddedMigrations.ReadFile("embedded_migrations/" + name)
		if err != nil {
			return fmt.Errorf("migrations: read %s: %w", name, err)
		}
		tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		started := time.Now()
		_, execErr := p.Exec(tctx, string(buf))
		cancel()
		if execErr != nil {
			log.Error().Err(execErr).Str("file", name).Msg("migration failed; gateway will refuse to start")
			return fmt.Errorf("migrations: apply %s: %w", name, execErr)
		}
		log.Info().Str("file", name).Dur("took", time.Since(started)).Msg("migration applied (idempotent)")
	}
	return nil
}

func applySQLiteMigrations(ctx context.Context, p *Pool) error {
	entries, err := sqliteMigrations.ReadDir("sqlite_migrations")
	if err != nil {
		return fmt.Errorf("migrations: read sqlite dir: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		buf, err := sqliteMigrations.ReadFile("sqlite_migrations/" + name)
		if err != nil {
			return fmt.Errorf("migrations: read %s: %w", name, err)
		}
		tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, execErr := p.lite.db.ExecContext(tctx, string(buf))
		cancel()
		if execErr != nil {
			log.Error().Err(execErr).Str("file", name).Msg("migration failed; gateway will refuse to start")
			return fmt.Errorf("migrations: apply %s: %w", name, execErr)
		}
		log.Info().Str("file", name).Str("dialect", "sqlite").Msg("migration applied (idempotent)")
		if err := ensureSQLiteColumns(ctx, p); err != nil {
			return err
		}
	}
	return nil
}
