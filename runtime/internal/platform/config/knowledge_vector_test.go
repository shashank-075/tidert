package config

import (
	"strings"
	"testing"
)

func TestValidate_KnowledgePostgresNeedsAPostgresDatabase(t *testing.T) {
	cfg := LocalDefaults()
	cfg.Database.Driver = "sqlite"
	cfg.Knowledge.Vector = VectorStore{Type: "postgres"}
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "knowledge.vector") {
		t.Fatalf("postgres vectors on a sqlite runtime with no dsn must be refused at start, got %v", err)
	}
	cfg.Knowledge.Vector.DSN = "postgres://u@db/x"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("with its own dsn it is fine: %v", err)
	}
	cfg.Knowledge.Vector = VectorStore{Type: "postgres"}
	cfg.Database.Driver = "postgres"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("on a postgres runtime it reuses the database: %v", err)
	}
	cfg.Knowledge.Vector = VectorStore{Type: "qdrnt"}
	if err := cfg.Validate(); err == nil {
		t.Fatal("an unknown type must be refused at start")
	}
}
