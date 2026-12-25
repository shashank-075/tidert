package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"
)

func writeChannelsAppForHarness(t *testing.T, dir, appID, telegramToken, discordToken string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := "schema_version: 1\n" +
		"app:\n" +
		"  app_id: " + appID + "\n" +
		"  name: Channels Test\n" +
		"  version: \"0.1.0\"\n" +
		"  description: A test app for channel token validation.\n" +
		"  category: automation\n" +
		"runtime:\n" +
		"  mode: background\n" +
		"  entry_agent: main\n" +
		"agents:\n" +
		"  - id: main\n" +
		"    role: worker\n" +
		"    brain:\n" +
		"      provider: anthropic\n" +
		"      model: claude-sonnet-4-6\n" +
		"      config:\n" +
		"        api_key: \"sk-test\"\n" +
		"    system_prompt: hi\n" +
		"tools:\n" +
		"  modules:\n" +
		"    channels:\n" +
		"      config:\n" +
		"        providers:\n" +
		"          tg:\n" +
		"            adapter: telegram\n" +
		"            config:\n" +
		"              token: \"" + telegramToken + "\"\n" +
		"            activation:\n" +
		"              agent: main\n" +
		"          dc:\n" +
		"            adapter: discord\n" +
		"            config:\n" +
		"              token: \"" + discordToken + "\"\n" +
		"            activation:\n" +
		"              agent: main\n"
	_ = os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644)
}

// channelsTestHarness installs an app with a telegram + discord provider and
// mounts the /channels/test route (not part of mountAppRoutes, registered
// separately in MountAPI's authenticated group - see routes.go:166).
func channelsTestHarness(t *testing.T, telegramToken, discordToken string) *appMgrHarness {
	t.Helper()
	h := newAppMgrHarness(t)
	src := filepath.Join(t.TempDir(), "chanapp")
	writeChannelsAppForHarness(t, src, "chanapp", telegramToken, discordToken)
	h.srcDir = src
	h.mux.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		r.Post("/api/apps/{app_id}/channels/test", h.daemon.appChannelTest)
	})
	return h
}

func TestAppChannelTest_TelegramTokenValidatedForReal(t *testing.T) {
	tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/botgood-token/getMe" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"result":{"username":"my_cool_bot"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"ok":false,"description":"Unauthorized"}`))
	}))
	defer tg.Close()
	oldBase := telegramAPIBase
	telegramAPIBase = tg.URL
	t.Cleanup(func() { telegramAPIBase = oldBase })

	h := channelsTestHarness(t, "good-token", "irrelevant")
	if code, body := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install: %d %v", code, body)
	}

	code, body := h.do(t, "POST", "/api/apps/chanapp/channels/test", "alice", map[string]any{"provider": "tg"})
	if code != http.StatusOK {
		t.Fatalf("test: %d %v", code, body)
	}
	if body["ok"] != true {
		t.Fatalf("expected ok:true for a real getMe success, got %+v", body)
	}
	if body["detail"] != "Connected as @my_cool_bot" {
		t.Errorf("expected the bot username in the detail, got %+v", body)
	}
	for k := range body {
		if k == "token" {
			t.Fatalf("resolved token must never appear in the response, got key %q", k)
		}
	}

	// A wrong token must come back as ok:false with the platform's reason,
	// not a raw 5xx or a silently-passing 200.
	h2 := channelsTestHarness(t, "bad-token", "irrelevant")
	telegramAPIBase = tg.URL
	if code, body := h2.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h2.srcDir}); code != http.StatusOK {
		t.Fatalf("install: %d %v", code, body)
	}
	code, body = h2.do(t, "POST", "/api/apps/chanapp/channels/test", "alice", map[string]any{"provider": "tg"})
	if code != http.StatusOK {
		t.Fatalf("test: %d %v", code, body)
	}
	if body["ok"] != false {
		t.Fatalf("expected ok:false for a rejected token, got %+v", body)
	}
	if body["error"] == nil || body["error"] == "" {
		t.Errorf("expected an error explaining the rejection, got %+v", body)
	}
}

func TestAppChannelTest_DiscordTokenValidatedForReal(t *testing.T) {
	dc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/users/@me" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bot good-token" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"401: Unauthorized","code":0}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"username":"MyBot","discriminator":"0"}`))
	}))
	defer dc.Close()
	oldBase := discordAPIBase
	discordAPIBase = dc.URL
	t.Cleanup(func() { discordAPIBase = oldBase })

	h := channelsTestHarness(t, "irrelevant", "good-token")
	if code, body := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install: %d %v", code, body)
	}

	code, body := h.do(t, "POST", "/api/apps/chanapp/channels/test", "alice", map[string]any{"provider": "dc"})
	if code != http.StatusOK {
		t.Fatalf("test: %d %v", code, body)
	}
	if body["ok"] != true {
		t.Fatalf("expected ok:true for a real /users/@me success, got %+v", body)
	}
	if body["detail"] != "Connected as MyBot" {
		t.Errorf("expected the bot username in the detail, got %+v", body)
	}
}

func TestAppChannelTest_UnknownProviderIs404(t *testing.T) {
	h := channelsTestHarness(t, "x", "y")
	if code, body := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install: %d %v", code, body)
	}
	code, _ := h.do(t, "POST", "/api/apps/chanapp/channels/test", "alice", map[string]any{"provider": "nope"})
	if code != http.StatusNotFound {
		t.Fatalf("want 404 for an unknown provider, got %d", code)
	}
}

func TestAppChannelTest_APathOutsideTheAppsWebhookIsRefused(t *testing.T) {
	h := channelsTestHarness(t, "x", "y")
	if code, body := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install: %d %v", code, body)
	}
	hits := 0
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{"internal":"secret"}`))
	}))
	defer internal.Close()
	h.daemon.cfg.Background.OpsURL = internal.URL
	for _, path := range []string{"/admin/queues", "/hook/otherapp/token", "/../ops"} {
		code, body := h.do(t, "POST", "/api/apps/chanapp/channels/test", "alice", map[string]any{"path": path, "payload": map[string]any{"text": "hi"}})
		if code != http.StatusBadRequest {
			t.Fatalf("path %q: want 400, got %d %v", path, code, body)
		}
	}
	if hits != 0 {
		t.Fatalf("the internal webhook server was reached %d times", hits)
	}
}
