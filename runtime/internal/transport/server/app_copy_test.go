package server

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A copy that quietly drops files gives back an app that looks fine and answers
// badly: a font, a seed folder or a knowledge file missing has no visible cause.
func TestCopyAppTree_CarriesEverything(t *testing.T) {
	src := t.TempDir()
	files := map[string][]byte{
		"app.yaml":                     []byte("schema_version: 1\napp:\n  app_id: source\n  name: Source\n"),
		"docs/guide.md":                []byte("# Guide\n"),
		"skills/resume/SKILL.md":       []byte("# Resume\n"),
		"web/dist/fonts/Xiaolai.woff2": {0x77, 0x4f, 0x46, 0x32, 0x00, 0x01, 0xff, 0xfe},
		"seeds/app/main.py":            []byte("print('hi')\n"),
		".hidden/keepme":               []byte("hidden but shipped\n"),
		"app.frc":                      {0x01, 0x02, 0x03},
	}
	for rel, body := range files {
		full := filepath.Join(src, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dst := filepath.Join(t.TempDir(), "copy")
	count, total, err := copyAppTree(src, dst)
	if err != nil {
		t.Fatalf("copy: %v", err)
	}
	if count != len(files) {
		t.Fatalf("copied %d files, the app has %d", count, len(files))
	}

	var want int64
	for rel, body := range files {
		want += int64(len(body))
		got, readErr := os.ReadFile(filepath.Join(dst, filepath.FromSlash(rel)))
		if readErr != nil {
			t.Fatalf("%s did not make it: %v", rel, readErr)
		}
		if !bytes.Equal(got, body) {
			t.Fatalf("%s came out different", rel)
		}
	}
	if total != want {
		t.Fatalf("reported %d bytes, wrote %d", total, want)
	}
}

func TestRewriteAppID_ChangesTheIDAndNothingElse(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yaml")
	original := `schema_version: 1
app:
  app_id: source
  name: Source
  version: "0.1.0"
  description: keeps its words
runtime:
  mode: conversation
  entry_agent: main
`
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := rewriteAppID(path, "source-copy"); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	if !strings.Contains(got, "app_id: source-copy") {
		t.Fatalf("the id was not rewritten: %s", got)
	}
	if strings.Contains(got, "app_id: source\n") {
		t.Fatalf("the old id is still there: %s", got)
	}
	for _, keep := range []string{"name: Source", "keeps its words", "entry_agent: main", `version: "0.1.0"`} {
		if !strings.Contains(got, keep) {
			t.Fatalf("copying lost %q: %s", keep, got)
		}
	}
}

func TestAppIDPattern_RefusesWhatWouldNotInstall(t *testing.T) {
	for _, bad := range []string{"", "A", "-leading", "with space", "x", strings.Repeat("a", 65), "../escape"} {
		if appIDPattern.MatchString(bad) {
			t.Fatalf("%q must not pass as an app id", bad)
		}
	}
	for _, ok := range []string{"excalidraw-copie", "my.app_1", "a1"} {
		if !appIDPattern.MatchString(ok) {
			t.Fatalf("%q is a valid app id", ok)
		}
	}
}
