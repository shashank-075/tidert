package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/background/service"
	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
	"github.com/tidert/tidert/runtime/internal/application/credentials"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
)

func TestBuilderDeploy_PerAppSharedCredential_ResolvesToPublisher(t *testing.T) {
	h := newAppMgrHarness(t)
	h.daemon.appCompiler = compiler.New().WithSources(catalog.DirSource{Dir: repoManifestsDirForServer(t)})

	sealer, err := mcpoauth.NewSealer(filepath.Join(t.TempDir(), "test.key"))
	if err != nil {
		t.Fatalf("sealer: %v", err)
	}
	credStore := credentials.NewStore(h.daemon.gdb, sealer)
	h.daemon.credResolver = credentials.NewResolver(credStore)
	if _, err := credStore.Create(t.Context(), "alice", credentials.CreateInput{
		ProviderName: "telegram",
		Fields:       map[string]string{"api_key": "bot-token-shared-by-alice"},
	}); err != nil {
		t.Fatalf("seed credential: %v", err)
	}

	got := make(chan service.CreateTriggerRequest, 1)
	ops := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req service.CreateTriggerRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		got <- req
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "trg-x", "armed": true})
	}))
	defer ops.Close()
	h.daemon.cfg.Background.OpsURL = ops.URL

	yaml := `schema_version: 1
app:
  app_id: shared-bot-app
  name: Shared Bot App
  version: "0.1.0"
  category: coding
runtime:
  mode: background
agents:
  - id: assistant
    role: assistant
    brain:
      provider: anthropic
      model: claude-sonnet-4-6
      config:
        api_key: "sk-test"
    system_prompt: hi
tools:
  modules:
    channels:
      config:
        providers:
          main:
            adapter: telegram
            enabled: true
            credential:
              scope: per_app_shared
              provider: telegram
            activation:
              agent: assistant
              message: go
            config: {}
`

	h.mux.Group(func(r chi.Router) {
		r.Use(authMiddleware)
	})

	// As every install route does once the app is in place (api_apps.go, api_hub_install.go).
	app := installFiles(t, h.daemon, "alice", "production", map[string]string{"app.yaml": yaml})
	h.daemon.pushTriggersToBackground(t.Context(), app, "")

	select {
	case req := <-got:
		if req.BoundUserID != "alice" {
			t.Fatalf("BoundUserID = %q, want alice (the publisher)", req.BoundUserID)
		}
		if req.Config["token"] != "bot-token-shared-by-alice" {
			t.Fatalf("per_app_shared credential not injected into config: %+v", req.Config)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deploy never pushed any trigger to tide-background")
	}
}
