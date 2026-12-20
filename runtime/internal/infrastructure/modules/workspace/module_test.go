package workspace

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/infrastructure/gitrepo"
)

func mj(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func filesOf(t *testing.T, res any) []gitrepo.Change {
	t.Helper()
	data, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("result data not a map: %T", res)
	}
	files, ok := data["files"].([]gitrepo.Change)
	if !ok {
		t.Fatalf("files not []gitrepo.Change: %T", data["files"])
	}
	return files
}

func TestModule_BaselineChangesDiffCommit(t *testing.T) {
	dir := t.TempDir()
	m := New()
	ctx := context.Background()

	res, err := m.baseline(ctx, mj(map[string]any{"workdir": dir}))
	if err != nil || !res.Success {
		t.Fatalf("baseline(empty): err=%v res=%+v", err, res)
	}
	if created, _ := res.Data.(map[string]any)["created"].(bool); created {
		t.Fatalf("baseline must NOT create on an empty workdir: %+v", res.Data)
	}
	if _, serr := os.Stat(filepath.Join(dir, ".tide")); !os.IsNotExist(serr) {
		t.Fatal(".tide was created on an empty workdir")
	}

	if err := os.WriteFile(filepath.Join(dir, "app.js"), []byte("const a = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = m.baseline(ctx, mj(map[string]any{"workdir": dir}))
	if err != nil || !res.Success {
		t.Fatalf("baseline(populated): err=%v res=%+v", err, res)
	}
	if created, _ := res.Data.(map[string]any)["created"].(bool); !created {
		t.Fatalf("baseline should create once the workdir has content: %+v", res.Data)
	}
	res, _ = m.changes(ctx, mj(map[string]any{"workdir": dir}))
	if files := filesOf(t, res.Data); len(files) != 0 {
		t.Fatalf("scaffolded files must be the baseline, not changes: %+v", files)
	}

	if err := os.WriteFile(filepath.Join(dir, "app.js"), []byte("const a = 2\nconst b = 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = m.changes(ctx, mj(map[string]any{"workdir": dir}))
	if err != nil || !res.Success {
		t.Fatalf("changes: err=%v res=%+v", err, res)
	}
	files := filesOf(t, res.Data)
	if len(files) != 1 || files[0].Path != "app.js" || files[0].Status != "modified" {
		t.Fatalf("the edit should show as a modified change: %+v", files)
	}

	res, err = m.diff(ctx, mj(map[string]any{"workdir": dir, "path": "app.js"}))
	if err != nil || !res.Success {
		t.Fatalf("diff: err=%v res=%+v", err, res)
	}
	d := res.Data.(map[string]any)
	if !strings.Contains(d["unified"].(string), "+const a = 2") {
		t.Fatalf("diff unified missing the edit:\n%s", d["unified"])
	}

	res, err = m.approve(ctx, mj(map[string]any{"workdir": dir, "paths": []string{"app.js"}, "message": "ship"}))
	if err != nil || !res.Success {
		t.Fatalf("approve: err=%v res=%+v", err, res)
	}
	if sha, _ := res.Data.(map[string]any)["sha"].(string); sha == "" {
		t.Fatal("approve returned no sha")
	}

	res, _ = m.changes(ctx, mj(map[string]any{"workdir": dir}))
	if files := filesOf(t, res.Data); len(files) != 0 {
		t.Fatalf("should be clean after approve, got %+v", files)
	}

	res, err = m.history(ctx, mj(map[string]any{"workdir": dir, "path": "app.js"}))
	if err != nil || !res.Success {
		t.Fatalf("history: err=%v res=%+v", err, res)
	}
	revs, _ := res.Data.(map[string]any)["revisions"].([]gitrepo.Revision)
	if len(revs) == 0 || revs[len(revs)-1].Message != "ship" {
		t.Fatalf("history must include the approval revision labelled 'ship': %+v", res.Data)
	}
}

func TestModule_RepoCacheReused(t *testing.T) {
	dir := t.TempDir()
	m := New()
	r1, err := m.repo(dir)
	if err != nil {
		t.Fatal(err)
	}
	r2, _ := m.repo(dir)
	if r1 != r2 {
		t.Fatal("repo cache must return the same instance for the same workdir")
	}
}

func TestModule_ValidatesParams(t *testing.T) {
	m := New()
	ctx := context.Background()
	if res, _ := m.changes(ctx, mj(map[string]any{})); res.Success || res.Error == "" {
		t.Fatal("changes without workdir must error")
	}
	if res, _ := m.diff(ctx, mj(map[string]any{"workdir": "x"})); res.Success || res.Error == "" {
		t.Fatal("diff without path must error")
	}
	if res, _ := m.baseline(ctx, mj(map[string]any{})); res.Success || res.Error == "" {
		t.Fatal("baseline without workdir must error")
	}
}

func TestModule_RejectWithoutPathsChangesNothingUnlessAllIsAsked(t *testing.T) {
	ctx := context.Background()
	managed := t.TempDir()
	m := New()
	if err := os.WriteFile(filepath.Join(managed, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res, err := m.baseline(ctx, mj(map[string]any{"workdir": managed})); err != nil || !res.Success {
		t.Fatalf("baseline: %v %+v", err, res)
	}
	if err := os.WriteFile(filepath.Join(managed, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res, err := m.reject(ctx, mj(map[string]any{"workdir": managed})); err != nil || !res.Success {
		t.Fatalf("reject: %v %+v", err, res)
	}
	if b, _ := os.ReadFile(filepath.Join(managed, "a.txt")); string(b) != "two\n" {
		t.Fatalf("a reject with no paths and no all changed the file: %q", b)
	}
	if res, err := m.reject(ctx, mj(map[string]any{"workdir": managed, "all": true})); err != nil || !res.Success {
		t.Fatalf("reject all: %v %+v", err, res)
	}
	if b, _ := os.ReadFile(filepath.Join(managed, "a.txt")); string(b) != "one\n" {
		t.Fatalf("reject all did not restore the baseline: %q", b)
	}

	own := t.TempDir()
	if out, err := exec.Command("git", "-C", own, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git not available: %v %s", err, out)
	}
	for _, args := range [][]string{{"config", "user.email", "t@example.com"}, {"config", "user.name", "t"}} {
		_ = exec.Command("git", append([]string{"-C", own}, args...)...).Run()
	}
	if err := os.WriteFile(filepath.Join(own, "mine.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", own, "add", ".").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v %s", err, out)
	}
	if out, err := exec.Command("git", "-C", own, "commit", "-q", "-m", "base").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(own, "mine.txt"), []byte("the user's own edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := m.reject(ctx, mj(map[string]any{"workdir": own, "all": true}))
	if err != nil || res.Success || !strings.Contains(res.Error, "own repository") {
		t.Fatalf("reject all in the user's own repository must be refused: %v %+v", err, res)
	}
	if b, _ := os.ReadFile(filepath.Join(own, "mine.txt")); string(b) != "the user's own edit\n" {
		t.Fatalf("the user's own edit was lost: %q", b)
	}
}
