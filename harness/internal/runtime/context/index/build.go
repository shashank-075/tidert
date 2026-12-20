package index

import (
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
)

type Builder struct {
	Synonyms *SynonymTable
}

func NewBuilder() *Builder {
	return &Builder{Synonyms: DefaultSynonyms()}
}

func (b *Builder) Build(
	appActive bool,
	caps *schema.CapabilitiesConfig,
	agent *schema.Agent,
	universe []policy.AvailableAction,
) *ToolIndex {
	visible := policy.BuildAgentToolset(appActive, caps, agent, universe)

	idx := &ToolIndex{
		Tools:      make(map[string]*IndexedTool, len(visible)),
		Categories: make(map[string][]string),
		synonyms:   b.Synonyms,
	}

	for _, a := range visible {
		fqn := a.Module + "." + a.Action
		it := &IndexedTool{
			FQN:    fqn,
			Module: a.Module,
			Action: a.Action,
		}
		if a.Spec != nil {
			it.Description = a.Spec.Description
			it.Params = a.Spec.Params
			it.RiskLevel = a.Spec.RiskLevel
			it.Irreversible = a.Spec.Irreversible
			it.Tags = a.Spec.Tags
			it.Aliases = a.Spec.Aliases
			it.Permissions = a.Spec.Permissions
			it.ToolPrompt = a.Spec.ToolPrompt
		}
		it.DiscoveryOnly = a.DiscoveryOnly
		idx.Tools[fqn] = it
		idx.Categories[a.Module] = append(idx.Categories[a.Module], fqn)
		idx.addKeywordDoc(it)
	}

	for mod, fqns := range idx.Categories {
		sortStrings(fqns)
		idx.Categories[mod] = fqns
	}
	return idx
}

func (b *Builder) MergeExtra(idx *ToolIndex, specs []llm.ToolSpec) {
	if idx == nil {
		return
	}
	for _, s := range specs {
		fqn := toolname.Canonicalize(s.Name)
		if _, exists := idx.Tools[fqn]; exists {
			continue
		}
		module, action := fqn, ""
		for i := 0; i < len(fqn); i++ {
			if fqn[i] == '.' {
				module, action = fqn[:i], fqn[i+1:]
				break
			}
		}
		it := &IndexedTool{
			FQN:         fqn,
			Module:      module,
			Action:      action,
			Description: s.Description,
			RiskLevel:   tool.RiskLow,
		}
		idx.Tools[fqn] = it
		idx.Categories[module] = append(idx.Categories[module], fqn)
		idx.addKeywordDoc(it)
	}
	for mod, fqns := range idx.Categories {
		sortStrings(fqns)
		idx.Categories[mod] = fqns
	}
}
