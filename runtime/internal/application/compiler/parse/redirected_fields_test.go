package parse_test

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/parse"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

const legacyYAML = `
schema_version: 1
app:
  app_id: legacy
  name: Legacy
runtime:
  mode: conversation
  entry_agent: main
  project_memory: auto
  scheduler: true
  nope: 1
agents:
  - id: main
    coordination:
      delegate_to: [other]
`

func TestRedirectedRuntimeFieldsWarnNotError(t *testing.T) {
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(legacyYAML), &node); err != nil {
		t.Fatal(err)
	}
	var def schema.AppDefinition
	if err := yaml.Unmarshal([]byte(legacyYAML), &def); err != nil {
		t.Fatal(err)
	}
	bag := diagnostic.NewBag()
	parse.CheckUnknownFields("app.yaml", node.Content[0], &def, "", bag)

	for _, d := range bag.All() {
		t.Logf("%s [%s] %s", d.Code, d.Severity, d.Message)
	}
	if n := len(bag.Errors()); n != 1 {
		t.Fatalf("want exactly 1 error (the real typo `nope`), got %d", n)
	}
	if !strings.Contains(bag.Errors()[0].Message, "nope") {
		t.Fatalf("the surviving error should be the typo, got %q", bag.Errors()[0].Message)
	}
	if n := len(bag.Warnings()); n != 3 {
		t.Fatalf("want 3 deprecation warnings, got %d", n)
	}
	for _, w := range bag.Warnings() {
		if w.Code != diagnostic.CodeDeprecatedField {
			t.Fatalf("want FRT-W0004, got %s", w.Code)
		}
	}
}
