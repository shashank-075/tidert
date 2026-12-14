package server

import (
	"strings"

	"github.com/tidert/tidert/runtime/internal/platform/config"
)

// knowledgeBackend is the rag backend config for the runtime's vector store,
// or nil when none is set. A postgres store with no DSN uses the runtime's own
// database when that is Postgres.
func knowledgeBackend(cfg *config.Config) map[string]any {
	if cfg == nil {
		return nil
	}
	v := cfg.Knowledge.Vector
	kind := strings.ToLower(strings.TrimSpace(v.Type))
	if kind == "" {
		return nil
	}
	dsn := strings.TrimSpace(v.DSN)
	if dsn == "" && isPostgresStore(kind) && isPostgresStore(strings.ToLower(cfg.Database.Driver)) {
		dsn = cfg.Database.DSN
	}
	out := map[string]any{"type": kind}
	for k, val := range map[string]string{"url": v.URL, "api_key": v.APIKey, "dsn": dsn, "index_name": v.IndexName} {
		if strings.TrimSpace(val) != "" {
			out[k] = val
		}
	}
	return out
}

func isPostgresStore(kind string) bool {
	switch kind {
	case "postgres", "postgresql", "pg", "pgvector":
		return true
	}
	return false
}

// withKnowledgeBackend gives a rag module config the runtime's vector store
// when the app names none of its own.
func withKnowledgeBackend(cfg map[string]any, backend map[string]any) map[string]any {
	if backend == nil {
		return cfg
	}
	if _, own := cfg["backend"]; own {
		return cfg
	}
	out := make(map[string]any, len(cfg)+1)
	for k, v := range cfg {
		out[k] = v
	}
	out["backend"] = backend
	return out
}
