package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/background/processor"
	"github.com/tidert/tidert/runtime/internal/application/background/service"
	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
	"github.com/tidert/tidert/runtime/internal/application/credentials"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
)

type fakeOpsServer struct {
	mu           sync.Mutex
	created      []service.CreateTriggerRequest
	enabled      map[string]bool
	idToProvider map[string]string
	disabled     []string
}

func (f *fakeOpsServer) server(t *testing.T) *httptest.Server {
	if f.enabled == nil {
		f.enabled = map[string]bool{}
	}
	if f.idToProvider == nil {
		f.idToProvider = map[string]string{}
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/ops/triggers":
			var req service.CreateTriggerRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.created = append(f.created, req)
			f.enabled[req.Provider] = true
			id := processor.TriggerID(req.AppID, req.Provider)
			f.idToProvider[id] = req.Provider
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "armed": true})
		case r.Method == http.MethodGet && r.URL.Path == "/ops/triggers":
			latest := map[string]service.CreateTriggerRequest{}
			order := make([]string, 0, len(f.created))
			for _, c := range f.created {
				if _, ok := latest[c.Provider]; !ok {
					order = append(order, c.Provider)
				}
				latest[c.Provider] = c
			}
			out := make([]map[string]any, 0, len(order))
			for _, p := range order {
				c := latest[p]
				out = append(out, map[string]any{
					"provider": c.Provider, "enabled": f.enabled[c.Provider],
					"credential_id": c.CredentialID,
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"triggers": out})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/disable"):
			f.disabled = append(f.disabled, r.URL.Path)
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/ops/triggers/"), "/disable")
			if provider, ok := f.idToProvider[id]; ok {
				f.enabled[provider] = false
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func newConnectionsTestHarness(t *testing.T) (*appMgrHarness, *fakeOpsServer, *credentials.Store) {
	t.Helper()
	h := newAppMgrHarness(t)
	h.daemon.appCompiler = compiler.New().WithSources(catalog.DirSource{Dir: repoManifestsDirForServer(t)})
	h.daemon.cfg.Auth.Enabled = true

	sealer, err := mcpoauth.NewSealer(filepath.Join(t.TempDir(), "test.key"))
	if err != nil {
		t.Fatalf("sealer: %v", err)
	}
	credStore := credentials.NewStore(h.daemon.gdb, sealer)
	h.daemon.creds = credStore
	h.daemon.credResolver = credentials.NewResolver(credStore)

	ops := &fakeOpsServer{}
	srv := ops.server(t)
	h.daemon.cfg.Background.OpsURL = srv.URL

	h.mux.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		r.Post("/api/apps/{app_id}/join", h.daemon.joinApp)
		r.Post("/api/apps/{app_id}/connections", h.daemon.createAppConnection)
		r.Delete("/api/apps/{app_id}/connections/{provider}", h.daemon.deleteAppConnection)
		r.Get("/api/apps/{app_id}/credentials/manifest", h.daemon.credentialsManifest)
	})

	yaml := `schema_version: 1
app:
  app_id: connectable-app
  name: Connectable App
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
              scope: per_user
              provider: telegram
            activation:
              agent: assistant
              message: go
            config: {}
          scheduled:
            adapter: cron
            enabled: true
            credential:
              scope: per_user
            activation:
              agent: assistant
              message: go
            config:
              schedule: "0 9 * * *"
`
	installFiles(t, h.daemon, "alice", "production", map[string]string{"app.yaml": yaml})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ops.mu.Lock()
		n := len(ops.created)
		ops.mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// This test's whole point is other users (bob) connecting their own
	// credential to alice's app - model it as the shared/company-wide app
	// it represents, not private to alice, same as any pre-team-sharing
	// production app that predates per-owner visibility.
	if err := h.daemon.gdb.Model(&models.App{}).
		Where("app_id = ?", "connectable-app").
		Update("legacy_public", true).Error; err != nil {
		t.Fatalf("mark connectable-app legacy_public: %v", err)
	}
	h.daemon.forgetApp("connectable-app")

	return h, ops, credStore
}

func countPushedProvider(ops *fakeOpsServer, provider string) int {
	ops.mu.Lock()
	defer ops.mu.Unlock()
	n := 0
	for _, c := range ops.created {
		if c.Provider == provider {
			n++
		}
	}
	return n
}

func TestAppConnections_FullLifecycle(t *testing.T) {
	h, ops, credStore := newConnectionsTestHarness(t)
	ctx := t.Context()

	code, body := h.do(t, "POST", "/api/apps/connectable-app/connections", "bob",
		map[string]any{"provider": "main", "credential_id": "whatever"})
	if code != http.StatusNotFound {
		t.Fatalf("bob connecting without ever calling /join must auto-join and fail on the bogus credential (404), not on membership: got %d body=%v", code, body)
	}

	code, body = h.do(t, "POST", "/api/apps/connectable-app/connections", "bob",
		map[string]any{"provider": "scheduled", "credential_id": "whatever"})
	if code != http.StatusBadRequest {
		t.Fatalf("cron whitelist: want 400, got %d body=%v", code, body)
	}

	discordCred, err := credStore.Create(ctx, "bob", credentials.CreateInput{
		ProviderName: "discord",
		Fields:       map[string]string{"api_key": "discord-token"},
	})
	if err != nil {
		t.Fatalf("create discord cred: %v", err)
	}
	code, body = h.do(t, "POST", "/api/apps/connectable-app/connections", "bob",
		map[string]any{"provider": "main", "credential_id": discordCred.ID})
	if code != http.StatusBadRequest {
		t.Fatalf("provider mismatch: want 400, got %d body=%v", code, body)
	}

	tgCred, err := credStore.Create(ctx, "bob", credentials.CreateInput{
		ProviderName: "telegram",
		Fields:       map[string]string{"api_key": "bobs-bot-token"},
	})
	if err != nil {
		t.Fatalf("create telegram cred: %v", err)
	}
	code, body = h.do(t, "POST", "/api/apps/connectable-app/connections", "bob",
		map[string]any{"provider": "main", "credential_id": tgCred.ID})
	if code != http.StatusCreated {
		t.Fatalf("create connection: want 201, got %d body=%v", code, body)
	}

	if n := countPushedProvider(ops, "main:bob"); n != 1 {
		t.Fatalf("expected exactly 1 pushed trigger for main:bob, got %d", n)
	}
	var pushed service.CreateTriggerRequest
	ops.mu.Lock()
	for _, c := range ops.created {
		if c.Provider == "main:bob" {
			pushed = c
		}
	}
	ops.mu.Unlock()
	if pushed.BoundUserID != "bob" {
		t.Fatalf("BoundUserID = %q, want bob", pushed.BoundUserID)
	}
	if pushed.Config["token"] != "bobs-bot-token" {
		t.Fatalf("token not injected: %+v", pushed.Config)
	}

	code, body = h.do(t, "POST", "/api/apps/connectable-app/connections", "bob",
		map[string]any{"provider": "main", "credential_id": tgCred.ID})
	if code != http.StatusConflict {
		t.Fatalf("duplicate connection: want 409, got %d body=%v", code, body)
	}

	code, _ = h.do(t, "DELETE", "/api/apps/connectable-app/connections/main:bob", "bob", nil)
	if code != http.StatusOK {
		t.Fatalf("bob revokes own connection: %d", code)
	}

	code, _ = h.do(t, "DELETE", "/api/apps/connectable-app/connections/main:bob", "eve", nil)
	if code != http.StatusForbidden {
		t.Fatalf("eve revoking bob's connection: want 403, got %d", code)
	}

	code, body = h.do(t, "POST", "/api/apps/connectable-app/connections", "bob",
		map[string]any{"provider": "main", "credential_id": tgCred.ID})
	if code != http.StatusCreated {
		t.Fatalf("bob must be able to reconnect after revoking: want 201, got %d body=%v", code, body)
	}
}

func TestAppConnections_CredentialsManifest(t *testing.T) {
	h, _, credStore := newConnectionsTestHarness(t)
	ctx := t.Context()

	code, body := h.do(t, "GET", "/api/apps/connectable-app/credentials/manifest", "bob", nil)
	if code != http.StatusOK {
		t.Fatalf("manifest: %d %v", code, body)
	}
	if body["is_owner"] != false {
		t.Fatalf("bob is not the owner, is_owner must be false: %v", body["is_owner"])
	}
	code, ownerBody := h.do(t, "GET", "/api/apps/connectable-app/credentials/manifest", "alice", nil)
	if code != http.StatusOK {
		t.Fatalf("owner manifest: %d %v", code, ownerBody)
	}
	if ownerBody["is_owner"] != true {
		t.Fatalf("alice is the owner, is_owner must be true: %v", ownerBody["is_owner"])
	}
	entries, _ := body["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("expected exactly 1 connectable entry (cron must be excluded), got %d: %+v", len(entries), entries)
	}
	entry := entries[0].(map[string]any)
	if entry["slot_id"] != "main" {
		t.Fatalf("slot_id = %v, want main", entry["slot_id"])
	}
	if entry["resolved"] != false {
		t.Fatalf("bob has no connection yet, resolved must be false: %+v", entry)
	}
	if avail, _ := entry["available"].([]any); len(avail) != 0 {
		t.Fatalf("bob has no telegram credential yet, available must be empty: %+v", avail)
	}

	tgCred, err := credStore.Create(ctx, "bob", credentials.CreateInput{
		ProviderName: "telegram",
		Fields:       map[string]string{"api_key": "manifest-test-token"},
	})
	if err != nil {
		t.Fatalf("create cred: %v", err)
	}

	code, body = h.do(t, "GET", "/api/apps/connectable-app/credentials/manifest", "bob", nil)
	if code != http.StatusOK {
		t.Fatalf("manifest after cred create: %d", code)
	}
	entry = body["entries"].([]any)[0].(map[string]any)
	avail, _ := entry["available"].([]any)
	if len(avail) != 1 {
		t.Fatalf("bob's new telegram credential must show up as available: %+v", entry)
	}

	code, body = h.do(t, "POST", "/api/apps/connectable-app/connections", "bob",
		map[string]any{"provider": "main", "credential_id": tgCred.ID})
	if code != http.StatusCreated {
		t.Fatalf("connect: %d %v", code, body)
	}

	code, body = h.do(t, "GET", "/api/apps/connectable-app/credentials/manifest", "bob", nil)
	if code != http.StatusOK {
		t.Fatalf("manifest after connect: %d", code)
	}
	entry = body["entries"].([]any)[0].(map[string]any)
	if entry["resolved"] != true {
		t.Fatalf("after connecting, resolved must be true: %+v", entry)
	}
	if entry["resolved_credential_id"] != tgCred.ID {
		t.Fatalf("resolved_credential_id = %v, want %v", entry["resolved_credential_id"], tgCred.ID)
	}
}
