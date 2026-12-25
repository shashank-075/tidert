package server

import (
	"path/filepath"
	"testing"
)

func TestDocumentSeedPath_ASeedStaysInsideTheWorkdir(t *testing.T) {
	wd := t.TempDir()
	for _, seed := range []string{"../outside.md", "../../etc/passwd", "/etc/passwd", "docs/../../x.md", ".."} {
		if p, ok := documentSeedPath(wd, seed); ok {
			t.Errorf("%q resolved to %s, outside %s", seed, p, wd)
		}
	}
	for _, seed := range []string{"plan.md", "docs/plan.md", "docs/../plan.md"} {
		p, ok := documentSeedPath(wd, seed)
		if !ok || filepath.Dir(p) == "" {
			t.Errorf("%q is inside the workdir: %s %v", seed, p, ok)
		}
	}
}
