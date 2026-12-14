package server

import (
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
	"github.com/tidert/tidert/runtime/internal/application/provision"
)

func TestAppVisibleGate_BlocksStrangerAcrossAllHandlers(t *testing.T) {
	h := newAppMgrHarness(t)
	h.daemon.cfg.Auth.Enabled = true
	h.daemon.appCompiler = compiler.New().WithSources(catalog.DirSource{Dir: repoManifestsDirForServer(t)})
	h.daemon.provisioner = provision.New(t.TempDir(), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	h.mux.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		r.Get("/api/apps/{app_id}/requirements", h.daemon.getRequirements)
		r.Post("/api/apps/{app_id}/requirements/provision", h.daemon.provisionRequirements)
		r.Get("/api/apps/{app_id}/tools/catalog", h.daemon.appToolCatalog)
		r.Get("/api/apps/{app_id}/channel-secrets", h.daemon.appChannelSecrets)
	})

	yaml := `schema_version: 1
app:
  app_id: private-tools-app
  name: Alice's Private Draft
  version: "0.1.0"
  category: coding
runtime:
  mode: conversation
agents:
  - id: assistant
    role: assistant
    brain:
      provider: anthropic
      model: claude-sonnet-4-6
      config:
        api_key: "sk-test"
    system_prompt: hi
`
	installFiles(t, h.daemon, "alice", "debug", map[string]string{"app.yaml": yaml})

	cases := []struct {
		name   string
		method string
		path   string
	}{
		{"getRequirements", "GET", "/api/apps/private-tools-app/requirements"},
		{"provisionRequirements", "POST", "/api/apps/private-tools-app/requirements/provision"},
		{"appToolCatalog", "GET", "/api/apps/private-tools-app/tools/catalog"},
		{"appChannelSecrets", "GET", "/api/apps/private-tools-app/channel-secrets"},
	}

	for _, c := range cases {
		t.Run(c.name+"_owner_ok", func(t *testing.T) {
			code, body := h.do(t, c.method, c.path, "alice", nil)
			if code == http.StatusNotFound {
				t.Fatalf("owner blocked from their own debug app on %s: %d body=%v", c.name, code, body)
			}
		})
		t.Run(c.name+"_stranger_blocked", func(t *testing.T) {
			code, body := h.do(t, c.method, c.path, "eve", nil)
			if code != http.StatusNotFound {
				t.Fatalf("a stranger reached %s on someone else's private debug app: want 404, got %d body=%v", c.name, code, body)
			}
		})
	}
}
