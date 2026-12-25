package server

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/feature"
)

func TestConfigureFeatures_AnUnknownFeatureStopsTheStart(t *testing.T) {
	err := configureFeatures(map[string]bool{"no_such_feature": true}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil || !strings.Contains(err.Error(), "no_such_feature is not a feature of this version") {
		t.Fatalf("err = %v", err)
	}
}

func TestConfigureFeatures_NoSettingsIsFine(t *testing.T) {
	if err := configureFeatures(nil, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
}

func TestFeatures_EveryGateIsDocumented(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "docs", "versioning.md"))
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("no documentation site in this tree")
	}
	if err != nil {
		t.Fatal(err)
	}
	text := string(doc)
	gates := feature.List()
	if len(gates) == 0 && !strings.Contains(text, "This release has no gate.") {
		t.Error("versioning.md lists gates, but this binary has none")
	}
	if len(gates) > 0 && strings.Contains(text, "This release has no gate.") {
		t.Error("versioning.md says there is no gate; remove that line")
	}
	for _, g := range gates {
		row := fmt.Sprintf("| `%s` | %s | %s | %s |", g.Name, g.Stage, g.Since, g.Owner)
		if !strings.Contains(text, row) {
			t.Errorf("versioning.md has no row starting with %q", row)
		}
	}
}
