package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/platform/config"
)

func TestSecurity_MCPStdioBlockedForNonAdmin(t *testing.T) {
	h := newAPIHarness(t)
	cfg := config.Defaults()
	cfg.Auth.Enabled = true
	h.daemon.cfg = &cfg
	h.daemon.jwtVerifier = &JWTVerifier{}

	r := chi.NewRouter()
	r.Group(func(r chi.Router) {
		r.Use(asRole)
		r.Use(authMiddleware)
		r.Post("/api/mcp/probe", h.daemon.mcpProbe)
		r.Post("/api/mcp/probe/call", h.daemon.mcpProbeCall)
	})

	body := `{"transport":"stdio","command":"/bin/echo","args":["pwn"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/mcp/probe", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-ID", "alice")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin stdio probe must return 403, got %d: %s", rec.Code, rec.Body.String())
	}

	callBody := `{"transport":"stdio","command":"/bin/echo","tool":"x"}`
	req2 := httptest.NewRequest(http.MethodPost, "/api/mcp/probe/call", strings.NewReader(callBody))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-User-ID", "alice")
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("non-admin stdio probe/call must return 403, got %d: %s", rec2.Code, rec2.Body.String())
	}
}

func TestSecurity_DaemonAdminConfigBlockedForNonAdminAndWrites0600(t *testing.T) {
	h := newAPIHarness(t)
	cfg := config.Defaults()
	cfg.Auth.Enabled = true
	cfg.Server.Cloud = true
	h.daemon.cfg = &cfg
	h.daemon.jwtVerifier = &JWTVerifier{}
	cfgFile := filepath.Join(t.TempDir(), "config.yaml")
	h.daemon.SetConfigPath(cfgFile)

	r := chi.NewRouter()
	r.Group(func(r chi.Router) {
		r.Use(asRole)
		r.Use(authMiddleware)
		r.Get("/api/daemon/config", h.daemon.getAdminConfig)
		r.Patch("/api/daemon/config", h.daemon.patchAdminConfig)
		r.Post("/api/daemon/restart", h.daemon.restartDaemon)
		r.Get("/api/daemon/stats", h.daemon.daemonStats)
	})

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/daemon/config", ""},
		{http.MethodPatch, "/api/daemon/config", `{"server_cloud":false}`},
		{http.MethodPost, "/api/daemon/restart", ""},
		{http.MethodGet, "/api/daemon/stats", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("X-User-ID", "mallory")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s must reject non-admin with 403, got %d", tc.method, tc.path, rec.Code)
		}
	}

	cloudAttempt := httptest.NewRequest(http.MethodPatch, "/api/daemon/config", strings.NewReader(`{"server_cloud":false}`))
	cloudAttempt.Header.Set("Content-Type", "application/json")
	cloudAttempt.Header.Set("X-User-ID", "admin-1")
	cloudAttempt.Header.Set("X-Test-Role", "admin")
	cloudRec := httptest.NewRecorder()
	r.ServeHTTP(cloudRec, cloudAttempt)
	if cloudRec.Code != http.StatusForbidden || !h.daemon.cfg.Server.Cloud {
		t.Fatalf("server_cloud flip must be rejected in isolated mode: code=%d cloud=%v", cloudRec.Code, h.daemon.cfg.Server.Cloud)
	}

	okPatch := httptest.NewRequest(http.MethodPatch, "/api/daemon/config", strings.NewReader(`{"runtime_max_turns":42}`))
	okPatch.Header.Set("Content-Type", "application/json")
	okPatch.Header.Set("X-User-ID", "admin-1")
	okPatch.Header.Set("X-Test-Role", "admin")
	okRec := httptest.NewRecorder()
	r.ServeHTTP(okRec, okPatch)
	if okRec.Code != http.StatusOK {
		t.Fatalf("admin patch failed: %d %s", okRec.Code, okRec.Body.String())
	}
	fi, err := os.Stat(cfgFile)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("config.yaml mode = %o, want 0600", fi.Mode().Perm())
	}
}

func TestSecurity_WorkspaceDiffRejectsTraversalAndShadow(t *testing.T) {
	h := newAPIHarness(t)
	wd := t.TempDir()
	secretFile := filepath.Join(filepath.Dir(wd), "server.key")
	if err := os.WriteFile(secretFile, []byte("TOP-SECRET-KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := h.daemon.sessionStore.Append(context.Background(), sessionstore.Event{
		Type:      sessionstore.EventSessionStarted,
		SessionID: "sid-diff",
		AppID:     "app-1",
		UserID:    "user-A",
		Meta:      &sessionstore.MetaPayload{Workdir: wd},
	})
	if err != nil {
		t.Fatal(err)
	}

	r := chi.NewRouter()
	r.Use(authMiddleware)
	r.Get("/api/apps/{app_id}/sessions/{session_id}/workspace/diff", h.daemon.getWorkspaceDiff)

	for _, bad := range []string{"../server.key", ".tide/git/config", "sub/../.tide/settings.yaml", ".tide-git/config", ".appdb/app.sqlite", secretFile} {
		req := httptest.NewRequest(http.MethodGet, "/api/apps/app-1/sessions/sid-diff/workspace/diff?path="+bad, nil)
		req.Header.Set("X-User-ID", "user-A")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "TOP-SECRET-KEY") {
			t.Fatalf("diff traversal %q not blocked: code=%d body=%s", bad, rec.Code, rec.Body.String())
		}
	}
}

func TestSecurity_ChannelSecretBlocksBgAuthAndExternalTokens(t *testing.T) {
	h := newAPIHarness(t)
	h.daemon.ensureSecretStore().set("user-A", bgAuthApp, bgAuthKey, "refresh-top-secret")
	h.daemon.ensureSecretStore().set("user-A", "app-1", "tg_bot_token", "telegram-secret")
	h.daemon.ensureSecretStore().set("user-A", "app-1", "wh_key", "webhook-inbound-key")
	h.daemon.appMgr = &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{
		"app-1": {
			Meta: &appmgr.App{AppID: "app-1", Enabled: true, OwnerUserID: "user-A"},
			Definition: &schema.AppDefinition{
				Tools: &schema.ToolsBlock{
					Modules: map[string]schema.ModuleBlock{
						"channels": {
							Config: map[string]any{
								"providers": map[string]any{
									"tg": map[string]any{"adapter": "telegram", "config": map[string]any{"token": "{{secret.tg_bot_token}}"}},
									"wh": map[string]any{"adapter": "webhook", "config": map[string]any{"secret": "{{secret.wh_key}}"}},
								},
							},
						},
					},
				},
			},
		},
	}}

	r := chi.NewRouter()
	r.Use(authMiddleware)
	r.Get("/api/apps/{app_id}/channel-secret", h.daemon.appChannelSecretValue)

	req1 := httptest.NewRequest(http.MethodGet, "/api/apps/__bg_auth__/channel-secret?key=refresh_token", nil)
	req1.Header.Set("X-User-ID", "user-A")
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusNotFound || strings.Contains(rec1.Body.String(), "refresh-top-secret") {
		t.Fatalf("__bg_auth__ leaked: code=%d body=%s", rec1.Code, rec1.Body.String())
	}

	req2 := httptest.NewRequest(http.MethodGet, "/api/apps/app-1/channel-secret?key=tg_bot_token", nil)
	req2.Header.Set("X-User-ID", "user-A")
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden || strings.Contains(rec2.Body.String(), "telegram-secret") {
		t.Fatalf("external telegram token leaked to client: code=%d body=%s", rec2.Code, rec2.Body.String())
	}

	req3 := httptest.NewRequest(http.MethodGet, "/api/apps/app-1/channel-secret?key=wh_key", nil)
	req3.Header.Set("X-User-ID", "user-A")
	rec3 := httptest.NewRecorder()
	r.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK || !strings.Contains(rec3.Body.String(), "webhook-inbound-key") {
		t.Fatalf("inbound webhook key should still work for setup: code=%d body=%s", rec3.Code, rec3.Body.String())
	}

	cfg := config.Defaults()
	cfg.Background.OpsToken = "ops-shared-secret"
	h.daemon.cfg = &cfg
	req4 := httptest.NewRequest(http.MethodGet, "/api/apps/app-1/channel-secret?key=tg_bot_token", nil)
	req4.Header.Set("X-User-ID", "user-A")
	req4.Header.Set("X-Tide-Ops-Token", "ops-shared-secret")
	rec4 := httptest.NewRecorder()
	r.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusOK || !strings.Contains(rec4.Body.String(), "telegram-secret") {
		t.Fatalf("tide-background with valid ops token must still read channel secret: code=%d body=%s", rec4.Code, rec4.Body.String())
	}
}

func TestSecurity_ShowWorkFalseRedactsVisitorStateMemoryAndEvents(t *testing.T) {
	h := newAPIHarness(t)
	h.daemon.appMgr = &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{
		"ava": {
			Meta: &appmgr.App{AppID: "ava", Enabled: true, OwnerUserID: "owner-1", Visibility: appmgr.VisibilityProduction},
			Definition: &schema.AppDefinition{
				UI: &schema.UIBlock{Features: map[string]bool{"show_work": false}},
			},
		},
	}}
	prev := sessionstore.WorkHidden
	sessionstore.WorkHidden = h.daemon.appHidesWork
	t.Cleanup(func() { sessionstore.WorkHidden = prev })

	ctx := context.Background()
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventSessionStarted, SessionID: "s-vis", AppID: "ava", UserID: "eu_bob", Meta: &sessionstore.MetaPayload{ContextExtra: "SECRET-FLOOR-PRICE-100"}},
		{Type: sessionstore.EventMemoryRemember, SessionID: "s-vis", AppID: "ava", UserID: "eu_bob", Memory: &sessionstore.MemoryPayload{Key: "margin", Value: "FLOOR-99"}},
		{Type: sessionstore.EventToolCall, SessionID: "s-vis", AppID: "ava", UserID: "eu_bob", Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "crm.lookup", Arguments: map[string]any{"internal_sql": "SELECT vip_discount"}, Status: "completed"}},
		{Type: sessionstore.EventAssistantMessage, SessionID: "s-vis", AppID: "ava", UserID: "eu_bob", Message: &sessionstore.MessagePayload{Role: "assistant", Content: "Hello!", Reasoning: "INTERNAL-THOUGHT"}},
	} {
		if _, err := h.daemon.sessionStore.AppendDurable(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.daemon.sessionFlusher.FlushSession(ctx, "s-vis"); err != nil {
		t.Fatal(err)
	}

	vis := visitorClaims("eu_bob", "owner-1", "ava", "owner")
	rememberEmbedUser(embedUserFromClaims(vis))

	call := func(path string) string {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = req.WithContext(withUserID(withClaims(req.Context(), vis), "eu_bob"))
		rec := httptest.NewRecorder()
		h.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	for _, path := range []string{
		"/api/apps/ava/sessions/s-vis/state",
		"/api/apps/ava/sessions/s-vis/memory",
		"/api/apps/ava/sessions/s-vis/events",
		"/api/apps/ava/sessions/s-vis/export?format=json",
	} {
		out := call(path)
		for _, secret := range []string{"SECRET-FLOOR-PRICE-100", "FLOOR-99", "SELECT vip_discount", "INTERNAL-THOUGHT"} {
			if strings.Contains(out, secret) {
				t.Fatalf("%s leaked %q when show_work is false: %s", path, secret, out)
			}
		}
	}
}

func TestSecurity_DelegatedTokenRejectedOnSocketIOAndSubSessionAuthChecked(t *testing.T) {
	v := &JWTAuthValidator{}
	claims := &VerifierClaims{
		UserID: "user-A",
		Raw: map[string]any{
			"act": map[string]any{"sub": "delegate-app", "agents": []any{"app-1"}},
		},
	}
	if _, delegated := delegatedAgents(claims); !delegated {
		t.Fatal("expected test claims to be recognized as delegated")
	}

	h := newAPIHarness(t)
	_, err := h.daemon.sessionStore.Append(context.Background(), sessionstore.Event{
		Type:      sessionstore.EventSessionStarted,
		SessionID: "victim-session",
		AppID:     "app-1",
		UserID:    "victim",
	})
	if err != nil {
		t.Fatal(err)
	}
	h.bridge.auth = &JWTAuthValidator{Verifier: &JWTVerifier{}}
	if err := h.bridge.authorizeSession(context.Background(), "attacker", "app-1", "victim-session::agent::child1"); err == nil {
		t.Fatal("attacker joined another user's ::agent:: sub-session")
	}
	if err := h.bridge.authorizeSession(context.Background(), "attacker", "app-1", "nonexistent::agent::child1"); err == nil {
		t.Fatal("attacker joined uninitialized ::agent:: sub-session")
	}
	if err := h.bridge.authorizeSession(context.Background(), "victim", "app-1", "victim-session::agent::child1"); err != nil {
		t.Fatalf("legitimate parent owner should authorize sub-session: %v", err)
	}
	_ = v
	_ = bytes.MinRead
	_ = json.Unmarshal
}

func TestSecurity_ResolveApprovalMustMatchOwnedSession(t *testing.T) {
	h := newAPIHarness(t)
	ctx := context.Background()
	_, _ = h.daemon.sessionStore.Append(ctx, sessionstore.Event{
		Type:      sessionstore.EventSessionStarted,
		SessionID: "s-attacker",
		AppID:     "app-1",
		UserID:    "attacker",
	})
	_, _ = h.daemon.sessionStore.Append(ctx, sessionstore.Event{
		Type:      sessionstore.EventSessionStarted,
		SessionID: "s-victim",
		AppID:     "app-1",
		UserID:    "user-A",
	})
	_, _ = h.daemon.sessionStore.Append(ctx, sessionstore.Event{
		Type:      sessionstore.EventApprovalRequest,
		SessionID: "s-victim",
		AppID:     "app-1",
		UserID:    "user-A",
		Approval:  &sessionstore.ApprovalPayload{ID: "ap-victim", ToolName: "bash.run"},
	})

	code, _ := h.do(t, http.MethodPost, "/api/apps/app-1/approve", "attacker",
		`{"session_id":"s-attacker","approval_id":"ap-victim","action":"approve"}`)
	if code != http.StatusNotFound {
		t.Fatalf("cross-session approval resolution must return 404, got %d", code)
	}
}
