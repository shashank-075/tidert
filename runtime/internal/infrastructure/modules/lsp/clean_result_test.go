package lsp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestACleanFileReportsAnEmptyList(t *testing.T) {
	r := diagnosticsResult("config.json", nil, ProjectSummary{})
	b, err := json.Marshal(r.Data)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"diagnostics":[]`) {
		t.Fatalf("a clean file must report diagnostics: [], got %s", b)
	}
}
