package models_test

import (
	"testing"

	app "github.com/tidert/tidert/runtime/internal/application/embeddings"
	"github.com/tidert/tidert/runtime/internal/infrastructure/embeddings/models"
)

// The harness names the tool search model through the application package; both names must reach the same pinned
// catalogue entry, or tool search would embed with a model the worker does not have.
func TestToolSearchModelIsPinned(t *testing.T) {
	if app.ToolSearchModel != models.ToolSearch {
		t.Fatalf("application names %q, models names %q", app.ToolSearchModel, models.ToolSearch)
	}
	spec, ok := models.Resolve(models.ToolSearch)
	if !ok {
		t.Fatalf("%s is not in the catalogue", models.ToolSearch)
	}
	if !spec.Pinned() || spec.Revision == "" || spec.File == "" {
		t.Fatalf("%s must have a revision, a file and checksums: %+v", spec.ID, spec)
	}
	for _, name := range []string{spec.File, "tokenizer.json"} {
		if len(spec.SHA256[name]) != 64 {
			t.Errorf("%s has no SHA-256 for %s", spec.ID, name)
		}
	}
	if got, want := spec.ModelURL(spec.File), "https://huggingface.co/"+spec.Repo+"/resolve/"+spec.Revision+"/onnx/"+spec.File; got != want {
		t.Errorf("model URL = %s, want %s", got, want)
	}
}

func TestURLFollowsHFEndpoint(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "https://mirror.example.com/")
	spec, _ := models.Resolve(models.ToolSearch)
	if got := spec.TokenizerURL(); got != "https://mirror.example.com/"+spec.Repo+"/resolve/"+spec.Revision+"/tokenizer.json" {
		t.Errorf("tokenizer URL with HF_ENDPOINT = %s", got)
	}
}
