package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallReturnsTheCompilerWarnings(t *testing.T) {
	h := newAppMgrHarness(t)
	dir := filepath.Join(t.TempDir(), "rules")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `app:
  app_id: rules
  name: Rules
  version: "1.0.0"
agents:
  - id: main
    system_prompt: Help.
    brain:
      provider: ollama
      model: qwen2.5:3b
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
tools:
  modules:
    mcp:
      config:
        servers:
          shop:
            transport: stdio
            command: shop-mcp
  capabilities:
    default_policy: auto
    approve:
      - module: mcp
        tools: [mcp_shop__refund_order]
`
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": dir})
	if code != http.StatusOK {
		t.Fatalf("install: %d %v", code, out)
	}
	ws, _ := out["warnings"].([]any)
	found := false
	for _, w := range ws {
		if s, _ := w.(string); strings.Contains(s, "TRT-W0016") && strings.Contains(s, `"refund_order"`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("the install response must carry the rule warning: %v", out)
	}

	_, list := h.do(t, "GET", "/api/apps", "alice", nil)
	for _, item := range list["apps"].([]any) {
		if _, leaked := item.(map[string]any)["warnings"]; leaked {
			t.Fatalf("warnings belong to the install answer, not to the app: %v", item)
		}
	}
}
