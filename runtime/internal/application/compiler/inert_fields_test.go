package compiler_test

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
)

func inertPaths(t *testing.T, runtimeExtra, agentExtra, tail string) []string {
	t.Helper()
	body := `schema_version: 1
app:
  app_id: inert
  name: Inert
  version: "0.1.0"
runtime:
  mode: conversation
` + runtimeExtra + `agents:
  - id: main
    system_prompt: Help.
    brain:
      provider: ollama
      model: qwen2.5:3b
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
` + agentExtra + tail
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skills", "writing.md"), []byte("Write clearly.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := newCompilerForFixtures(t).Compile(dir)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if errs := res.Diagnostics.Errors(); len(errs) > 0 {
		t.Fatalf("the app must compile: %v", errs)
	}
	var out []string
	for _, d := range res.Diagnostics.ByCode(diagnostic.CodeInertField) {
		if d.Severity != diagnostic.SeverityWarning {
			t.Errorf("%s is reported as an error, not a warning", d.Path)
		}
		out = append(out, d.Path)
	}
	sort.Strings(out)
	return out
}

func TestFieldsWithNoEffectAreWarned(t *testing.T) {
	got := inertPaths(t,
		`  max_turns: 5
  timeout: 60
  direct_modules: [filesystem]
  session_mode: multi
  watchers: true
  default_channel: main
  workbench: true
  workbench_max_chars: 100
  workbench_reflection: true
  workbench_error_memory: true
`,
		`    capabilities:
      default_policy: block
`,
		``)
	want := []string{
		"agents.0.capabilities",
		"runtime.default_channel",
		"runtime.direct_modules",
		"runtime.max_turns",
		"runtime.session_mode",
		"runtime.timeout",
		"runtime.watchers",
		"runtime.workbench",
		"runtime.workbench_error_memory",
		"runtime.workbench_max_chars",
		"runtime.workbench_reflection",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("warned %v, want %v", got, want)
	}
}

func TestTurnLimitsWithModesAreNotWarned(t *testing.T) {
	got := inertPaths(t,
		`  max_turns: 5
  timeout: 60
  modes:
    work:
      label: Work
`,
		`    capabilities: [writing]
`,
		`dev:
  skills:
    - {command: /writing, path: skills/writing.md}
`)
	if len(got) > 0 {
		t.Fatalf("nothing to warn when the fields act: %v", got)
	}
}

func TestMCPSettingsWithNoEffectAreWarned(t *testing.T) {
	got := inertPaths(t, "", "", `tools:
  modules:
    mcp:
      config:
        servers:
          shop:
            transport: streamable_http
            url: https://shop.example.com/mcp
            timeout: 20
            rate_limit_rpm: 30
            cache_ttl: 60
            cacheable_tools: [search]
`)
	const shop = "tools.modules.mcp.config.servers.shop."
	want := []string{shop + "cache_ttl", shop + "cacheable_tools"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %v, want %v", got, want)
	}
}
