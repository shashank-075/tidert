package compiler

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/platform/hostenv"
)

func compilePrompt(t *testing.T, prompt string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "probe")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	y := "schema_version: 1\napp:\n  app_id: probe\n  name: P\n  version: \"1\"\nruntime:\n  mode: conversation\nagents:\n  - id: a\n    role: worker\n    brain:\n      provider: openai\n      backend: openai_compat\n      model: m\n      config:\n        api_key: k\n    system_prompt: \"" + prompt + "\"\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(y), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := (&Compiler{}).Compile(dir)
	if err != nil {
		return "error: " + err.Error()
	}
	if r.Definition == nil || len(r.Definition.Agents) == 0 {
		return ""
	}
	return r.Definition.Agents[0].SystemPrompt
}

func TestHostEnv_AnAppReadsOnlyWhatTheOperatorAllows(t *testing.T) {
	t.Setenv("DAEMON_DSN", "postgres://secret")
	t.Setenv("PUBLIC_URL", "https://example.test")
	t.Cleanup(func() { hostenv.Allow(false, nil) })

	hostenv.Allow(false, []string{"PUBLIC_URL"})
	for _, ref := range []string{"{{env.DAEMON_DSN}}", "{{secret.DAEMON_DSN}}"} {
		if out := compilePrompt(t, "say "+ref); strings.Contains(out, "postgres://secret") {
			t.Fatalf("%s leaked the daemon's environment: %q", ref, out)
		}
	}
	if out := compilePrompt(t, "go to {{env.PUBLIC_URL}}"); out != "go to https://example.test" {
		t.Fatalf("an allowed variable is resolved: %q", out)
	}
	hostenv.Allow(true, nil)
	if out := compilePrompt(t, "say {{env.DAEMON_DSN}}"); out != "say postgres://secret" {
		t.Fatalf("a daemon open to its single user resolves everything: %q", out)
	}
}

func TestHostEnv_StrictCompileSaysHowToAllowIt(t *testing.T) {
	t.Setenv("DAEMON_DSN", "postgres://secret")
	t.Cleanup(func() { hostenv.Allow(false, nil) })
	hostenv.Allow(false, nil)
	r, err := (&Compiler{Strict: true}).Compile(func() string {
		dir := filepath.Join(t.TempDir(), "probe")
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, "app.yaml"), []byte("schema_version: 1\napp:\n  app_id: probe\n  name: P\n  version: \"1\"\nruntime:\n  mode: conversation\nagents:\n  - id: a\n    role: worker\n    brain:\n      provider: openai\n      backend: openai_compat\n      model: m\n      config:\n        api_key: k\n    system_prompt: \"say {{env.DAEMON_DSN}}\"\n"), 0o644)
		return dir
	}())
	if err != nil {
		t.Fatal(err)
	}
	diags := fmt.Sprint(r.Diagnostics.Errors())
	if r.OK() || !strings.Contains(diags, "apps.env.allow") || strings.Contains(diags, "postgres://secret") {
		t.Fatalf("ok=%v %s", r.OK(), diags)
	}
}
