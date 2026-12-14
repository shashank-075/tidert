package server

import (
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
)

func TestGetManifest_DebugAppNotLeakedToStranger(t *testing.T) {
	h := newAppMgrHarness(t)
	h.daemon.cfg.Auth.Enabled = true
	h.daemon.appCompiler = compiler.New().WithSources(catalog.DirSource{Dir: repoManifestsDirForServer(t)})

	h.mux.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		r.Get("/api/apps/{app_id}/manifest", h.daemon.getManifest)
		r.Get("/api/apps/{app_id}/docs", h.daemon.getAppDocs)
		r.Get("/api/apps/{app_id}/docs/{page_id}", h.daemon.getAppDocsPage)
	})

	yaml := `schema_version: 1
app:
  app_id: private-secret-app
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
    system_prompt: "This system prompt must never leak to a stranger"
`
	installFiles(t, h.daemon, "alice", "debug", map[string]string{"app.yaml": yaml})

	code, body2 := h.do(t, "GET", "/api/apps/private-secret-app/manifest", "alice", nil)
	if code != http.StatusOK {
		t.Fatalf("owner reading their own manifest: want 200, got %d body=%v", code, body2)
	}

	code, body2 = h.do(t, "GET", "/api/apps/private-secret-app/manifest", "eve", nil)
	if code != http.StatusNotFound {
		t.Fatalf("a stranger reading a private debug app's manifest: want 404, got %d body=%v", code, body2)
	}

	code, body2 = h.do(t, "GET", "/api/apps/private-secret-app/docs", "eve", nil)
	if code != http.StatusNotFound {
		t.Fatalf("a stranger reading a private debug app's docs: want 404, got %d body=%v", code, body2)
	}

	code, body2 = h.do(t, "GET", "/api/apps/private-secret-app/docs/anything", "eve", nil)
	if code != http.StatusNotFound {
		t.Fatalf("a stranger reading a private debug app's docs page: want 404, got %d body=%v", code, body2)
	}
}
