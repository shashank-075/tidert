package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/platform/config"
	"github.com/tidert/tidert/runtime/pkg/module"
)

func e2eManifestsDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := wd
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			m := filepath.Join(dir, "manifests")
			if st, err := os.Stat(m); err == nil && st.IsDir() {
				return m
			}
		}
		p := filepath.Dir(dir)
		if p == dir {
			break
		}
		dir = p
	}
	t.Fatal("manifests dir not found above CWD")
	return ""
}

// Same real stack, a bundle with a several-MB prompt file full of literal
// {{secret.X}} examples: the endpoint still reports no secret to provide.
func TestRequiredSecretsE2E_IgnoresSecretExamplesInALargePrompt(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "e2e-scale.sqlite")
	gdb, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(gdb); err != nil {
		t.Fatal(err)
	}
	c := compiler.New().WithSources(catalog.RegistrySource{Registry: module.Default}, catalog.DirSource{Dir: e2eManifestsDir(t)})
	mgr, err := appmgr.New(appmgr.Config{
		DB:       gdb,
		Root:     filepath.Join(t.TempDir(), "apps"),
		Compiler: c,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	src := filepath.Join(t.TempDir(), "big-prompt-app")
	if err := os.MkdirAll(filepath.Join(src, "prompts"), 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `schema_version: 1
app:
  app_id: big-prompt-app
  name: Big Prompt App
  version: "0.1.0"
  description: A test app.
  category: coding
  author: tester@example.com
agents:
  - id: main
    role: worker
    brain:
      provider: anthropic
      model: claude-sonnet-4-6
      config:
        api_key: "sk-test"
    system_prompt: "{{prompt.system}}"
`
	if err := os.WriteFile(filepath.Join(src, "app.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	// ~3.5 MB of documentation prose, including the same kind of literal
	// {{secret.X}} example line that broke chat - proving the
	// new endpoint ignores it regardless of how much surrounding text there is.
	var prompt strings.Builder
	line := "This paragraph documents how channel providers work, with a worked example: token: \"{{secret.EXAMPLE_BOT_TOKEN}}\". It repeats to simulate a large real prompt.\n"
	for i := 0; i < 20000; i++ {
		prompt.WriteString(line)
	}
	if err := os.WriteFile(filepath.Join(src, "prompts", "system.md"), []byte(prompt.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Install(t.Context(), src, ""); err != nil {
		t.Fatalf("install: %v", err)
	}

	cfg := config.Defaults()
	cfg.Auth.Enabled = true
	d := &Daemon{cfg: &cfg, appMgr: mgr, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}

	r := chi.NewRouter()
	r.Use(authMiddleware)
	r.Get("/api/apps/{app_id}/required-secrets", d.requiredSecrets)
	r.Get("/api/apps/{app_id}/manifest", d.getManifest)
	srv := httptest.NewServer(r)
	defer srv.Close()

	get := func(path string) (int, []byte, time.Duration) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		req.Header.Set("X-User-ID", "e2e-user")
		start := time.Now()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, body, time.Since(start)
	}

	status, body, _ := get("/api/apps/big-prompt-app/required-secrets")
	if status != http.StatusOK {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	var parsed struct {
		Secrets []struct{ Key string } `json:"secrets"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Secrets) != 0 {
		t.Fatalf("secrets = %+v, want none - the example lives in the prompt, not app.yaml", parsed.Secrets)
	}
}
