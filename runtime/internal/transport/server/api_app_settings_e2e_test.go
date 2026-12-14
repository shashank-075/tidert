package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/go-chi/chi/v5"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
	"github.com/tidert/tidert/runtime/internal/application/modulesettings"
	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/infrastructure/modules/database"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/platform/config"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

type moduleSettingsHarness struct {
	mux    *chi.Mux
	daemon *Daemon
	appMgr appmgr.Manager
}

func newModuleSettingsHarness(t *testing.T) *moduleSettingsHarness {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "modsettings-srv.sqlite")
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
	c := compiler.New().WithSources(catalog.DirSource{Dir: repoManifestsDirForServer(t)})

	mgr, err := appmgr.New(appmgr.Config{
		DB:       gdb,
		Root:     root,
		Compiler: c,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	reg := pkgmodule.NewRegistry()
	reg.MustRegister(func() domainmodule.Module { return database.New() })

	sealer, err := mcpoauth.NewSealer(filepath.Join(t.TempDir(), "key"))
	if err != nil {
		t.Fatal(err)
	}
	store := modulesettings.NewStore(gdb, sealer)

	cfg := &config.Config{Apps: config.Apps{Root: root}}
	d := &Daemon{
		cfg:            cfg,
		logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		gdb:            gdb,
		appMgr:         mgr,
		modules:        reg,
		moduleSettings: store,
	}

	r := chi.NewRouter()
	r.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		r.Get("/api/apps/{app_id}/module-settings", d.appModuleSettings)
		r.Put("/api/apps/{app_id}/modules/{module_id}/config", d.setAppModuleConfig)
	})

	return &moduleSettingsHarness{mux: r, daemon: d, appMgr: mgr}
}

func (h *moduleSettingsHarness) do(t *testing.T, method, path, userID string, body any) (int, map[string]any) {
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

func writeModuleTestApp(t *testing.T, appID string, editableYAML string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), appID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := "schema_version: 1\n" +
		"app:\n" +
		"  app_id: " + appID + "\n" +
		"  name: Module Test\n" +
		"  version: \"0.1.0\"\n" +
		"tools:\n" +
		"  modules:\n" +
		"    database:\n" +
		editableYAML +
		"agents:\n" +
		"  - id: main\n" +
		"    role: worker\n" +
		"    brain:\n" +
		"      provider: anthropic\n" +
		"      model: claude-sonnet-4-6\n" +
		"      config:\n" +
		"        api_key: \"sk-test\"\n" +
		"    system_prompt: hi\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func modulesListFromResponse(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	raw, _ := body["modules"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, r := range raw {
		if m, ok := r.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func hasModule(modules []map[string]any, moduleID string) bool {
	for _, m := range modules {
		if m["module_id"] == moduleID {
			return true
		}
	}
	return false
}

func TestAppModuleSettings_HidesNonEditableModule(t *testing.T) {
	h := newModuleSettingsHarness(t)
	ctx := t.Context()
	src := writeModuleTestApp(t, "modtest-hidden", "")

	if _, err := h.appMgr.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility: appmgr.VisibilityDebug, OwnerUserID: "alice", Origin: appmgr.OriginStudio,
	}); err != nil {
		t.Fatalf("install: %v", err)
	}

	code, body := h.do(t, "GET", "/api/apps/modtest-hidden/module-settings", "alice", nil)
	if code != 200 {
		t.Fatalf("status=%d body=%v", code, body)
	}
	modules := modulesListFromResponse(t, body)
	if hasModule(modules, "database") {
		t.Fatalf("database module must be absent (not editable), got: %v", modules)
	}
}

func TestAppModuleSettings_ShowsEditableModule(t *testing.T) {
	h := newModuleSettingsHarness(t)
	ctx := t.Context()
	src := writeModuleTestApp(t, "modtest-shown", "      editable: true\n")

	if _, err := h.appMgr.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility: appmgr.VisibilityDebug, OwnerUserID: "alice", Origin: appmgr.OriginStudio,
	}); err != nil {
		t.Fatalf("install: %v", err)
	}

	code, body := h.do(t, "GET", "/api/apps/modtest-shown/module-settings", "alice", nil)
	if code != 200 {
		t.Fatalf("status=%d body=%v", code, body)
	}
	modules := modulesListFromResponse(t, body)
	if !hasModule(modules, "database") {
		t.Fatalf("database module must be visible (editable: true), got: %v", modules)
	}
}

func TestSetAppModuleConfig_RejectsWriteWhenNotEditable(t *testing.T) {
	h := newModuleSettingsHarness(t)
	ctx := t.Context()
	src := writeModuleTestApp(t, "modtest-locked-write", "")

	if _, err := h.appMgr.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility: appmgr.VisibilityDebug, OwnerUserID: "alice", Origin: appmgr.OriginStudio,
	}); err != nil {
		t.Fatalf("install: %v", err)
	}

	code, body := h.do(t, "PUT", "/api/apps/modtest-locked-write/modules/database/config", "alice",
		map[string]any{"allow_raw_dsn": true})
	if code != 403 {
		t.Fatalf("status=%d body=%v, want 403 module_locked", code, body)
	}
	if body["error"] != "module_locked" {
		t.Fatalf("error=%v, want module_locked", body["error"])
	}
}

func TestSetAppModuleConfig_AllowsWriteWhenEditable(t *testing.T) {
	h := newModuleSettingsHarness(t)
	ctx := t.Context()
	src := writeModuleTestApp(t, "modtest-editable-write", "      editable: true\n")

	if _, err := h.appMgr.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility: appmgr.VisibilityDebug, OwnerUserID: "alice", Origin: appmgr.OriginStudio,
	}); err != nil {
		t.Fatalf("install: %v", err)
	}

	code, body := h.do(t, "PUT", "/api/apps/modtest-editable-write/modules/database/config", "alice",
		map[string]any{"allow_raw_dsn": true})
	if code != 200 {
		t.Fatalf("status=%d body=%v", code, body)
	}

	code, body = h.do(t, "GET", "/api/apps/modtest-editable-write/module-settings", "alice", nil)
	if code != 200 {
		t.Fatalf("status=%d body=%v", code, body)
	}
	modules := modulesListFromResponse(t, body)
	if !hasModule(modules, "database") {
		t.Fatalf("database module must be visible after an accepted write, got: %v", modules)
	}
	for _, m := range modules {
		if m["module_id"] != "database" {
			continue
		}
		val, _ := m["value"].(map[string]any)
		if val["allow_raw_dsn"] != true {
			t.Fatalf("write did not persist: value=%v", val)
		}
	}
}

func TestAppModuleSettings_RedeployTogglingEditableChangesVisibility(t *testing.T) {
	h := newModuleSettingsHarness(t)
	ctx := t.Context()
	src := writeModuleTestApp(t, "modtest-toggle", "")

	if _, err := h.appMgr.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility: appmgr.VisibilityDebug, OwnerUserID: "alice", Origin: appmgr.OriginStudio,
	}); err != nil {
		t.Fatalf("first install: %v", err)
	}
	code, body := h.do(t, "GET", "/api/apps/modtest-toggle/module-settings", "alice", nil)
	if code != 200 || hasModule(modulesListFromResponse(t, body), "database") {
		t.Fatalf("expected hidden on first install, code=%d body=%v", code, body)
	}

	editable := writeModuleTestApp(t, "modtest-toggle", "      editable: true\n")
	if _, err := h.appMgr.InstallWithOpts(ctx, editable, "", appmgr.InstallOpts{
		Visibility: appmgr.VisibilityDebug, OwnerUserID: "alice", Origin: appmgr.OriginStudio,
	}); err != nil {
		t.Fatalf("redeploy: %v", err)
	}
	code, body = h.do(t, "GET", "/api/apps/modtest-toggle/module-settings", "alice", nil)
	if code != 200 || !hasModule(modulesListFromResponse(t, body), "database") {
		t.Fatalf("expected visible after redeploy with editable:true, code=%d body=%v", code, body)
	}
}
