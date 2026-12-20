package messagenorm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/rs/zerolog/log"
)

// DBQuerier is the minimal interface the loader needs from the
// pgxpool.Pool. Defining it here (instead of importing the db pkg)
// keeps messagenorm a leaf package — tests can drive the loader with
// an in-memory stub.
type DBQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (DBRows, error)
}

// DBRows is the minimal iterator surface we use.
type DBRows interface {
	Next() bool
	Scan(dest ...any) error
	Close()
	Err() error
}

// QuirkRow is the in-memory representation of one gateway_provider_quirks
// row, post-decode.
type QuirkRow struct {
	ID           string
	ProviderSlug string
	Template     string
	Params       map[string]any
	Priority     int
	Enabled      bool
	Description  string
}

// LoadDBQuirks reads every enabled row from gateway_provider_quirks,
// groups by provider, builds Rule chains via the templates, and
// installs them ON TOP of the built-in chain (preserving built-in
// order; custom rules append after, sorted by priority).
//
// Idempotent: safe to call any number of times. Each call replaces
// the previous DB-derived chain entirely, so removed rows disappear.
//
// Call site: gateway boot (after migrations) + cluster_sync NOTIFY
// listener on "quirk:*" payloads.
func LoadDBQuirks(ctx context.Context, db DBQuerier) error {
	if db == nil {
		return nil
	}
	rows, err := db.Query(ctx, `
		SELECT id::text, provider_slug, rule_template,
		       COALESCE(params, '{}'::jsonb),
		       priority, enabled, COALESCE(description, '')
		FROM gateway_provider_quirks
		WHERE enabled = true
		ORDER BY provider_slug, priority, id
	`)
	if err != nil {
		return fmt.Errorf("messagenorm: query db quirks: %w", err)
	}
	defer rows.Close()

	// Group by provider while we walk.
	byProvider := map[ProviderID][]QuirkRow{}
	for rows.Next() {
		var q QuirkRow
		var paramsBytes []byte
		if err := rows.Scan(&q.ID, &q.ProviderSlug, &q.Template, &paramsBytes,
			&q.Priority, &q.Enabled, &q.Description); err != nil {
			log.Warn().Err(err).Msg("messagenorm: scan quirk row")
			continue
		}
		if len(paramsBytes) > 0 {
			if err := json.Unmarshal(paramsBytes, &q.Params); err != nil {
				log.Warn().Err(err).Str("quirk_id", q.ID).Msg("messagenorm: parse quirk params")
				continue
			}
		}
		pid := ParseProvider(strings.ToLower(q.ProviderSlug))
		byProvider[pid] = append(byProvider[pid], q)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("messagenorm: iterate quirks: %w", err)
	}

	// Build a fresh combined chain per provider: built-in + custom.
	// We start from the built-in chain currently installed (captured
	// at boot) and append the DB rules. The built-in baseline is
	// stored as the FIRST atomic.Pointer snapshot taken at init; we
	// keep a separate copy in `builtinByProvider` for re-merge.
	for pid, quirks := range byProvider {
		// Sort by priority (already done by SQL but be defensive).
		sort.SliceStable(quirks, func(i, j int) bool {
			return quirks[i].Priority < quirks[j].Priority
		})
		extra := make([]Rule, 0, len(quirks))
		for _, q := range quirks {
			r, perr := buildRuleFromTemplate(q)
			if perr != nil {
				log.Warn().Err(perr).
					Str("quirk_id", q.ID).
					Str("template", q.Template).
					Msg("messagenorm: skip invalid quirk")
				continue
			}
			extra = append(extra, r)
		}
		// Merge: built-in + custom.
		merged := append([]Rule{}, builtinByProvider[pid]...)
		merged = append(merged, extra...)
		registry.provider[pid].Store(&merged)
	}

	// Providers absent from the DB get their built-in chain restored
	// (in case a previous call had added custom rules that were since
	// deleted).
	for i, builtins := range builtinByProvider {
		pid := ProviderID(i)
		if _, hasCustom := byProvider[pid]; hasCustom {
			continue
		}
		cp := append([]Rule{}, builtins...)
		registry.provider[pid].Store(&cp)
	}

	log.Info().Int("providers", len(byProvider)).Msg("messagenorm: db quirks reloaded")
	return nil
}

// builtinByProvider snapshots the built-in chain installed at boot.
// init() captures this AFTER rules_*.go init() runs (Go runs init
// in lexical file order; we exploit that by naming this file
// "dbquirks.go" which is alphabetically after "init.go" and all
// "rules_*.go" files).
var builtinByProvider [numProviders][]Rule

func init() {
	for i := 0; i < int(numProviders); i++ {
		if p := registry.provider[i].Load(); p != nil {
			cp := make([]Rule, len(*p))
			copy(cp, *p)
			builtinByProvider[i] = cp
		}
	}
}

func ValidateQuirkRow(q QuirkRow) error {
	_, err := buildRuleFromTemplate(q)
	return err
}

func buildRuleFromTemplate(q QuirkRow) (Rule, error) {
	switch q.Template {
	case "strip_param":
		return newStripParamRule(q)
	case "rename_param":
		return newRenameParamRule(q)
	case "add_header":
		return newAddHeaderRule(q)
	case "force_field_value":
		return newForceFieldValueRule(q)
	case "strip_tool_call_field":
		return newStripToolCallFieldRule(q)
	}
	return Rule{}, errors.New("unknown template: " + q.Template)
}
