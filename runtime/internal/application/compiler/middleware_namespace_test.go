package compiler_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
)

func moduleMwApp(mwList string) string {
	return `schema_version: 1
app:
  app_id: mwmod
  name: MwMod
  version: "0.1.0"
agents:
  - id: main
    role: worker
    brain:
      provider: anthropic
      model: claude-sonnet-4-6
      config:
        api_key: "sk-ant-test"
    system_prompt: "hi"
    modules:
      - filesystem
tools:
  modules:
    filesystem:
      config:
        workspace: "."
      middleware:
` + mwList + `
  capabilities:
    default_policy: auto
`
}

func compileModuleMw(t *testing.T, mwList string) *diagnostic.Bag {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(moduleMwApp(mwList)), 0o644); err != nil {
		t.Fatalf("write app.yaml: %v", err)
	}
	c := newCompilerForFixtures(t)
	res, err := c.Compile(dir)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return res.Diagnostics
}

func TestModuleMiddleware_ToolCallClean(t *testing.T) {
	bag := compileModuleMw(t, "        - retry: {}\n        - dedup: {}\n        - circuit_breaker: {}\n")
	if bag.HasErrors() {
		t.Fatalf("tool-call middleware must be valid per-module, got:\n%s", formatDiags(bag))
	}
}

func TestModuleMiddleware_AppLevelRejected(t *testing.T) {
	bag := compileModuleMw(t, "        - mask_secrets: {}\n")
	if !hasCode(bag.Errors(), diagnostic.CodeUnknownMiddleware) {
		t.Fatalf("an app-level middleware per-module must error, got:\n%s", formatDiags(bag))
	}
}

func TestAppMiddleware_ToolCallRejected(t *testing.T) {
	bag := compileMiddleware(t, `  middleware:
    - retry
`)
	if !hasCode(bag.Errors(), diagnostic.CodeUnknownMiddleware) {
		t.Fatalf("a tool-call middleware on runtime.middleware must error, got:\n%s", formatDiags(bag))
	}
}

func TestModuleMiddleware_ConfigBoundsError(t *testing.T) {
	bag := compileModuleMw(t, "        - retry:\n            max_attempts: 0\n")
	if !hasCode(bag.Errors(), diagnostic.CodeOutOfRange) {
		t.Fatalf("retry.max_attempts:0 must be out of range, got:\n%s", formatDiags(bag))
	}
}

func TestModuleMiddleware_ConfigValidClean(t *testing.T) {
	bag := compileModuleMw(t, "        - retry:\n            max_attempts: 3\n        - semantic_cache:\n            similarity_threshold: 0.9\n")
	if hasCode(bag.Errors(), diagnostic.CodeOutOfRange) {
		t.Fatalf("valid middleware config must not error, got:\n%s", formatDiags(bag))
	}
}

func TestModuleMiddleware_SimilarityOutOfRange(t *testing.T) {
	bag := compileModuleMw(t, "        - semantic_cache:\n            similarity_threshold: 1.5\n")
	if !hasCode(bag.Errors(), diagnostic.CodeOutOfRange) {
		t.Fatalf("similarity_threshold:1.5 must be out of range, got:\n%s", formatDiags(bag))
	}
}

func TestAppMiddleware_ConfigBoundsError(t *testing.T) {
	bag := compileMiddleware(t, `  middleware:
    - name: response_filter
      config:
        max_length: -1
`)
	if !hasCode(bag.Errors(), diagnostic.CodeOutOfRange) {
		t.Fatalf("response_filter.max_length:-1 must be out of range, got:\n%s", formatDiags(bag))
	}
}
