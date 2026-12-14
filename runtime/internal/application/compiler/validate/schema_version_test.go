package validate

import (
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

func TestSchemaVersion(t *testing.T) {
	check := func(v int) (errs, warns []string) {
		bag := runMode(&schema.AppDefinition{SchemaVersion: v, Runtime: &schema.RuntimeBlock{Mode: schema.ModeConversation}})
		for _, e := range bag.Errors() {
			if e.Path == "schema_version" {
				errs = append(errs, e.Message)
			}
		}
		for _, w := range bag.Warnings() {
			if w.Path == "schema_version" {
				warns = append(warns, w.Message)
			}
		}
		return errs, warns
	}
	for _, v := range []int{0, 1} {
		if errs, warns := check(v); len(errs)+len(warns) != 0 {
			t.Errorf("schema_version %d compiles clean, got %v %v", v, errs, warns)
		}
	}
	if errs, warns := check(2); len(errs) != 0 || len(warns) != 1 || !strings.Contains(warns[0], "write schema_version: 1") {
		t.Errorf("schema_version 2 compiles with a warning to write 1, got %v %v", errs, warns)
	}
	if errs, _ := check(3); len(errs) != 1 || !strings.Contains(errs[0], "newer than this runtime") {
		t.Errorf("a version newer than the runtime is refused, got %v", errs)
	}
	if errs, _ := check(-1); len(errs) != 1 {
		t.Errorf("a version that does not exist is refused, got %v", errs)
	}
}
