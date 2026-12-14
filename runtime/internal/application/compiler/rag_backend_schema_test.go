package compiler_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const ragBackendHead = `schema_version: 1
app:
  app_id: rag-backend-shape
  name: RAG Backend Shape
  version: "0.1.0"
  description: probe
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    system_prompt: hi
    brain:
      provider: ollama
      model: qwen2.5:3b
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
tools:
  modules:
    rag:
      config:
`

func compileRagBackend(t *testing.T, backendType string) []string {
	t.Helper()
	dir := t.TempDir()
	body := ragBackendHead + "        backend:\n          type: " + backendType + "\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := newCompilerForFixtures(t).Compile(dir)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	var msgs []string
	for _, d := range res.Diagnostics.Errors() {
		msgs = append(msgs, d.Message)
	}
	return msgs
}

// "memory" is reserved in rag.Backend's own JSON Schema but never
// implemented (newBackend's default case explicitly refuses it) - it used
// to compile and install clean, then fail every knowledge-base tool call at
// runtime with "backend not supported". The compiler's generic
// config-vs-schema check (validate.CheckConfig) now catches it because the
// schema's enum no longer lists it.
func TestRagBackend_MemoryIsRefused(t *testing.T) {
	msgs := compileRagBackend(t, "memory")
	for _, m := range msgs {
		if strings.Contains(m, "not in enum") {
			return
		}
	}
	t.Fatalf(`backend type "memory" must be refused, got: %v`, msgs)
}

// Every alias newBackend's switch actually accepts must compile clean - the
// schema's enum used to only list the 3 canonical names, so a perfectly
// working `type: postgres` (or elastic/es/pg/postgresql) was rejected by
// the same generic check as a false positive.
func TestRagBackend_RealAliasesStillCompile(t *testing.T) {
	for _, typ := range []string{"qdrant", "pgvector", "postgres", "postgresql", "pg", "elasticsearch", "elastic", "es"} {
		t.Run(typ, func(t *testing.T) {
			if msgs := compileRagBackend(t, typ); len(msgs) > 0 {
				t.Fatalf("backend type %q is real and must compile clean, got: %v", typ, msgs)
			}
		})
	}
}
