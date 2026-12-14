package server

import (
	"testing"

	"github.com/tidert/tidert/runtime/internal/platform/config"
)

func TestKnowledgeBackend_ResolvesTheRuntimesVectorStore(t *testing.T) {
	cfg := &config.Config{}
	if got := knowledgeBackend(cfg); got != nil {
		t.Fatalf("no store configured: %v, want nil", got)
	}

	cfg.Database = config.Database{Driver: "postgres", DSN: "postgres://runtime/db"}
	cfg.Knowledge.Vector = config.VectorStore{Type: "postgres"}
	if got := knowledgeBackend(cfg); got["dsn"] != "postgres://runtime/db" {
		t.Fatalf("postgres with no dsn: %v, want the runtime's own database", got)
	}

	cfg.Knowledge.Vector = config.VectorStore{Type: "Qdrant", URL: "http://qdrant:6334", APIKey: "k"}
	got := knowledgeBackend(cfg)
	if got["type"] != "qdrant" || got["url"] != "http://qdrant:6334" || got["api_key"] != "k" || got["dsn"] != nil {
		t.Fatalf("qdrant: %v", got)
	}

	app := map[string]any{"top_k": 3}
	merged := withKnowledgeBackend(app, got)
	if merged["backend"] == nil || merged["top_k"] != 3 || app["backend"] != nil {
		t.Fatalf("an app with no store gets the runtime's, without its own config changed: %v / %v", merged, app)
	}
	own := map[string]any{"backend": map[string]any{"type": "elasticsearch"}}
	if b := withKnowledgeBackend(own, got)["backend"].(map[string]any); b["type"] != "elasticsearch" {
		t.Fatalf("an app's own store was replaced: %v", b)
	}
}
