package validate

import (
	"fmt"

	"gopkg.in/yaml.v3"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/parse"
	"github.com/tidert/tidert/runtime/internal/application/compiler/position"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

func Check(file string, doc *yaml.Node, def *schema.AppDefinition, bag *diagnostic.Bag) {
	v := &validator{file: file, doc: doc, def: def, bag: bag}
	v.checkSchemaVersion()
	v.checkMode()
	v.checkComposerModes()
	v.checkRemoved()
	v.checkGuard()
	v.checkBounds()
	v.checkRegex()
	v.checkEnums()
	v.checkCycles()
	v.checkDuplicates()
	v.checkBrainAuth()
	v.checkBrainModel()
	v.checkAgentInstructions()
	v.checkGrantOverlap()
	v.checkFallback()
	v.checkChannel()
	v.checkVoice()
	v.checkJobSheet()
	v.checkClientTools()
}

type validator struct {
	file string
	doc  *yaml.Node
	def  *schema.AppDefinition
	bag  *diagnostic.Bag
}

func (v *validator) pos(path string) position.Pos { return parse.LookupPos(v.file, v.doc, path) }

func (v *validator) errf(code diagnostic.Code, path string, format string, args ...any) {
	v.bag.Add(diagnostic.Errorf(code, v.pos(path), format, args...).WithPath(path))
}

func (v *validator) warnf(code diagnostic.Code, path string, format string, args ...any) {
	v.bag.Add(diagnostic.Warningf(code, v.pos(path), format, args...).WithPath(path))
}

func mode(def *schema.AppDefinition) schema.Mode {
	if def.Runtime == nil || def.Runtime.Mode == "" {
		return schema.ModeConversation
	}
	return def.Runtime.Mode
}

func fmtList(items []string) string {
	if len(items) == 0 {
		return ""
	}
	out := ""
	for i, s := range items {
		if i > 0 {
			out += ", "
		}
		out += fmt.Sprintf("%q", s)
	}
	return out
}

func (v *validator) checkSchemaVersion() {
	got := v.def.SchemaVersion
	switch {
	case got == 0 || got == schema.SchemaVersion:
	case schema.LegacySchemaVersion(got):
		v.warnf(diagnostic.CodeDeprecatedField, "schema_version",
			"schema_version %d is the former number of version %d: write schema_version: %d", got, schema.SchemaVersion, schema.SchemaVersion)
	case got > schema.SchemaVersion:
		v.errf(diagnostic.CodeOutOfRange, "schema_version",
			"schema_version %d is newer than this runtime, which compiles version %d: update TideRT", got, schema.SchemaVersion)
	default:
		v.errf(diagnostic.CodeOutOfRange, "schema_version",
			"schema_version %d does not exist: write schema_version: %d", got, schema.SchemaVersion)
	}
}
