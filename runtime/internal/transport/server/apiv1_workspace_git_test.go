package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestV1InspectGitRepo_AWorkspaceCannotMakeTheDaemonReadFilesOutsideAGitDir(t *testing.T) {
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	secret := t.TempDir()
	write(filepath.Join(secret, "HEAD"), "SECRETVALUE-head")
	write(filepath.Join(secret, "token"), "SECRETVALUE-token")

	ws := t.TempDir()
	write(filepath.Join(ws, ".git"), "gitdir: "+secret)
	if info := v1InspectGitRepo(ws); info != nil && info.Head != "" {
		t.Fatalf("a .git file pointing at any directory exposed %q", info.Head)
	}

	ws2 := t.TempDir()
	write(filepath.Join(ws2, ".git", "HEAD"), "ref: token")
	write(filepath.Join(ws2, ".git", "commondir"), secret)
	if info := v1InspectGitRepo(ws2); info == nil || info.Head != "" {
		t.Fatalf("a ref outside refs/ under a foreign commondir exposed %+v", info)
	}

	main := t.TempDir()
	write(filepath.Join(main, ".git", "refs", "heads", "main"), "0123456789abcdef0123456789abcdef01234567")
	write(filepath.Join(main, ".git", "worktrees", "wt", "HEAD"), "ref: refs/heads/main")
	write(filepath.Join(main, ".git", "worktrees", "wt", "commondir"), "../..")
	wt := t.TempDir()
	write(filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(main, ".git", "worktrees", "wt"))
	if info := v1InspectGitRepo(wt); info == nil || info.Branch != "main" || info.Head != "0123456" {
		t.Fatalf("a real git worktree still reads its branch and commit: %+v", info)
	}
}
