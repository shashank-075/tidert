package connector

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/workdir"
)

func TestResolveInWorkdir_ALinkOutOfTheWorkspaceIsRefused(t *testing.T) {
	wd := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(wd, "leak")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd, "report.pdf"), []byte("r"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := workdir.WithPathPolicy(context.Background(), workdir.NewPolicy(workdir.Options{Root: wd, Unrestricted: true}))
	m := &Module{}
	for _, rel := range []string{"leak/secret", "leak/new-download.bin", "leak"} {
		if abs, err := m.resolveInWorkdir(ctx, rel); err == nil {
			t.Errorf("%q followed a link out of the workspace to %s", rel, abs)
		}
	}
	for _, rel := range []string{"report.pdf", "out/new.pdf", "../report.pdf"} {
		abs, err := m.resolveInWorkdir(ctx, rel)
		if err != nil {
			t.Errorf("%q stays in the workspace: %v", rel, err)
			continue
		}
		if r, _ := filepath.Rel(wd, abs); r == ".." || filepath.IsAbs(r) || len(r) > 1 && r[:2] == ".." {
			t.Errorf("%q resolved outside: %s", rel, abs)
		}
	}
}
