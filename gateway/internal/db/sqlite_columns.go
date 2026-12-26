package db

import (
	"context"
	"fmt"
	"strings"
)

// sqliteColumns are columns added after the SQLite schema was first created.
// SQLite has no ADD COLUMN IF NOT EXISTS, so each is added when missing.
var sqliteColumns = []struct{ table, column, decl string }{
	{"gateway_models", "pricing_source", "TEXT NOT NULL DEFAULT 'auto'"},
	{"gateway_models", "markup_percent", "REAL"},
	{"gateway_usage_events", "upstream_cost_usd", "REAL NOT NULL DEFAULT 0"},
	{"gateway_models", "price_tiers", "TEXT NOT NULL DEFAULT '[]'"},
	{"gateway_models", "cost_per_web_search", "REAL NOT NULL DEFAULT 0"},
	{"gateway_models", "cost_per_image", "REAL NOT NULL DEFAULT 0"},
	{"gateway_usage_events", "trace_id", "TEXT"},
	{"gateway_usage_events", "parent_span_id", "TEXT"},
	{"gateway_trace_spans", "user_id", "TEXT"},
	{"gateway_trace_spans", "events", "TEXT"},
	{"gateway_usage_events", "client_version", "TEXT"},
	{"gateway_usage_events", "experiment", "TEXT"},
	{"gateway_usage_events", "variant", "TEXT"},
	{"gateway_eval_runs", "from_message", "INTEGER NOT NULL DEFAULT 1"},
	{"gateway_eval_results", "message_durations", "TEXT NOT NULL DEFAULT '[]'"},
	{"gateway_failure_states", "fix_ref", "TEXT NOT NULL DEFAULT ''"},
	{"gateway_usage_events", "usage_source", "TEXT NOT NULL DEFAULT 'provider'"},
	{"gateway_credential_categories", "first_token_timeout_ms", "INTEGER NOT NULL DEFAULT 30000"},
	{"gateway_credential_categories", "response_timeout_ms", "INTEGER NOT NULL DEFAULT 300000"},
	{"gateway_credential_categories", "race_after_ms", "INTEGER NOT NULL DEFAULT 0"},
	{"gateway_credential_categories", "max_inflight", "INTEGER NOT NULL DEFAULT 0"},
	{"gateway_credential_categories", "auth_block_s", "INTEGER NOT NULL DEFAULT 300"},
	{"gateway_credential_categories", "out_of_credit_block_s", "INTEGER NOT NULL DEFAULT 3600"},
	{"gateway_usage_events", "latency_ns", "INTEGER"},
	{"gateway_usage_events", "first_token_ns", "INTEGER"},
}

func ensureSQLiteColumns(ctx context.Context, p *Pool) error {
	for _, c := range sqliteColumns {
		rows, err := p.lite.db.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, c.table)
		if err != nil {
			return fmt.Errorf("migrations: columns of %s: %w", c.table, err)
		}
		found, exists := false, false
		for rows.Next() {
			exists = true
			var name string
			if err := rows.Scan(&name); err == nil && strings.EqualFold(name, c.column) {
				found = true
			}
		}
		rows.Close()
		if found || !exists {
			continue
		}
		if _, err := p.lite.db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, c.table, c.column, c.decl)); err != nil {
			return fmt.Errorf("migrations: add %s.%s: %w", c.table, c.column, err)
		}
	}
	return nil
}
