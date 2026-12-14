package compiler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
)

func TestMountReferences_WarnWhenACitedFileIsNotInTheApp(t *testing.T) {
	dir := t.TempDir()
	yaml := "schema_version: 1\napp:\n  app_id: rappro\n  name: Rappro\n  version: \"0.1.0\"\n  description: d\n" +
		"agents:\n  - id: main\n    role: worker\n    brain:\n      provider: anthropic\n      model: claude-sonnet-4-6\n      config:\n        api_key: \"sk-test\"\n    system_prompt: hi\n    modules:\n      filesystem: [read]\n" +
		"tools:\n  modules:\n    filesystem:\n      config:\n        mounts:\n          - name: references\n            path: references\n            mode: read_only\n"
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644))
	must(os.MkdirAll(filepath.Join(dir, "skills"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "skills", "rappro.md"), []byte("Consulte `mount:references/cas-complexes.md` et `mount:modeles/lettre.md`."), 0o644))
	warnings := func() string {
		res, err := New().Compile(dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, d := range res.Diagnostics.Warnings() {
			if d.Code == diagnostic.CodeMissingMountFile {
				out = append(out, d.Message)
			}
		}
		return strings.Join(out, "\n")
	}
	got := warnings()
	if !strings.Contains(got, "references/cas-complexes.md is not in the app") || !strings.Contains(got, `no filesystem mount named "modeles"`) {
		t.Fatalf("both dangling references are reported:\n%s", got)
	}
	must(os.MkdirAll(filepath.Join(dir, "references"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "references", "cas-complexes.md"), []byte("# Cas"), 0o644))
	if got := warnings(); strings.Contains(got, "cas-complexes") {
		t.Fatalf("once the file ships with the app the warning goes away:\n%s", got)
	}
}
