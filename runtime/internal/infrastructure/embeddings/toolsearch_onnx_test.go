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

// TestToolSearchModel_MatchesReference downloads the pinned tool search model (checksums verified), loads it with the
// ONNX backend and checks its vectors against ones computed by the reference ONNX Runtime pipeline for the same
// texts. TIDE_EMBED_REFERENCE names the reference file ({"texts": [...], "vectors": [[...]]}, texts already prefixed);
// TIDE_EMBED_MODELS_DIR where the model is kept.
func TestToolSearchModel_MatchesReference(t *testing.T) {
	ref := os.Getenv("TIDE_EMBED_REFERENCE")
	dir := os.Getenv("TIDE_EMBED_MODELS_DIR")
	if ref == "" || dir == "" {
		t.Skip("TIDE_EMBED_REFERENCE and TIDE_EMBED_MODELS_DIR not set")
	}
	var want struct {
		Texts   []string    `json:"texts"`
		Vectors [][]float32 `json:"vectors"`
	}
	b, err := os.ReadFile(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	m := NewManager(dir, ModeONNX, false, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	// One text per call: a quantized model scales over the whole batch, and tool search embeds each text alone.
	got := make([][]float32, len(want.Texts))
	for i, text := range want.Texts {
		v, model, dim, err := m.Embed(ctx, ToolSearchModel, "", []string{text}, true)
		if err != nil {
			t.Fatalf("embed with %s: %v", ToolSearchModel, err)
		}
		if model == "" || dim != 768 {
			t.Fatalf("model %q dim %d, want the 768-dim tool search model", model, dim)
		}
		got[i] = v[0]
	}
	for i := range want.Texts {
		var dot float64
		for j := range got[i] {
			dot += float64(got[i][j]) * float64(want.Vectors[i][j])
		}
		t.Logf("%q cosine with reference %.5f", want.Texts[i], dot)
		if dot < 0.995 {
			t.Errorf("%q: cosine %.4f with the reference, want >= 0.995", want.Texts[i], dot)
		}
	}
	q, _, _, err := m.Embed(ctx, ToolSearchModel, RoleQuery, []string{"create calendar event option"}, true)
	if err != nil {
		t.Fatal(err)
	}
	var dot float64
	for j := range q[0] {
		dot += float64(q[0][j]) * float64(want.Vectors[0][j])
	}
	if dot < 0.995 {
		t.Errorf("the query role must add the model's query prefix: cosine %.4f with the prefixed reference", dot)
	}
}
