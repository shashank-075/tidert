package server

import (
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

func TestRegistryActions_ModuleConstraintsHideActions(t *testing.T) {
	reg := buildRegistry(t,
		newFakeModule("filesystem",
			tool.Spec{Name: "read"}, tool.Spec{Name: "glob"}, tool.Spec{Name: "write"}, tool.Spec{Name: "delete"}),
		newFakeModule("bash", tool.Spec{Name: "run"}, tool.Spec{Name: "kill"}),
	)
	app := appWithModules("locked", "filesystem", "bash")
	app.Definition.Tools.Modules["filesystem"] = schema.ModuleBlock{Constraints: map[string]any{
		"allowed_actions": []any{"read", "glob"},
	}}
	app.Definition.Tools.Modules["bash"] = schema.ModuleBlock{Constraints: map[string]any{
		"blocked_actions": []any{"kill"},
	}}
	a := registryActions{Registry: reg, Apps: &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"locked": app}}}

	fqns := fqnSet(a.ForApp("locked", ""))
	for _, want := range []string{"filesystem.read", "filesystem.glob", "bash.run"} {
		if !fqns[want] {
			t.Errorf("%s must be offered: %v", want, fqns)
		}
	}
	for _, gone := range []string{"filesystem.write", "filesystem.delete", "bash.kill"} {
		if fqns[gone] {
			t.Errorf("%s is refused by the module's constraints and must not be offered: %v", gone, fqns)
		}
	}
}
