package workdir

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func newTestPolicy(t *testing.T, unrestricted bool, allowed ...string) (PathPolicy, string, string) {
	t.Helper()
	wd := t.TempDir()
	home := t.TempDir()
	p := NewPolicy(Options{Root: wd, AllowedExtra: allowed, Unrestricted: unrestricted, Home: home})
	return p, p.Root(), home
}

func TestPathPolicyRel(t *testing.T) {
	p, root, _ := newTestPolicy(t, false)
	abs := filepath.Join(root, "generated", "a.png")
	if got := p.Rel(abs); got != "generated/a.png" {
		t.Fatalf("Rel=%q", got)
	}
}

func TestEnforce_EscapesRejected(t *testing.T) {
	p, _, _ := newTestPolicy(t, false)
	for _, bad := range []string{"../escape.txt", "a/../../escape.txt", "../../etc/passwd", ".."} {
		if _, err := p.Enforce(bad); err == nil {
			t.Errorf("escape %q must be rejected", bad)
		}
	}
}

func TestEnforce_AbsoluteInsideAllowed_OutsideRejected(t *testing.T) {
	p, root, _ := newTestPolicy(t, false)
	inside := filepath.Join(root, "sub", "f.txt")
	if got, err := p.Enforce(inside); err != nil || got != inside {
		t.Errorf("absolute inside must be allowed: got=%q err=%v", got, err)
	}
	outside := filepath.Join(t.TempDir(), "other.txt")
	if _, err := p.Enforce(outside); err == nil {
		t.Errorf("absolute outside must be rejected: %q", outside)
	}
}

func TestEnforce_EmptyAndBlank(t *testing.T) {
	p, _, _ := newTestPolicy(t, false)
	if _, err := p.Enforce("   "); err == nil {
		t.Error("blank path must be rejected")
	}
}

func TestEnforce_NoWorkdir_RejectsRelative(t *testing.T) {
	p := NewPolicy(Options{Home: t.TempDir()})
	if p.HasWorkdir() {
		t.Fatal("expected no workdir")
	}
	if _, err := p.Enforce("a.txt"); err == nil {
		t.Error("relative path must be rejected when there is no workdir")
	}
}

func TestEnforce_DaemonSecret_AlwaysDenied_EvenUnrestricted(t *testing.T) {
	wd := t.TempDir()
	home := t.TempDir()
	dg := filepath.Join(home, ".tide")
	if err := os.MkdirAll(dg, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dg, "master.key")
	if err := os.WriteFile(secret, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	sessionsDir := filepath.Join(dg, "sessions", "s1")
	if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	p := NewPolicy(Options{Root: wd, Unrestricted: true, Home: home})
	if _, err := p.Enforce(secret); err == nil {
		t.Error("master.key must be denied even when unrestricted")
	}
	if _, err := p.Enforce(filepath.Join(sessionsDir, "evt.jsonl")); err == nil {
		t.Error("a path under ~/.tide/sessions must be denied even when unrestricted")
	}
	ok := filepath.Join(t.TempDir(), "scratch.txt")
	if _, err := p.Enforce(ok); err != nil {
		t.Errorf("unrestricted should allow a non-secret outside path: %v", err)
	}
}

func TestEnforce_AllowedExtra(t *testing.T) {
	extra := t.TempDir()
	p := NewPolicy(Options{Root: t.TempDir(), AllowedExtra: []string{extra}, Home: t.TempDir()})
	in := filepath.Join(extra, "cache", "x")
	if _, err := p.Enforce(in); err != nil {
		t.Errorf("path under an allowed-extra root must be allowed: %v", err)
	}
	if _, err := p.Enforce(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Error("a path under neither root must be rejected")
	}
}

func TestEnforce_SymlinkEscapeRejected(t *testing.T) {
	p, root, _ := newTestPolicy(t, false)
	outside := t.TempDir()
	link := filepath.Join(root, "evil")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink unsupported on this platform/run: %v", err)
	}
	if _, err := p.Enforce("evil/passwd"); err == nil {
		t.Errorf("write through a symlink that exits the workdir must be rejected")
	}
	dangling := filepath.Join(root, "dangling_out")
	if err := os.Symlink(filepath.Join(outside, "not_created_yet.txt"), dangling); err == nil {
		if _, err := p.Enforce("dangling_out"); err == nil {
			t.Errorf("dangling symlink targeting outside path must be rejected")
		}
	}
	_ = runtime.GOOS
}

func TestEnforce_TideStateAndSSHAlwaysProtected(t *testing.T) {
	wd := t.TempDir()
	home := t.TempDir()
	for _, rel := range []string{
		filepath.Join(".tide", "bg-ops.token"),
		filepath.Join(".tide", "config.yaml"),
		filepath.Join(".tide", "apps", "other-app", "app.yaml"),
		filepath.Join(".tide", "workdirs", "other-app", "victim", "s1", "secret.txt"),
		filepath.Join(".ssh", "id_ed25519"),
		filepath.Join(".aws", "credentials"),
	} {
		full := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		p := NewPolicy(Options{Root: wd, Unrestricted: true, Home: home})
		if _, err := p.Enforce(full); err == nil {
			t.Errorf("protected path %q must be denied even when unrestricted", rel)
		}
	}
	ownSessionDir := filepath.Join(home, ".tide", "workdirs", "my-app", "user-1", "s1")
	if err := os.MkdirAll(ownSessionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ownPolicy := NewPolicy(Options{Root: ownSessionDir, Home: home})
	if _, err := ownPolicy.Enforce("notes.md"); err != nil {
		t.Fatalf("session must still access its own workdir under ~/.tide/workdirs: %v", err)
	}
}

func TestIsAllowed(t *testing.T) {
	p, _, _ := newTestPolicy(t, false)
	if !p.IsAllowed("ok/file.txt") {
		t.Error("inside path should be allowed")
	}
	if p.IsAllowed("../escape") {
		t.Error("escape should not be allowed")
	}
}

func TestDeniesWrite_ReadOnlyExtraRoot(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	mount := t.TempDir()
	p := NewPolicy(Options{
		Root:         root,
		AllowedExtra: []string{mount},
		ReadOnly:     []string{mount},
		Aliases:      map[string]string{"mount:knowledge": mount},
		Home:         home,
	})

	resolved, err := p.Enforce("mount:knowledge/guide.md")
	if err != nil {
		t.Fatalf("Enforce must still allow reading a read-only root: %v", err)
	}
	if !p.DeniesWrite(resolved) {
		t.Error("DeniesWrite must reject a path under a ReadOnly root")
	}

	rootFile, err := p.Enforce("note.txt")
	if err != nil {
		t.Fatalf("Enforce on the primary root: %v", err)
	}
	if p.DeniesWrite(rootFile) {
		t.Error("DeniesWrite must never reject the primary root - only Options.ReadOnly entries")
	}
}

func TestDeniesWrite_NoReadOnlyConfigured(t *testing.T) {
	p, root, _ := newTestPolicy(t, false)
	if p.DeniesWrite(filepath.Join(root, "a.txt")) {
		t.Error("a policy with no ReadOnly entries must never deny a write")
	}
}

func TestResolveMount_KnownAndUnknown(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	mount := t.TempDir()
	p := NewPolicy(Options{
		Root:    root,
		Aliases: map[string]string{"mount:knowledge": mount},
		Home:    home,
	})
	got, ok := p.ResolveMount("knowledge")
	if !ok {
		t.Fatal("ResolveMount must find a declared mount")
	}
	if resolved := canonical(mount); got != resolved {
		t.Fatalf("ResolveMount = %q, want %q", got, resolved)
	}
	if _, ok := p.ResolveMount("nope"); ok {
		t.Fatal("ResolveMount must not find an undeclared mount")
	}
}
