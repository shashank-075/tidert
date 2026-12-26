package server

import (
	"context"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/policy"
	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/pkg/module"
)

type registryActions struct {
	Registry  *module.Registry
	Apps      appmgr.Manager
	MCP       *mcpCatalog
	Connector *hubToolCatalog
	Visitor   func(userID string) bool
}

// AllRegistry returns every native module action from the daemon registry,
// without scoping to an app's tools.modules block. Used by GET /api/builder/tools/registry.
func (a registryActions) AllRegistry() []policy.AvailableAction {
	if a.Registry == nil {
		return nil
	}
	manifests := a.Registry.Manifests()
	if len(manifests) == 0 {
		return nil
	}
	out := make([]policy.AvailableAction, 0, 32)
	for _, mf := range manifests {
		for _, spec := range mf.Tools {
			if spec.Internal {
				continue
			}
			fqnSpec := spec
			fqnSpec.Name = mf.ID + "." + spec.Name
			out = append(out, policy.AvailableAction{
				Module: mf.ID,
				Action: spec.Name,
				Spec:   &fqnSpec,
			})
		}
	}
	return out
}

func (a registryActions) ForModules(moduleIDs []string) []policy.AvailableAction {
	if a.Registry == nil || len(moduleIDs) == 0 {
		return nil
	}
	want := make(map[string]struct{}, len(moduleIDs))
	for _, id := range moduleIDs {
		want[id] = struct{}{}
	}
	var out []policy.AvailableAction
	for _, mf := range a.Registry.Manifests() {
		if _, ok := want[mf.ID]; !ok {
			continue
		}
		for _, spec := range mf.Tools {
			if spec.Internal {
				continue
			}
			fqnSpec := spec
			fqnSpec.Name = mf.ID + "." + spec.Name
			out = append(out, policy.AvailableAction{Module: mf.ID, Action: spec.Name, Spec: &fqnSpec})
		}
	}
	return out
}

func (a registryActions) ForApp(appID, userID string) []policy.AvailableAction {
	if a.Registry == nil {
		return nil
	}
	manifests := a.Registry.Manifests()
	if len(manifests) == 0 {
		return nil
	}

	declared := a.declaredModulesFor(appID)
	discovery := a.discoveryModulesFor(appID)
	constraints := a.moduleConstraintsFor(appID)

	out := make([]policy.AvailableAction, 0, 32)
	for _, mf := range manifests {
		if declared != nil {
			if _, ok := declared[mf.ID]; !ok {
				continue
			}
		}
		for _, spec := range mf.Tools {
			if spec.Internal || !actionAllowedByConstraints(constraints[mf.ID], mf.ID, spec.Name) {
				continue
			}
			fqnSpec := spec
			fqnSpec.Name = mf.ID + "." + spec.Name
			_, discoverable := discovery[mf.ID]
			out = append(out, policy.AvailableAction{
				Module:        mf.ID,
				Action:        spec.Name,
				Spec:          &fqnSpec,
				DiscoveryOnly: discoverable,
			})
		}
	}
	mcpActions := a.MCP.forApp(appID, userID)
	if allowed := a.mcpAllowedServers(appID); allowed != nil {
		mcpActions = filterMCPByServer(mcpActions, allowed)
	}
	for _, action := range mcpActions {
		if action.Spec == nil || !action.Spec.Internal {
			out = append(out, action)
		}
	}
	if a.Connector != nil {
		out = append(out, a.Connector.forApp(appID, userID)...)
	}
	return a.forVisitor(appID, userID, out)
}

func (a registryActions) moduleConstraintsFor(appID string) map[string]map[string]any {
	if a.Apps == nil || appID == "" {
		return nil
	}
	rt, err := a.Apps.Get(context.Background(), appID)
	if err != nil || rt == nil || rt.Definition == nil || rt.Definition.Tools == nil {
		return nil
	}
	out := map[string]map[string]any{}
	for id, mb := range rt.Definition.Tools.Modules {
		if len(mb.Constraints) > 0 {
			out[id] = mb.Constraints
		}
	}
	return out
}

func actionAllowedByConstraints(constraints map[string]any, moduleID, action string) bool {
	if len(constraints) == 0 {
		return true
	}
	scoped := map[string]any{}
	for _, k := range []string{"allowed_actions", "blocked_actions"} {
		if v, ok := constraints[k]; ok {
			scoped[k] = v
		}
	}
	if len(scoped) == 0 {
		return true
	}
	return module.CheckCallConstraints(context.Background(), scoped, moduleID, action, nil) == nil
}

func (a registryActions) mcpAllowedServers(appID string) map[string]struct{} {
	if a.Apps == nil || appID == "" {
		return nil
	}
	rt, err := a.Apps.Get(context.Background(), appID)
	if err != nil || rt == nil || rt.Definition == nil || rt.Definition.Tools == nil {
		return nil
	}
	mb, ok := rt.Definition.Tools.Modules["mcp"]
	if !ok || mb.Constraints == nil {
		return nil
	}
	raw, ok := mb.Constraints["allowed_servers"]
	if !ok {
		return nil
	}
	set := map[string]struct{}{}
	switch v := raw.(type) {
	case []string:
		for _, s := range v {
			set[s] = struct{}{}
		}
	case []any:
		for _, e := range v {
			if s, ok := e.(string); ok {
				set[s] = struct{}{}
			}
		}
	}
	return set
}

func filterMCPByServer(actions []policy.AvailableAction, allowed map[string]struct{}) []policy.AvailableAction {
	out := make([]policy.AvailableAction, 0, len(actions))
	for _, act := range actions {
		server := strings.TrimPrefix(act.Module, "mcp_")
		if _, ok := allowed[server]; ok {
			out = append(out, act)
		}
	}
	return out
}

func (a registryActions) declaredModulesFor(appID string) map[string]struct{} {
	if a.Apps == nil || appID == "" {
		return nil
	}
	rt, err := a.Apps.Get(context.Background(), appID)
	if err != nil || rt == nil || rt.Definition == nil {
		return nil
	}
	set := make(map[string]struct{})
	if rt.Definition.Tools != nil {
		for id := range rt.Definition.Tools.Modules {
			set[id] = struct{}{}
		}
	}
	return set
}

func (a registryActions) discoveryModulesFor(appID string) map[string]struct{} {
	if a.Apps == nil || appID == "" {
		return nil
	}
	rt, err := a.Apps.Get(context.Background(), appID)
	if err != nil || rt == nil || rt.Definition == nil || rt.Definition.Tools == nil {
		return nil
	}
	caps := rt.Definition.Tools.Capabilities
	if caps == nil {
		return nil
	}
	set := make(map[string]struct{})
	for _, g := range caps.Grant {
		if g.Module == "" {
			continue
		}
		for _, t := range g.EffectiveTools() {
			if t == "*" {
				set[g.Module] = struct{}{}
				break
			}
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

var _ interface {
	ForApp(appID, userID string) []policy.AvailableAction
} = registryActions{}

type registryContributors struct {
	Registry *module.Registry
}

func (c registryContributors) Gather(scope domainmodule.PromptScope, authorizedModules []string) ([]domainmodule.PromptSection, map[string]string) {
	if c.Registry == nil || len(authorizedModules) == 0 {
		return nil, nil
	}
	var sections []domainmodule.PromptSection
	var dynamic map[string]string
	for _, id := range authorizedModules {
		m, err := c.Registry.Get(id)
		if err != nil || m == nil {
			continue
		}
		pc, ok := m.(domainmodule.PromptContributor)
		if !ok {
			continue
		}
		if secs := pc.PromptSections(scope); len(secs) > 0 {
			sections = append(sections, secs...)
		}
		for fqn, p := range pc.DynamicToolPrompts(scope) {
			if dynamic == nil {
				dynamic = make(map[string]string)
			}
			dynamic[fqn] = p
		}
	}
	return sections, dynamic
}

type registryToolSpecs struct {
	Registry  *module.Registry
	MCP       *mcpCatalog
	Connector *hubToolCatalog
}

func (r registryToolSpecs) LookupToolSpec(appID, userID, moduleID, action string) *tool.Spec {
	if r.MCP != nil && isMCPModule(moduleID) {
		if s := r.MCP.lookupSpec(appID, userID, moduleID, action); s != nil {
			return s
		}
	}
	if r.Connector != nil && moduleID == connectorModuleID {
		if s := r.Connector.lookupSpec(moduleID, action); s != nil {
			return s
		}
	}
	if r.Registry == nil {
		return nil
	}
	mf, ok := r.Registry.Manifest(moduleID)
	if !ok {
		return nil
	}
	for i := range mf.Tools {
		if mf.Tools[i].Name == action {
			spec := mf.Tools[i]
			return &spec
		}
	}
	return nil
}

type staticActions struct {
	all []policy.AvailableAction
}

func (s staticActions) ForApp(string, string) []policy.AvailableAction { return s.all }

var _ = staticActions{}
var _ tool.Spec = tool.Spec{}
