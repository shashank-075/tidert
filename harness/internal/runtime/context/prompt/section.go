package prompt

import (
	"sort"
	"strings"

	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/context/injection"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	domainmodule "github.com/tidert/tidert/runtime/pkg/harness/module"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
)

type PromptContext struct {
	Agent *schema.Agent

	AppName    string
	AppVersion string

	InjectionMode injection.Mode

	ToolIndex *index.ToolIndex

	InjectedTools []llm.ToolSpec

	Skills []SkillEntry

	// UserSkills are the skills this user wrote for the app.
	UserSkills []SkillEntry

	// CapabilityBodies: agents[].capabilities auto-loaded skill markdown.
	CapabilityBodies []CapabilityBody

	Specialists []SpecialistEntry

	MemoryEnabled bool

	Memory *WorkingMemoryView

	ModuleSections []domainmodule.PromptSection

	DynamicToolPrompts map[string]string

	InjectIntent bool

	Spoken bool

	// Cloud enables multi-tenant workspace-bound rules (cloud daemons only).
	Cloud bool
}

type SkillEntry struct {
	Name        string
	Description string
	// Updated is when the user last changed it; empty for an app's skill.
	Updated string
}

// CapabilityBody is a skill fully inlined into the agent prompt via agents[].capabilities.
type CapabilityBody struct {
	Name string
	Body string
}

type SpecialistEntry struct {
	ID        string
	Specialty string
	// Instructions: when/why to delegate to this specialist, from this
	// coordinator's own delegate_to entry (agents[].delegate_to[].instructions) -
	// not the specialist's own Specialty, which is intrinsic to it regardless
	// of who delegates.
	Instructions string
}

type Section interface {
	ID() string

	Render(ctx PromptContext) string
}

func specSignature(s llm.ToolSpec) string {
	props, _ := s.Parameters["properties"].(map[string]any)
	if len(props) == 0 {
		return "()"
	}
	required := map[string]bool{}
	switch req := s.Parameters["required"].(type) {
	case []string:
		for _, r := range req {
			required[r] = true
		}
	case []any:
		for _, r := range req {
			if rs, ok := r.(string); ok {
				required[rs] = true
			}
		}
	}
	names := make([]string, 0, len(props))
	for n := range props {
		if strings.HasPrefix(n, "_") {
			continue
		}
		names = append(names, n)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, n := range names {
		if required[n] {
			parts = append(parts, n)
		} else {
			parts = append(parts, n+"?")
		}
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

func paramSignature(it *index.IndexedTool) string {
	if it == nil || len(it.Params) == 0 {
		return "()"
	}
	parts := make([]string, 0, len(it.Params))
	for _, p := range it.Params {
		if strings.HasPrefix(p.Name, "_") {
			continue
		}
		if p.Required {
			parts = append(parts, p.Name)
		} else {
			parts = append(parts, p.Name+"?")
		}
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

func moduleOf(name string) string {
	if i := strings.Index(name, "__"); i > 0 {
		return name[:i]
	}
	return name
}

func firstSentence(desc string) string {
	desc = strings.TrimSpace(desc)
	if i := strings.IndexByte(desc, '.'); i > 0 {
		return strings.TrimSpace(desc[:i])
	}
	if i := strings.IndexByte(desc, '\n'); i > 0 {
		return strings.TrimSpace(desc[:i])
	}
	return desc
}
