package appmgr_test

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/pkg/module"
)

func repoManifestsDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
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

func newTestManager(t *testing.T) (appmgr.Manager, string, *gorm.DB) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "appmgr.sqlite")
	gdb, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(gdb); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	root := filepath.Join(t.TempDir(), "apps")
	// The live module registry first, manifests/ second: the order the daemon uses.
	c := compiler.New().WithSources(catalog.RegistrySource{Registry: module.Default}, catalog.DirSource{Dir: repoManifestsDir(t)})
	m, err := appmgr.New(appmgr.Config{
		DB:       gdb,
		Root:     root,
		Compiler: c,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return m, root, gdb
}

func writeMinimalApp(t *testing.T, dir, appID string, extraFiles map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := "schema_version: 1\n" +
		"app:\n" +
		"  app_id: " + appID + "\n" +
		"  name: " + strings.ToUpper(appID[:1]) + appID[1:] + "\n" +
		"  version: \"0.1.0\"\n" +
		"  description: A test app.\n" +
		"  category: coding\n" +
		"  author: tester@example.com\n" +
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
	for rel, content := range extraFiles {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInstall_Local_RoundTrip(t *testing.T) {
	m, root, _ := newTestManager(t)
	src := filepath.Join(t.TempDir(), "chat")
	writeMinimalApp(t, src, "chat", nil)

	ctx := context.Background()
	app, err := m.Install(ctx, src, "")
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if app.AppID != "chat" || app.Version != "0.1.0" || !app.Enabled {
		t.Fatalf("unexpected app: %+v", app)
	}
	artifactPath := filepath.Join(root, "chat", "app.frc")
	if _, err := os.Stat(artifactPath); err != nil {
		t.Fatalf("app.frc not written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "chat", "app.yaml")); err != nil {
		t.Fatalf("app.yaml not copied: %v", err)
	}
	ra, err := m.Get(ctx, "chat")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if ra.Definition.App.AppID != "chat" {
		t.Errorf("Get returned wrong app_id: %s", ra.Definition.App.AppID)
	}
	if !strings.HasSuffix(ra.BundleDir, "chat") {
		t.Errorf("BundleDir not under root: %s", ra.BundleDir)
	}
}

func TestInstall_CopiesEverythingVerbatim(t *testing.T) {
	m, root, _ := newTestManager(t)
	src := filepath.Join(t.TempDir(), "chat")
	writeMinimalApp(t, src, "chat", map[string]string{
		"web/index.html":         "<html>app</html>",
		"web/assets/icon.svg":    "<svg/>",
		"ui/component.tsx":       "export const X = () => null",
		"random_dir/anyfile.txt": "content",
		"prompts/welcome.md":     "# welcome",
	})

	if _, err := m.Install(context.Background(), src, ""); err != nil {
		t.Fatalf("Install: %v", err)
	}

	want := []string{
		"web/index.html",
		"web/assets/icon.svg",
		"ui/component.tsx",
		"random_dir/anyfile.txt",
		"prompts/welcome.md",
	}
	for _, rel := range want {
		p := filepath.Join(root, "chat", rel)
		if _, err := os.Stat(p); err != nil {
			t.Errorf("missing copied file: %s : %v", rel, err)
		}
	}
}

func TestInstall_OverwritesPreviousVersion(t *testing.T) {
	m, root, _ := newTestManager(t)
	srcA := filepath.Join(t.TempDir(), "chat")
	writeMinimalApp(t, srcA, "chat", map[string]string{
		"web/old.html": "old version",
	})
	if _, err := m.Install(context.Background(), srcA, ""); err != nil {
		t.Fatalf("install A: %v", err)
	}

	srcB := filepath.Join(t.TempDir(), "chat")
	if err := os.MkdirAll(srcB, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMinimalApp(t, srcB, "chat", map[string]string{
		"web/new.html": "new version",
	})
	if _, err := m.Install(context.Background(), srcB, ""); err != nil {
		t.Fatalf("install B: %v", err)
	}

	if _, err := os.Stat(filepath.Join(root, "chat", "web", "new.html")); err != nil {
		t.Errorf("new file missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "chat", "web", "old.html")); err == nil {
		t.Error("old file should have been wiped on overwrite")
	}
}

func TestInstall_ReinstallPreservesDisabledState(t *testing.T) {
	m, _, gdb := newTestManager(t)
	src := filepath.Join(t.TempDir(), "chat")
	writeMinimalApp(t, src, "chat", map[string]string{"web/a.html": "a"})
	if _, err := m.Install(context.Background(), src, ""); err != nil {
		t.Fatalf("install: %v", err)
	}
	if err := m.Disable(context.Background(), "chat"); err != nil {
		t.Fatalf("disable: %v", err)
	}

	src2 := filepath.Join(t.TempDir(), "chat")
	if err := os.MkdirAll(src2, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMinimalApp(t, src2, "chat", map[string]string{"web/b.html": "b"})
	if _, err := m.Install(context.Background(), src2, ""); err != nil {
		t.Fatalf("reinstall: %v", err)
	}

	var row models.App
	if err := gdb.First(&row, "app_id = ?", "chat").Error; err != nil {
		t.Fatalf("get row: %v", err)
	}
	if row.Enabled {
		t.Fatal("reinstalling a disabled app must not silently re-enable it")
	}
}

func TestInstall_AppIDMismatchRejected(t *testing.T) {
	m, _, _ := newTestManager(t)
	src := filepath.Join(t.TempDir(), "wrong_name")
	writeMinimalApp(t, src, "chat", nil)

	_, err := m.Install(context.Background(), src, "")
	if !errors.Is(err, appmgr.ErrAppIDMismatch) {
		t.Fatalf("expected ErrAppIDMismatch, got %v", err)
	}
}

// A bare "tide install my-app.yaml" (the shape almost every tutorial's
// single-agent example uses) must install cleanly - no bundle directory
// required, and the file's own name is irrelevant to the app_id check
// (unlike a directory source, which must be named after the app_id).
func TestInstall_SingleFile_RoundTrip(t *testing.T) {
	m, root, _ := newTestManager(t)
	dir := t.TempDir()
	writeMinimalApp(t, dir, "smallest", nil)
	yamlPath := filepath.Join(dir, "app.yaml")
	// Rename away from "app.yaml" to prove the source filename itself
	// (unlike a source directory's name) plays no role in resolution.
	renamed := filepath.Join(dir, "my-app.yaml")
	if err := os.Rename(yamlPath, renamed); err != nil {
		t.Fatal(err)
	}

	app, err := m.Install(context.Background(), renamed, "")
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if app.AppID != "smallest" {
		t.Fatalf("unexpected app: %+v", app)
	}
	if _, err := os.Stat(filepath.Join(root, "smallest", "app.yaml")); err != nil {
		t.Fatalf("app.yaml not installed: %v", err)
	}
}

func TestInstall_SingleFile_NonYAMLExtensionRejected(t *testing.T) {
	m, _, _ := newTestManager(t)
	f := filepath.Join(t.TempDir(), "not-an-app.txt")
	if err := os.WriteFile(f, []byte("app:\n  app_id: x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := m.Install(context.Background(), f, "")
	if !errors.Is(err, appmgr.ErrBadSource) {
		t.Fatalf("expected ErrBadSource, got %v", err)
	}
}

func TestInstall_NoYAMLRejected(t *testing.T) {
	m, _, _ := newTestManager(t)
	src := filepath.Join(t.TempDir(), "empty")
	_ = os.MkdirAll(src, 0o755)

	_, err := m.Install(context.Background(), src, "")
	if !errors.Is(err, appmgr.ErrSourceMissingYAML) {
		t.Fatalf("expected ErrSourceMissingYAML, got %v", err)
	}
}

func TestInstall_NonExistentSourceRejected(t *testing.T) {
	m, _, _ := newTestManager(t)
	_, err := m.Install(context.Background(), "/this/does/not/exist", "")
	if !errors.Is(err, appmgr.ErrBadSource) {
		t.Fatalf("expected ErrBadSource, got %v", err)
	}
}

func TestList_OrderedByName(t *testing.T) {
	m, _, _ := newTestManager(t)
	for _, id := range []string{"zebra", "alpha", "mango"} {
		src := filepath.Join(t.TempDir(), id)
		writeMinimalApp(t, src, id, nil)
		if _, err := m.Install(context.Background(), src, ""); err != nil {
			t.Fatal(err)
		}
	}
	apps, err := m.List(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 3 {
		t.Fatalf("list len: %d", len(apps))
	}
	if !(apps[0].AppID == "alpha" && apps[1].AppID == "mango" && apps[2].AppID == "zebra") {
		t.Errorf("order: %v %v %v", apps[0].AppID, apps[1].AppID, apps[2].AppID)
	}
}

func TestEnableDisable_TogglesSnapshot(t *testing.T) {
	m, _, _ := newTestManager(t)
	src := filepath.Join(t.TempDir(), "chat")
	writeMinimalApp(t, src, "chat", nil)
	if _, err := m.Install(context.Background(), src, ""); err != nil {
		t.Fatal(err)
	}

	if err := m.Disable(context.Background(), "chat"); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	_, err := m.Get(context.Background(), "chat")
	if !errors.Is(err, appmgr.ErrAppDisabled) {
		t.Fatalf("Get after disable: expected ErrAppDisabled, got %v", err)
	}

	if err := m.Enable(context.Background(), "chat"); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	ra, err := m.Get(context.Background(), "chat")
	if err != nil {
		t.Fatalf("Get after enable: %v", err)
	}
	if ra.Meta.AppID != "chat" {
		t.Errorf("Get app_id: %s", ra.Meta.AppID)
	}
}

func TestReload_PicksUpManualEdits(t *testing.T) {
	m, root, _ := newTestManager(t)
	src := filepath.Join(t.TempDir(), "chat")
	writeMinimalApp(t, src, "chat", nil)
	if _, err := m.Install(context.Background(), src, ""); err != nil {
		t.Fatal(err)
	}

	yamlPath := filepath.Join(root, "chat", "app.yaml")
	data, err := os.ReadFile(yamlPath)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(data), `version: "0.1.0"`, `version: "0.2.0"`, 1)
	if err := os.WriteFile(yamlPath, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := m.Reload(context.Background(), "chat"); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	app, err := m.GetApp(context.Background(), "chat")
	if err != nil {
		t.Fatal(err)
	}
	if app.Version != "0.2.0" {
		t.Errorf("version after reload: %s", app.Version)
	}
}

func TestUninstall_RemovesRowAndDir(t *testing.T) {
	m, root, _ := newTestManager(t)
	src := filepath.Join(t.TempDir(), "chat")
	writeMinimalApp(t, src, "chat", nil)
	if _, err := m.Install(context.Background(), src, ""); err != nil {
		t.Fatal(err)
	}

	if err := m.Uninstall(context.Background(), "chat", false); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "chat")); !os.IsNotExist(err) {
		t.Errorf("install dir should be removed: stat err = %v", err)
	}
	if _, err := m.GetApp(context.Background(), "chat"); !errors.Is(err, appmgr.ErrAppNotFound) {
		t.Errorf("expected ErrAppNotFound, got %v", err)
	}
}

func TestUninstall_CleansAppScopedRows(t *testing.T) {
	m, _, gdb := newTestManager(t)
	for _, id := range []string{"chat", "keepme"} {
		src := filepath.Join(t.TempDir(), id)
		writeMinimalApp(t, src, id, nil)
		if _, err := m.Install(context.Background(), src, ""); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(appID string) {
		rows := []any{
			&models.UserAppSecret{UserID: "u1", AppID: appID, Key: "token", Sealed: "secret"},
			&models.UserModuleConfig{ID: "umc-" + appID, UserID: "u1", AppID: appID, ModuleID: "channels", Sealed: "{}"},
			&models.UserAppModelDefault{UserID: "u1", AppID: appID, AgentID: "main", Model: "zen"},
			&models.OAuthState{State: "st-" + appID, UserID: "u1", AppID: appID, Provider: "p", ServerID: "s"},
			&models.ModuleState{ModuleID: "channels", AppID: appID, State: "active"},
			&models.UserSkill{ID: "sk-" + appID, UserID: "u1", AppID: appID, Name: "s1", Instructions: "do x"},
			&models.UserSnippet{ID: "sn-" + appID, UserID: "u1", AppID: appID, Title: "n1", Body: "b"},
		}
		for _, r := range rows {
			if err := gdb.Create(r).Error; err != nil {
				t.Fatalf("seed %s: %v", appID, err)
			}
		}
	}
	seed("chat")
	seed("keepme")

	if err := m.Uninstall(context.Background(), "chat", false); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}

	count := func(model any, appID string) int64 {
		var n int64
		if err := gdb.Model(model).Where("app_id = ?", appID).Count(&n).Error; err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}
	for _, model := range []any{
		&models.UserAppSecret{}, &models.UserModuleConfig{}, &models.UserAppModelDefault{},
		&models.OAuthState{}, &models.ModuleState{}, &models.UserSkill{}, &models.UserSnippet{},
	} {
		if got := count(model, "chat"); got != 0 {
			t.Errorf("%T: chat rows should be purged, got %d", model, got)
		}
		if got := count(model, "keepme"); got != 1 {
			t.Errorf("%T: keepme rows must survive, got %d", model, got)
		}
	}
}

func TestBootstrap_LoadsEnabledOnly(t *testing.T) {
	m, root, gdb := newTestManager(t)
	for _, id := range []string{"alpha", "beta"} {
		src := filepath.Join(t.TempDir(), id)
		writeMinimalApp(t, src, id, nil)
		if _, err := m.Install(context.Background(), src, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Disable(context.Background(), "beta"); err != nil {
		t.Fatal(err)
	}

	c := compiler.New().WithSources(catalog.DirSource{Dir: repoManifestsDir(t)})
	m2, err := appmgr.New(appmgr.Config{
		DB: gdb, Root: root, Compiler: c, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m2.Bootstrap(context.Background()); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	if _, err := m2.Get(context.Background(), "alpha"); err != nil {
		t.Errorf("alpha should be in snapshot: %v", err)
	}
	if _, err := m2.Get(context.Background(), "beta"); !errors.Is(err, appmgr.ErrAppDisabled) {
		t.Errorf("beta should be disabled: got %v", err)
	}
}

func TestBootstrap_AutoDiscoversDiskAppMissingFromDB(t *testing.T) {
	m, root, gdb := newTestManager(t)
	src := filepath.Join(t.TempDir(), "gamma")
	writeMinimalApp(t, src, "gamma", nil)
	if _, err := m.Install(context.Background(), src, ""); err != nil {
		t.Fatal(err)
	}
	if err := gdb.Exec("DELETE FROM apps WHERE app_id = ?", "gamma").Error; err != nil {
		t.Fatal(err)
	}

	c := compiler.New().WithSources(catalog.DirSource{Dir: repoManifestsDir(t)})
	m2, err := appmgr.New(appmgr.Config{
		DB: gdb, Root: root, Compiler: c, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m2.Bootstrap(context.Background()); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	if _, err := m2.Get(context.Background(), "gamma"); err != nil {
		t.Errorf("disk app gamma should be auto-loaded at boot: %v", err)
	}
	app, err := m2.GetApp(context.Background(), "gamma")
	if err != nil {
		t.Fatalf("gamma should be re-registered: %v", err)
	}
	if !app.Enabled {
		t.Errorf("auto-discovered app should be enabled, got %+v", app)
	}
}

func TestConcurrent_SameApp_Serialized(t *testing.T) {
	m, _, _ := newTestManager(t)
	srcs := make([]string, 10)
	for i := range srcs {
		src := filepath.Join(t.TempDir(), "chat")
		writeMinimalApp(t, src, "chat", nil)
		srcs[i] = src
	}

	var wg sync.WaitGroup
	var failures atomic.Int64
	for _, s := range srcs {
		s := s
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := m.Install(context.Background(), s, ""); err != nil {
				failures.Add(1)
				t.Logf("install: %v", err)
			}
		}()
	}
	wg.Wait()
	if failures.Load() != 0 {
		t.Errorf("%d/%d concurrent installs failed", failures.Load(), len(srcs))
	}
	ra, err := m.Get(context.Background(), "chat")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if ra.Definition.App.AppID != "chat" {
		t.Errorf("post-concurrent app_id: %s", ra.Definition.App.AppID)
	}
}

func TestConcurrent_DifferentApps_Parallel(t *testing.T) {
	m, _, _ := newTestManager(t)
	var wg sync.WaitGroup
	for i, name := range []string{"a", "b", "c", "d", "e"} {
		i, name := i, name
		wg.Add(1)
		go func() {
			defer wg.Done()
			src := filepath.Join(t.TempDir(), name)
			writeMinimalApp(t, src, name, nil)
			if _, err := m.Install(context.Background(), src, ""); err != nil {
				t.Errorf("install %d %s: %v", i, name, err)
			}
		}()
	}
	wg.Wait()
	apps, _ := m.List(context.Background(), false)
	if len(apps) != 5 {
		t.Errorf("expected 5 apps, got %d", len(apps))
	}
}

func buildTarGz(t *testing.T, dir string) []byte {
	t.Helper()
	var buf strings.Builder
	gz := gzip.NewWriter(&writerAt{&buf})
	tw := tar.NewWriter(gz)

	err := filepath.Walk(dir, func(p string, fi os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		hdr, err := tar.FileInfoHeader(fi, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if fi.Mode().IsRegular() {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			_, err = io.Copy(tw, f)
			f.Close()
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("tar build: %v", err)
	}
	tw.Close()
	gz.Close()
	return []byte(buf.String())
}

type writerAt struct{ b *strings.Builder }

func (w *writerAt) Write(p []byte) (int, error) { return w.b.Write(p) }

func TestBrokenApp_FlaggedNotBlocking(t *testing.T) {
	m, root, gdb := newTestManager(t)
	src := filepath.Join(t.TempDir(), "gamma")
	writeMinimalApp(t, src, "gamma", nil)
	if _, err := m.Install(context.Background(), src, ""); err != nil {
		t.Fatal(err)
	}
	artifactFile := filepath.Join(root, "gamma", "app.frc")
	if err := os.WriteFile(artifactFile, []byte("FRTC-corrupt-\x00\x00"), 0o644); err != nil {
		t.Fatal(err)
	}

	c := compiler.New().WithSources(catalog.DirSource{Dir: repoManifestsDir(t)})
	m2, err := appmgr.New(appmgr.Config{
		DB: gdb, Root: root, Compiler: c, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m2.Bootstrap(context.Background()); err != nil {
		t.Fatalf("Bootstrap must not fail on a broken app: %v", err)
	}

	broken := m2.BrokenApps()
	if len(broken) != 1 || broken[0].AppID != "gamma" {
		t.Fatalf("BrokenApps = %+v, want [gamma]", broken)
	}
	if broken[0].Reason == "" {
		t.Error("broken app must carry a reason")
	}
	if _, err := m2.Get(context.Background(), "gamma"); err == nil {
		t.Error("Get on a broken app should fail, not serve a corrupt bundle")
	}

	if err := m2.Reload(context.Background(), "gamma"); err != nil {
		t.Fatalf("Reload should recompile from source: %v", err)
	}
	if n := len(m2.BrokenApps()); n != 0 {
		t.Errorf("after Reload, BrokenApps = %d, want 0", n)
	}
	if _, err := m2.Get(context.Background(), "gamma"); err != nil {
		t.Errorf("gamma should be healthy after Reload: %v", err)
	}
}

func TestInstall_IncompatibleApp(t *testing.T) {
	m, _, _ := newTestManager(t)
	src := filepath.Join(t.TempDir(), "future-app")
	writeMinimalApp(t, src, "future-app", nil)
	ay := filepath.Join(src, "app.yaml")
	b, _ := os.ReadFile(ay)
	patched := string(b) + "\ntools:\n  modules:\n    time_machine: {}\n"
	if err := os.WriteFile(ay, []byte(patched), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := m.Install(context.Background(), src, "")
	if err == nil {
		t.Fatal("install of an app with an unknown module should fail")
	}
	if !errors.Is(err, appmgr.ErrIncompatible) {
		t.Errorf("want ErrIncompatible (needs newer daemon), got: %v", err)
	}
}

func TestBootstrap_RebuildsAMissingCompiledFileFromTheAppSource(t *testing.T) {
	m, root, gdb := newTestManager(t)
	src := filepath.Join(t.TempDir(), "delta--draft")
	writeMinimalApp(t, src, "delta--draft", nil)
	if _, err := m.Install(context.Background(), src, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "delta--draft", "app.frc")); err != nil {
		t.Fatal(err)
	}
	c := compiler.New().WithSources(catalog.DirSource{Dir: repoManifestsDir(t)})
	m2, err := appmgr.New(appmgr.Config{
		DB: gdb, Root: root, Compiler: c, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m2.Bootstrap(context.Background()); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if _, err := m2.Get(context.Background(), "delta--draft"); err != nil {
		t.Fatalf("an app whose compiled file vanished is rebuilt from its app.yaml, not skipped: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "delta--draft", "app.frc")); err != nil {
		t.Fatal("the compiled file is written back")
	}
}
