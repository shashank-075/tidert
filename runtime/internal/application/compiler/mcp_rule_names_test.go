package compiler_test

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
)

func TestMCPRuleNamingTheFullToolNameIsWarned(t *testing.T) {
	body := `schema_version: 1
app:
  app_id: rules
  name: Rules
  version: "0.1.0"
runtime:
  mode: conversation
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
    grant:
      - module: mcp
        tools: [get_order]
    approve:
      - module: mcp
        tools: [mcp_shop__refund_order, refund_order]
      - module: mcp
        actions: [mcp_shop.cancel_order]
    deny:
      - module: mcp
        tools: [mcp_shop.delete_customer]
    hidden_actions:
      - module: memory
        tools: [remember]
`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := newCompilerForFixtures(t).Compile(dir)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if errs := res.Diagnostics.Errors(); len(errs) > 0 {
		t.Fatalf("the app must compile: %v", errs)
	}
	var got []string
	for _, d := range res.Diagnostics.ByCode(diagnostic.CodeRuleToolNeverMatches) {
		if d.Severity != diagnostic.SeverityWarning {
			t.Errorf("%s is reported as an error, not a warning", d.Path)
		}
		got = append(got, d.Path+" "+d.Message)
	}
	sort.Strings(got)
	want := []string{
		"tools.capabilities.approve.0.tools.0 ",
		"tools.capabilities.approve.1.actions.0 ",
		"tools.capabilities.deny.0.tools.0 ",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d warnings %v, want %d", len(got), got, len(want))
	}
	for i, w := range want {
		if !strings.HasPrefix(got[i], w) {
			t.Fatalf("warning %d: got %q, want path %q", i, got[i], w)
		}
	}
	for _, g := range got {
		if !strings.Contains(g, "never matches") {
			t.Fatalf("the message must say the rule never matches: %q", g)
		}
	}
	if !strings.Contains(got[0], `"refund_order"`) || !strings.Contains(got[2], `"delete_customer"`) {
		t.Fatalf("the message must give the name to write: %v", got)
	}
}
