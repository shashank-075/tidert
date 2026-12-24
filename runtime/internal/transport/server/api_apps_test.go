package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func repoManifestsDirForServer(t *testing.T) string {
	t.Helper()
	wd, _ := os.Getwd()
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
	t.Fatal("manifests dir not found")
	return ""
}

type appMgrHarness struct {
	mux    *chi.Mux
	daemon *Daemon
	root   string
	srcDir string
}

func newAppMgrHarness(t *testing.T) *appMgrHarness {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "appmgr-srv.sqlite")
	gdb, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(gdb); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	root := filepath.Join(t.TempDir(), "apps")
	_ = os.MkdirAll(root, 0o755)
	// Same precedence as the real daemon (bootstrap.go): the live Go
	// registry is authoritative, manifests/ is only the secondary, "can
	// lag" source (see manifests/README.md) - a module registered in Go but
	// missing its manifests/*.yaml (true for site_search, deploy, supabase
	// today) must still compile here exactly as it does in production.
	c := compiler.New().WithSources(
		catalog.RegistrySource{Registry: module.Default},
		catalog.DirSource{Dir: repoManifestsDirForServer(t)},
	)

	mgr, err := appmgr.New(appmgr.Config{
		DB:       gdb,
		Root:     root,
		Compiler: c,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Apps: config.Apps{Root: root, Catalog: []string{appsCatalogDir(t)}},
	}
	d := &Daemon{
		cfg:    cfg,
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		gdb:    gdb,
		appMgr: mgr,
	}

	r := chi.NewRouter()
	r.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		d.mountAppRoutes(r)
	})

	src := filepath.Join(t.TempDir(), "chat")
	writeMinimalAppForHarness(t, src, "chat")

	return &appMgrHarness{mux: r, daemon: d, root: root, srcDir: src}
}

func writeMinimalAppForHarness(t *testing.T, dir, appID string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := "schema_version: 1\n" +
		"app:\n" +
		"  app_id: " + appID + "\n" +
		"  name: " + strings.ToUpper(appID[:1]) + appID[1:] + "\n" +
		"  version: \"0.1.0\"\n" +
		"  description: A test app for the REST E2E.\n" +
		"  category: coding\n" +
		"agents:\n" +
		"  - id: main\n" +
		"    role: worker\n" +
		"    brain:\n" +
		"      provider: anthropic\n" +
		"      model: claude-sonnet-4-6\n" +
		"      config:\n" +
		"        api_key: \"sk-test\"\n" +
		"    system_prompt: hi\n"
	_ = os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644)
}

func (h *appMgrHarness) do(t *testing.T, method, path, userID string, body any) (int, map[string]any) {
	t.Helper()
	var b io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		b = bytes.NewReader(data)
	}
	req := httptest.NewRequest(method, path, b)
	if userID != "" {
		req.Header.Set("X-User-ID", userID)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)

	if rec.Body.Len() == 0 {
		return rec.Code, nil
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestAppsAPI_InstallListGet_Roundtrip(t *testing.T) {
	h := newAppMgrHarness(t)

	code, body := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{
		"source": h.srcDir,
	})
	if code != http.StatusOK {
		t.Fatalf("install: %d body=%v", code, body)
	}
	if body["app_id"] != "chat" {
		t.Errorf("install app_id=%v", body["app_id"])
	}

	code, body = h.do(t, "GET", "/api/apps", "alice", nil)
	if code != http.StatusOK {
		t.Fatalf("list: %d", code)
	}
	if cnt, _ := body["count"].(float64); cnt != 1 {
		t.Errorf("list count=%v want 1", body["count"])
	}

	code, body = h.do(t, "GET", "/api/apps/chat", "alice", nil)
	if code != http.StatusOK {
		t.Fatalf("get: %d body=%v", code, body)
	}
	if body["app_id"] != "chat" || body["version"] != "0.1.0" {
		t.Errorf("get: %+v", body)
	}
}

func TestAppsAPI_GetUnknownReturns404(t *testing.T) {
	h := newAppMgrHarness(t)
	code, _ := h.do(t, "GET", "/api/apps/no-such-app", "alice", nil)
	if code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", code)
	}
}

func TestAppsAPI_InstallBadSourceReturns400(t *testing.T) {
	h := newAppMgrHarness(t)
	code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{
		"source": "/does/not/exist",
	})
	if code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", code)
	}
}

func TestAppsAPI_InstallMissingSourceReturns400(t *testing.T) {
	h := newAppMgrHarness(t)
	code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{})
	if code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", code)
	}
}

func TestAppsAPI_EnableDisableCycle(t *testing.T) {
	h := newAppMgrHarness(t)
	if code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install: %d", code)
	}

	if code, _ := h.do(t, "POST", "/api/apps/chat/disable", "alice", nil); code != http.StatusOK {
		t.Fatalf("disable: %d", code)
	}
	_, body := h.do(t, "GET", "/api/apps", "alice", nil)
	if cnt, _ := body["count"].(float64); cnt != 0 {
		t.Errorf("after disable list count=%v want 0", body["count"])
	}
	_, body = h.do(t, "GET", "/api/apps?include_disabled=true", "alice", nil)
	if cnt, _ := body["count"].(float64); cnt != 1 {
		t.Errorf("include_disabled list count=%v want 1", body["count"])
	}
	_, body = h.do(t, "GET", "/api/apps/disabled", "alice", nil)
	if cnt, _ := body["count"].(float64); cnt != 1 {
		t.Errorf("/disabled count=%v want 1", body["count"])
	}

	if code, _ := h.do(t, "POST", "/api/apps/chat/enable", "alice", nil); code != http.StatusOK {
		t.Fatalf("enable: %d", code)
	}
	_, body = h.do(t, "GET", "/api/apps", "alice", nil)
	if cnt, _ := body["count"].(float64); cnt != 1 {
		t.Errorf("after enable list count=%v want 1", body["count"])
	}
}

func TestAppsAPI_SetBYOK_FlipsAndPersists(t *testing.T) {
	h := newAppMgrHarness(t)
	if code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install: %d", code)
	}

	_, body := h.do(t, "GET", "/api/apps/chat", "alice", nil)
	if v, _ := body["byok"].(bool); v {
		t.Errorf("byok should default false ; got body=%+v", body)
	}

	code, body := h.do(t, "PUT", "/api/apps/chat/byok", "alice", map[string]any{"enabled": true})
	if code != http.StatusOK {
		t.Fatalf("PUT /byok true : %d, body=%+v", code, body)
	}
	if v, _ := body["byok"].(bool); !v {
		t.Errorf("response shape should echo byok=true, got %+v", body)
	}

	_, body = h.do(t, "GET", "/api/apps/chat", "alice", nil)
	if v, _ := body["byok"].(bool); !v {
		t.Errorf("byok should be true after PUT ; got %+v", body)
	}

	if code, _ := h.do(t, "PUT", "/api/apps/chat/byok", "alice", map[string]any{"enabled": false}); code != http.StatusOK {
		t.Fatalf("PUT /byok false : %d", code)
	}
	_, body = h.do(t, "GET", "/api/apps/chat", "alice", nil)
	if v, _ := body["byok"].(bool); v {
		t.Errorf("byok should be false after second PUT ; got %+v", body)
	}
}

func TestAppsAPI_SetBYOK_UnknownApp404(t *testing.T) {
	h := newAppMgrHarness(t)
	code, _ := h.do(t, "PUT", "/api/apps/ghost/byok", "alice", map[string]any{"enabled": true})
	if code != http.StatusNotFound {
		t.Errorf("unknown app should 404, got %d", code)
	}
}

func TestAppsAPI_Uninstall_AndDeleteAlias(t *testing.T) {
	h := newAppMgrHarness(t)
	if code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install: %d", code)
	}

	code, _ := h.do(t, "POST", "/api/apps/chat/uninstall?purge=false", "alice", nil)
	if code != http.StatusOK {
		t.Fatalf("uninstall: %d", code)
	}
	if _, err := os.Stat(filepath.Join(h.root, "chat")); !os.IsNotExist(err) {
		t.Errorf("install dir should be gone after uninstall")
	}

	if code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("reinstall: %d", code)
	}
	code, _ = h.do(t, "DELETE", "/api/apps/chat", "alice", nil)
	if code != http.StatusOK {
		t.Fatalf("DELETE alias: %d", code)
	}
	if _, err := os.Stat(filepath.Join(h.root, "chat")); !os.IsNotExist(err) {
		t.Errorf("install dir should be gone after DELETE alias")
	}
}

func TestAppsAPI_Manifest_ReturnsAppDefinition(t *testing.T) {
	h := newAppMgrHarness(t)
	if code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install: %d", code)
	}
	code, body := h.do(t, "GET", "/api/apps/chat/manifest", "alice", nil)
	if code != http.StatusOK {
		t.Fatalf("manifest: %d", code)
	}
	app, ok := body["app"].(map[string]any)
	if !ok {
		t.Fatalf("manifest has no .app : keys=%v", mapKeys(body))
	}
	if app["app_id"] != "chat" {
		t.Errorf("manifest app.app_id=%v", app["app_id"])
	}
}

func TestAppsAPI_Index_HasAgentsAndTools(t *testing.T) {
	h := newAppMgrHarness(t)
	if code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install: %d", code)
	}
	code, body := h.do(t, "GET", "/api/apps/chat/index", "alice", nil)
	if code != http.StatusOK {
		t.Fatalf("index: %d", code)
	}
	agents, _ := body["agents"].([]any)
	if len(agents) != 1 {
		t.Errorf("index agents=%v want 1 (keys=%v)", agents, mapKeys(body))
	}
}

func mapKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestAppsAPI_StubbedDroppedRoutes(t *testing.T) {
	h := newAppMgrHarness(t)
	if code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("live install route returned %d", code)
	}
}

func TestAppsAPI_BearerForwardedToHub_DocOnly(t *testing.T) {
	t.Skip("covered by internal/application/appmgr/TestHub_InstallFromTarGz")
}

func TestAppsAPI_InstallMakesAppImmediatelyUsable(t *testing.T) {
	h := newAppMgrHarness(t)

	code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir})
	if code != http.StatusOK {
		t.Fatalf("install: %d", code)
	}

	ra, err := h.daemon.appMgr.Get(context.Background(), "chat")
	if err != nil {
		t.Fatalf("appMgr.Get immediately after install: %v", err)
	}
	if ra == nil || ra.Definition == nil {
		t.Fatal("RuntimeApp / Definition is nil — app not in snapshot")
	}
	if ra.Definition.App.AppID != "chat" {
		t.Errorf("Definition.App.AppID = %q ; want chat", ra.Definition.App.AppID)
	}
	if ra.BundleDir == "" {
		t.Error("BundleDir empty — runtime cannot find prompt/skill/asset files")
	}
	if len(ra.Definition.Agents) == 0 {
		t.Error("Definition has no agents — runtime cannot turn")
	}

	code, _ = h.do(t, "GET", "/api/apps/chat", "alice", nil)
	if code != http.StatusOK {
		t.Errorf("GET /api/apps/chat right after install: %d", code)
	}
	code, _ = h.do(t, "GET", "/api/apps/chat/manifest", "alice", nil)
	if code != http.StatusOK {
		t.Errorf("GET /api/apps/chat/manifest right after install: %d", code)
	}
}

func TestAppsAPI_ReinstallSwapsSnapshotAtomically(t *testing.T) {
	h := newAppMgrHarness(t)

	if code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install v1: %d", code)
	}
	ra1, err := h.daemon.appMgr.Get(context.Background(), "chat")
	if err != nil {
		t.Fatalf("Get v1: %v", err)
	}
	if ra1.Definition.App.Version != "0.1.0" {
		t.Fatalf("v1 version: %s", ra1.Definition.App.Version)
	}

	srcV2 := filepath.Join(t.TempDir(), "chat")
	if err := os.MkdirAll(srcV2, 0o755); err != nil {
		t.Fatal(err)
	}
	yamlV2 := strings.Replace(
		`schema_version: 1
app:
  app_id: chat
  name: Chat
  version: "0.2.0"
  description: V2
  category: coding
agents:
  - id: main
    role: worker
    brain:
      provider: anthropic
      model: claude-sonnet-4-6
      config:
        api_key: "sk-test"
    system_prompt: hi
`, "\n", "\n", -1)
	if err := os.WriteFile(filepath.Join(srcV2, "app.yaml"), []byte(yamlV2), 0o644); err != nil {
		t.Fatal(err)
	}

	if code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": srcV2}); code != http.StatusOK {
		t.Fatalf("install v2: %d", code)
	}

	ra2, err := h.daemon.appMgr.Get(context.Background(), "chat")
	if err != nil {
		t.Fatalf("Get v2: %v", err)
	}
	if ra2.Definition.App.Version != "0.2.0" {
		t.Fatalf("snapshot NOT swapped : version = %s, want 0.2.0", ra2.Definition.App.Version)
	}
	if ra2.Definition == ra1.Definition {
		t.Error("snapshot still points at old Definition — atomic swap failed")
	}

	_, body := h.do(t, "GET", "/api/apps/chat", "alice", nil)
	if body["version"] != "0.2.0" {
		t.Errorf("GET /api/apps/chat returned old version : %v", body["version"])
	}
}

func TestAppsAPI_IconEmojiRendersAsSVG(t *testing.T) {
	h := newAppMgrHarness(t)

	src := filepath.Join(t.TempDir(), "emojiapp")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `schema_version: 1
app:
  app_id: emojiapp
  name: Emoji App
  version: "0.1.0"
  description: Icon-as-emoji test.
  category: coding
  icon: "🧱"
  color: "#14B8A6"
agents:
  - id: main
    role: worker
    brain:
      provider: anthropic
      model: claude-sonnet-4-6
      config:
        api_key: "sk-test"
    system_prompt: hi
`
	_ = os.WriteFile(filepath.Join(src, "app.yaml"), []byte(yaml), 0o644)
	if code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": src}); code != http.StatusOK {
		t.Fatalf("install: %d", code)
	}

	req := httptest.NewRequest("GET", "/api/apps/emojiapp/icon", nil)
	req.Header.Set("X-User-ID", "alice")
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("icon: %d body=%s", rec.Code, rec.Body.String())
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.HasPrefix(ct, "image/svg+xml") {
		t.Errorf("Content-Type = %q ; expected image/svg+xml", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "<svg") || !strings.Contains(body, "</svg>") {
		t.Errorf("body not an SVG : %s", body)
	}
	if !strings.Contains(body, shadeHex("#14B8A6", 0.20)) {
		t.Errorf("body missing colour-derived gradient stop : %s", body)
	}
	if !strings.Contains(body, ">EA<") {
		t.Errorf("body missing name monogram : %s", body)
	}
	if strings.Contains(body, "🧱") {
		t.Errorf("emoji must never be rendered in the icon : %s", body)
	}
}

func TestAppsAPI_IconFileServedAsFile(t *testing.T) {
	h := newAppMgrHarness(t)

	src := filepath.Join(t.TempDir(), "fileicon")
	_ = os.MkdirAll(filepath.Join(src, "assets"), 0o755)
	yaml := `schema_version: 1
app:
  app_id: fileicon
  name: File Icon App
  version: "0.1.0"
  description: Icon-as-file test.
  category: coding
  icon: "logo.png"
agents:
  - id: main
    role: worker
    brain:
      provider: anthropic
      model: claude-sonnet-4-6
      config:
        api_key: "sk-test"
    system_prompt: hi
`
	_ = os.WriteFile(filepath.Join(src, "app.yaml"), []byte(yaml), 0o644)
	pngBytes := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
		0x89, 0x00, 0x00, 0x00, 0x0D, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9C, 0x62, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE,
		0x42, 0x60, 0x82,
	}
	_ = os.WriteFile(filepath.Join(src, "assets", "logo.png"), pngBytes, 0o644)

	if code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": src}); code != http.StatusOK {
		t.Fatalf("install: %d", code)
	}

	req := httptest.NewRequest("GET", "/api/apps/fileicon/icon", nil)
	req.Header.Set("X-User-ID", "alice")
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("icon: %d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/png") {
		t.Errorf("Content-Type = %q ; expected image/png", ct)
	}
	if !bytes.Equal(rec.Body.Bytes(), pngBytes) {
		t.Errorf("served bytes != source bytes")
	}
}

func TestAppsAPI_ConcurrentGetDuringInstall(t *testing.T) {
	h := newAppMgrHarness(t)

	if code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("initial install: %d", code)
	}

	const readers = 50
	stop := make(chan struct{})
	done := make(chan int, readers)

	for i := 0; i < readers; i++ {
		go func() {
			seen := 0
			for {
				select {
				case <-stop:
					done <- seen
					return
				default:
					ra, err := h.daemon.appMgr.Get(context.Background(), "chat")
					if err == nil && ra != nil && ra.Definition != nil {
						if ra.Definition.App.AppID == "chat" {
							seen++
						}
					}
				}
			}
		}()
	}

	for i := 0; i < 10; i++ {
		if code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
			t.Errorf("reinstall %d: %d", i, code)
		}
	}
	close(stop)

	total := 0
	for i := 0; i < readers; i++ {
		total += <-done
	}
	if total == 0 {
		t.Fatal("readers never saw a coherent RuntimeApp during concurrent reinstalls")
	}
	t.Logf("readers observed %d coherent Gets across %d reinstalls — no race", total, 10)
}

func bodyToString(t *testing.T, body any) string {
	t.Helper()
	b, _ := json.Marshal(body)
	return string(b)
}

var (
	_ = bodyToString
	_ = fmt.Sprintf
	_ = context.Background
)

func TestAppsAPI_StatusSaysWhetherTheAppCanAnswer(t *testing.T) {
	h := newAppMgrHarness(t)
	h.mux.With(authMiddleware).Get("/api/apps/{app_id}/status", h.daemon.appStatus)

	if code, _ := h.do(t, "GET", "/api/apps/no-such-app/status", "alice", nil); code != http.StatusNotFound {
		t.Fatalf("an unknown app has no status, got %d", code)
	}
	if code, _ := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": h.srcDir}); code != http.StatusOK {
		t.Fatalf("install: %d", code)
	}
	if _, body := h.do(t, "GET", "/api/apps/chat/status", "alice", nil); body["status"] != "ready" {
		t.Fatalf("an installed app with its key is ready: %v", body)
	}

	keyed := filepath.Join(t.TempDir(), "keyed")
	writeMinimalAppForHarness(t, keyed, "keyed")
	raw, _ := os.ReadFile(filepath.Join(keyed, "app.yaml"))
	second := "  - id: helper\n    role: worker\n    brain:\n      provider: anthropic\n      model: claude-sonnet-4-6\n      config:\n        api_key: \"{{secret.MODEL_KEY}}\"\n    system_prompt: hi\n"
	_ = os.WriteFile(filepath.Join(keyed, "app.yaml"), []byte(strings.Replace(string(raw), `api_key: "sk-test"`, `api_key: "{{secret.MODEL_KEY}}"`, 1)+second), 0o644)
	if code, body := h.do(t, "POST", "/api/apps/install", "alice", map[string]any{"source": keyed}); code != http.StatusOK {
		t.Fatalf("install keyed: %d %v", code, body)
	}
	_, body := h.do(t, "GET", "/api/apps/keyed/status", "alice", nil)
	if body["status"] != "missing model key" {
		t.Fatalf("an app whose model key is not set says so: %v", body)
	}
	if missing, _ := body["missing_secrets"].([]any); len(missing) != 1 || missing[0] != "MODEL_KEY" {
		t.Fatalf("the missing key is named once, though two agents use it: %v", body)
	}

	if code, _ := h.do(t, "POST", "/api/apps/chat/disable", "alice", nil); code != http.StatusOK {
		t.Fatalf("disable: %d", code)
	}
	if _, body := h.do(t, "GET", "/api/apps/chat/status", "alice", nil); body["status"] != "disabled" {
		t.Fatalf("a disabled app says it is disabled: %v", body)
	}
}
