package appmgr_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
)

func newTestManagerCloud(t *testing.T) appmgr.Manager {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "appmgr-cloud.sqlite")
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
	c := compiler.New().WithSources(catalog.DirSource{Dir: repoManifestsDir(t)})
	m, err := appmgr.New(appmgr.Config{
		DB:       gdb,
		Root:     root,
		Compiler: c,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Cloud:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func writeAppWithLockedBYOK(t *testing.T, appID string, locked *bool, editable *bool) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), appID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockedBlock := ""
	if locked != nil || editable != nil {
		lockedBlock = "  locked:\n"
		if locked != nil {
			lockedBlock += "    byok: " + boolYAML(*locked) + "\n"
		}
		if editable != nil {
			lockedBlock += "    byok_editable: " + boolYAML(*editable) + "\n"
		}
	}
	yaml := "schema_version: 1\n" +
		"app:\n" +
		"  app_id: " + appID + "\n" +
		"  name: Locked BYOK Test\n" +
		"  version: \"0.1.0\"\n" +
		"  description: A test app.\n" +
		"runtime:\n" +
		lockedBlock +
		"agents:\n" +
		"  - id: main\n" +
		"    role: worker\n" +
		"    brain:\n" +
		"      provider: ollama\n" +
		"      backend: openai_compat\n" +
		"      model: qwen2.5:3b\n" +
		"      config:\n" +
		"        base_url: http://localhost:11434/v1\n" +
		"        api_key: ollama\n" +
		"    system_prompt: hi\n"
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func boolYAML(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func TestInstallWithOpts_LockedBYOK_AppliesOnFirstInstall(t *testing.T) {
	m, _, _ := newTestManager(t)
	ctx := context.Background()
	locked := true
	src := writeAppWithLockedBYOK(t, "locked-byok-app", &locked, nil)

	meta, err := m.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility:  appmgr.VisibilityDebug,
		OwnerUserID: "alice",
		Origin:      appmgr.OriginStudio,
	})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if !meta.BYOK {
		t.Fatal("runtime.locked.byok: true must set BYOK on the very first install")
	}
}

func TestInstallWithOpts_LockedBYOK_OverridesManualToggleOnRedeploy(t *testing.T) {
	m, _, _ := newTestManager(t)
	ctx := context.Background()
	unlocked := writeAppWithLockedBYOK(t, "locked-byok-app-2", nil, nil)

	if _, err := m.InstallWithOpts(ctx, unlocked, "", appmgr.InstallOpts{
		Visibility:  appmgr.VisibilityDebug,
		OwnerUserID: "alice",
		Origin:      appmgr.OriginStudio,
	}); err != nil {
		t.Fatalf("first install: %v", err)
	}
	if err := m.SetBYOK(ctx, "locked-byok-app-2", true); err != nil {
		t.Fatalf("SetBYOK: %v", err)
	}

	locked := false
	relocked := writeAppWithLockedBYOK(t, "locked-byok-app-2", &locked, nil)
	meta, err := m.InstallWithOpts(ctx, relocked, "", appmgr.InstallOpts{
		Visibility:  appmgr.VisibilityDebug,
		OwnerUserID: "alice",
		Origin:      appmgr.OriginStudio,
	})
	if err != nil {
		t.Fatalf("redeploy: %v", err)
	}
	if meta.BYOK {
		t.Fatal("runtime.locked.byok: false must override an earlier manual SetBYOK(true) on redeploy")
	}
}

func TestInstallWithOpts_UnlockedBYOK_SurvivesRedeploy(t *testing.T) {
	m, _, _ := newTestManager(t)
	ctx := context.Background()
	src := writeAppWithLockedBYOK(t, "unlocked-byok-app", nil, nil)

	if _, err := m.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility:  appmgr.VisibilityDebug,
		OwnerUserID: "alice",
		Origin:      appmgr.OriginStudio,
	}); err != nil {
		t.Fatalf("first install: %v", err)
	}
	if err := m.SetBYOK(ctx, "unlocked-byok-app", true); err != nil {
		t.Fatalf("SetBYOK: %v", err)
	}

	meta, err := m.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility:  appmgr.VisibilityDebug,
		OwnerUserID: "alice",
		Origin:      appmgr.OriginStudio,
	})
	if err != nil {
		t.Fatalf("redeploy: %v", err)
	}
	if !meta.BYOK {
		t.Fatal("an unlocked app's manually-set BYOK must survive a redeploy that doesn't declare runtime.locked.byok")
	}
}

func TestSetBYOK_RejectedWhenHardLocked(t *testing.T) {
	m, _, _ := newTestManager(t)
	ctx := context.Background()
	locked := true
	src := writeAppWithLockedBYOK(t, "hard-locked-app", &locked, nil)

	if _, err := m.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility:  appmgr.VisibilityDebug,
		OwnerUserID: "alice",
		Origin:      appmgr.OriginHub,
	}); err != nil {
		t.Fatalf("install: %v", err)
	}

	err := m.SetBYOK(ctx, "hard-locked-app", false)
	if !errors.Is(err, appmgr.ErrBYOKLocked) {
		t.Fatalf("SetBYOK on a hard-locked app: want ErrBYOKLocked, got %v", err)
	}
}

func TestSetBYOK_AllowedWhenEditable(t *testing.T) {
	m, _, _ := newTestManager(t)
	ctx := context.Background()
	locked, editable := true, true
	src := writeAppWithLockedBYOK(t, "editable-locked-app", &locked, &editable)

	meta, err := m.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility:  appmgr.VisibilityDebug,
		OwnerUserID: "alice",
		Origin:      appmgr.OriginStudio,
	})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if !meta.BYOK {
		t.Fatal("byok_editable: true still starts from the publisher's default on first install")
	}

	if err := m.SetBYOK(ctx, "editable-locked-app", false); err != nil {
		t.Fatalf("SetBYOK on an editable-locked app: %v", err)
	}
}

func TestInstallWithOpts_EditableLocked_UserOverrideSurvivesRedeploy(t *testing.T) {
	m, _, _ := newTestManager(t)
	ctx := context.Background()
	locked, editable := true, true
	src := writeAppWithLockedBYOK(t, "editable-locked-app-2", &locked, &editable)

	if _, err := m.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility:  appmgr.VisibilityDebug,
		OwnerUserID: "alice",
		Origin:      appmgr.OriginStudio,
	}); err != nil {
		t.Fatalf("first install: %v", err)
	}
	if err := m.SetBYOK(ctx, "editable-locked-app-2", false); err != nil {
		t.Fatalf("SetBYOK: %v", err)
	}

	meta, err := m.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility:  appmgr.VisibilityDebug,
		OwnerUserID: "alice",
		Origin:      appmgr.OriginStudio,
	})
	if err != nil {
		t.Fatalf("redeploy: %v", err)
	}
	if meta.BYOK {
		t.Fatal("an installer's explicit override under byok_editable must survive a redeploy of the same manifest")
	}
}

func TestInstallWithOpts_HardLock_ClearsPriorUserOverride(t *testing.T) {
	m, _, _ := newTestManager(t)
	ctx := context.Background()
	locked, editable := true, true
	src := writeAppWithLockedBYOK(t, "editable-locked-app-3", &locked, &editable)

	if _, err := m.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility:  appmgr.VisibilityDebug,
		OwnerUserID: "alice",
		Origin:      appmgr.OriginStudio,
	}); err != nil {
		t.Fatalf("first install: %v", err)
	}
	if err := m.SetBYOK(ctx, "editable-locked-app-3", false); err != nil {
		t.Fatalf("SetBYOK: %v", err)
	}

	notEditable := false
	relocked := writeAppWithLockedBYOK(t, "editable-locked-app-3", &locked, &notEditable)
	meta, err := m.InstallWithOpts(ctx, relocked, "", appmgr.InstallOpts{
		Visibility:  appmgr.VisibilityDebug,
		OwnerUserID: "alice",
		Origin:      appmgr.OriginHub,
	})
	if err != nil {
		t.Fatalf("redeploy: %v", err)
	}
	if !meta.BYOK {
		t.Fatal("switching to a hard lock must reassert the publisher's value even over a prior editable override")
	}
	if err := m.SetBYOK(ctx, "editable-locked-app-3", true); !errors.Is(err, appmgr.ErrBYOKLocked) {
		t.Fatalf("app is hard-locked again: want ErrBYOKLocked, got %v", err)
	}
}

func TestSetBYOK_CloudRejectsUnlockedAppByDefault(t *testing.T) {
	m := newTestManagerCloud(t)
	ctx := context.Background()
	src := writeAppWithLockedBYOK(t, "cloud-unlocked-app", nil, nil)

	if _, err := m.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility: appmgr.VisibilityDebug, OwnerUserID: "alice", Origin: appmgr.OriginHub,
	}); err != nil {
		t.Fatalf("install: %v", err)
	}

	if err := m.SetBYOK(ctx, "cloud-unlocked-app", true); !errors.Is(err, appmgr.ErrBYOKLocked) {
		t.Fatalf("unlocked app on a cloud host: want ErrBYOKLocked by default, got %v", err)
	}
}

func TestSetBYOK_DesktopAllowsUnlockedAppByDefault(t *testing.T) {
	m, _, _ := newTestManager(t)
	ctx := context.Background()
	src := writeAppWithLockedBYOK(t, "desktop-unlocked-app", nil, nil)

	if _, err := m.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility: appmgr.VisibilityDebug, OwnerUserID: "alice", Origin: appmgr.OriginStudio,
	}); err != nil {
		t.Fatalf("install: %v", err)
	}

	if err := m.SetBYOK(ctx, "desktop-unlocked-app", true); err != nil {
		t.Fatalf("unlocked app on a desktop host must stay freely toggleable: %v", err)
	}
}

func TestSetBYOK_CloudExplicitEditableWithoutPinnedValue(t *testing.T) {
	m := newTestManagerCloud(t)
	ctx := context.Background()
	editable := true
	src := writeAppWithLockedBYOK(t, "cloud-explicit-editable", nil, &editable)

	if _, err := m.InstallWithOpts(ctx, src, "", appmgr.InstallOpts{
		Visibility: appmgr.VisibilityDebug, OwnerUserID: "alice", Origin: appmgr.OriginStudio,
	}); err != nil {
		t.Fatalf("install: %v", err)
	}

	if err := m.SetBYOK(ctx, "cloud-explicit-editable", true); err != nil {
		t.Fatalf("byok_editable: true alone (no pinned value) must allow the toggle on cloud: %v", err)
	}
}
