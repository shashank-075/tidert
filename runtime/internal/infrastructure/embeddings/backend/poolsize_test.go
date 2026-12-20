package backend

import (
	"testing"

	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings/models"
)

func TestPoolSize(t *testing.T) {
	tool, _ := models.Resolve(models.ToolSearch)
	docs, _ := models.Resolve(models.Default)
	for _, c := range []struct {
		name              string
		spec              models.Spec
		cpus              int
		override          string
		sessions, threads int
	}{
		{"tool search loads one copy whatever the machine", tool, 64, "", 1, 4},
		{"tool search on a small machine", tool, 2, "", 1, 2},
		{"documents share one copy on more threads", docs, 64, "", 1, 8},
		{"documents on a small machine", docs, 2, "", 1, 2},
		{"the operator decides", tool, 16, "2", 2, 4},
		{"a bad override is ignored", tool, 16, "many", 1, 4},
	} {
		if s, th := poolSize(c.spec, c.cpus, c.override); s != c.sessions || th != c.threads {
			t.Errorf("%s: %d sessions of %d threads, want %d of %d", c.name, s, th, c.sessions, c.threads)
		}
	}
}
