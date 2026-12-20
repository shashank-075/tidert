// Package runtimesettings lets an extension add settings an administrator
// changes while the gateway runs. They are stored in
// gateway_runtime_settings with the core's own settings.
package runtimesettings

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Setting is one setting an extension adds.
type Setting struct {
	Key string
	// Spec describes the setting to the dashboard; its "key" is Key.
	Spec map[string]any
	// Default is shown while nothing is stored.
	Default any
	// Check returns why a value is refused, "" when it is accepted.
	Check func(value []byte) string
	// Apply makes a stored value take effect on this instance.
	Apply func(value []byte)
}

var registered []Setting

// Register adds a setting. Call it from an init function.
func Register(s Setting) { registered = append(registered, s) }

// All returns the settings added by the extensions.
func All() []Setting { return registered }

// Find returns the setting registered under key.
func Find(key string) (Setting, bool) {
	for _, s := range registered {
		if s.Key == key {
			return s, true
		}
	}
	return Setting{}, false
}

// Querier reads one row of the gateway's database.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Load applies the stored value of every registered setting. A missing or
// unreadable value leaves the current one.
func Load(ctx context.Context, q Querier) {
	for _, s := range registered {
		var raw string
		if err := q.QueryRow(ctx, `SELECT CAST(value AS TEXT) FROM gateway_runtime_settings WHERE key = $1`, s.Key).Scan(&raw); err != nil {
			continue
		}
		s.Apply([]byte(raw))
	}
}
