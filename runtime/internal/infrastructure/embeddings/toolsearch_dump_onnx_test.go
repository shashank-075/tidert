//go:build onnx

package embeddings

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"
)

// TestToolSearchModel_DumpVectors embeds, one text at a time as tool search does, the texts listed in
// TIDE_TOOLSEARCH_TEXTS ({"documents": [...], "queries": [...]}) and writes {"text": vector} per role to
// TIDE_TOOLSEARCH_VECTORS, for the search quality bench of the harness.
func TestToolSearchModel_DumpVectors(t *testing.T) {
	in, out, dir := os.Getenv("TIDE_TOOLSEARCH_TEXTS"), os.Getenv("TIDE_TOOLSEARCH_VECTORS"), os.Getenv("TIDE_EMBED_MODELS_DIR")
	if in == "" || out == "" || dir == "" {
		t.Skip("TIDE_TOOLSEARCH_TEXTS, TIDE_TOOLSEARCH_VECTORS and TIDE_EMBED_MODELS_DIR not set")
	}
	var texts struct{ Documents, Queries []string }
	b, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &texts); err != nil {
		t.Fatal(err)
	}
	m := NewManager(dir, ModeONNX, false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	res := map[string]map[string][]float32{RoleDocument: {}, RoleQuery: {}}
	start := time.Now()
	for role, list := range map[string][]string{RoleDocument: texts.Documents, RoleQuery: texts.Queries} {
		for _, text := range list {
			v, _, _, err := m.Embed(ctx, ToolSearchModel, role, []string{text}, true)
			if err != nil {
				t.Fatal(err)
			}
			res[role][text] = v[0]
		}
	}
	t.Logf("%d documents and %d queries in %s", len(texts.Documents), len(texts.Queries), time.Since(start))
	j, _ := json.Marshal(res)
	if err := os.WriteFile(out, j, 0o600); err != nil {
		t.Fatal(err)
	}
}
