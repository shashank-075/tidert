package prompt

import "strings"

type Assembler struct {
	Sections []Section
}

func NewAssembler() *Assembler {
	return &Assembler{
		Sections: []Section{
			AuthorityPreambleSection{},
			CloudWorkspaceBoundsSection{},
			IdentitySection{},
			ToolInstructionsSection{},
			IntentSection{},
			StructuralHintsSection{},
			OperatingGuideSection{},
			CommunicateSection{},
			ChannelInfoSection{},
			SkillsSection{},
			CapabilityBodiesSection{},
			AgentPoolSection{},
			MemorySnapshotSection{},
			MemoryInstructionsSection{},
			ModuleSectionsSection{},
			ToolUsageSection{},
			UserPromptSection{},
			// Last: it differs from one user to the next, and everything before it
			// stays a prefix the provider's cache shares between them.
			UserSkillsSection{},
		},
	}
}

func (a *Assembler) Assemble(ctx PromptContext) string {
	if a == nil {
		return ""
	}
	parts := make([]string, 0, len(a.Sections))
	for _, s := range a.Sections {
		if r := strings.TrimRight(s.Render(ctx), "\n"); r != "" {
			parts = append(parts, r)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (a *Assembler) SectionIDs() []string {
	if a == nil {
		return nil
	}
	out := make([]string, len(a.Sections))
	for i, s := range a.Sections {
		out[i] = s.ID()
	}
	return out
}
