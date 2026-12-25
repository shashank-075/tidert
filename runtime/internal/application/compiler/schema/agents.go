package schema

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

type Agent struct {
	ID                string             `yaml:"id" json:"id"`
	Role              string             `yaml:"role,omitempty" json:"role,omitempty"`
	Brain             Brain              `yaml:"brain" json:"brain"`
	MaxToolIterations *int               `yaml:"max_tool_iterations,omitempty" json:"max_tool_iterations,omitempty"`
	SystemPrompt      string             `yaml:"system_prompt,omitempty" json:"system_prompt,omitempty"`
	Prompt            string             `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	PlanFirst         *bool              `yaml:"plan_first,omitempty" json:"plan_first,omitempty"`
	Specialty         string             `yaml:"specialty,omitempty" json:"specialty,omitempty"`
	DelegateTo        []DelegateTarget   `yaml:"delegate_to,omitempty" json:"delegate_to,omitempty"`
	Skills            string             `yaml:"skills,omitempty" json:"skills,omitempty"`
	Capabilities      AgentCapabilities  `yaml:"capabilities,omitempty" json:"capabilities,omitempty"`
	Modules           AgentModules       `yaml:"modules,omitempty" json:"modules,omitempty"`
	Pool              *AgentPoolConfig   `yaml:"pool,omitempty" json:"pool,omitempty"`
	Instructions      *InstructionsBlock `yaml:"instructions,omitempty" json:"instructions,omitempty"`
	Context           *ContextBlock      `yaml:"context,omitempty" json:"context,omitempty"`
	ToolFocus         *ToolFocus         `yaml:"tool_focus,omitempty" json:"tool_focus,omitempty"`
	Hooks             []Hook             `yaml:"hooks,omitempty" json:"hooks,omitempty"`
}

// DelegateIDs returns the target agent ids from DelegateTo, ignoring any
// per-target instructions - the shape most callers (cycle detection, the
// runtime allow-list, rename/scrub) actually need.
func (a *Agent) DelegateIDs() []string {
	if len(a.DelegateTo) == 0 {
		return nil
	}
	ids := make([]string, len(a.DelegateTo))
	for i, d := range a.DelegateTo {
		ids[i] = d.ID
	}
	return ids
}

// DelegateTarget is one delegate_to entry: a bare agent id, optionally with
// instructions on when/why to hand off to it. Written to the coordinator's
// prompt automatically (see prompt.AgentPoolSection) instead of the user
// hand-editing system_prompt for delegation logic.
type DelegateTarget struct {
	ID           string `yaml:"id" json:"id"`
	Instructions string `yaml:"instructions,omitempty" json:"instructions,omitempty"`
}

type delegateTargetFields DelegateTarget

func (d *DelegateTarget) YAMLMapping() any { return &delegateTargetFields{} }

func (d *DelegateTarget) UnmarshalYAML(node *yaml.Node) error {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case yaml.ScalarNode:
		d.ID = node.Value
		return nil
	case yaml.MappingNode:
		for i := 0; i < len(node.Content)-1; i += 2 {
			k, v := node.Content[i], node.Content[i+1]
			if k.Kind != yaml.ScalarNode {
				continue
			}
			switch k.Value {
			case "id":
				d.ID = v.Value
			case "instructions":
				d.Instructions = v.Value
			}
		}
		if d.ID == "" {
			return fmt.Errorf("delegate_to: mapping entry requires an id")
		}
		return nil
	default:
		return fmt.Errorf("delegate_to: expected agent id or {id, instructions}, got kind %d", node.Kind)
	}
}

func (d DelegateTarget) MarshalYAML() (interface{}, error) {
	if d.Instructions == "" {
		return d.ID, nil
	}
	return struct {
		ID           string `yaml:"id"`
		Instructions string `yaml:"instructions"`
	}{d.ID, d.Instructions}, nil
}

type AgentModules []ModuleRef

func (m *AgentModules) UnmarshalYAML(node *yaml.Node) error {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case yaml.SequenceNode:
		for _, item := range node.Content {
			var ref ModuleRef
			if err := ref.UnmarshalYAML(item); err != nil {
				return err
			}
			*m = append(*m, ref)
		}
		return nil
	case yaml.MappingNode:
		for i := 0; i < len(node.Content)-1; i += 2 {
			k, v := node.Content[i], node.Content[i+1]
			if k.Kind != yaml.ScalarNode {
				continue
			}
			ref := ModuleRef{ID: k.Value}
			if v.Kind == yaml.SequenceNode {
				for _, it := range v.Content {
					if it.Kind == yaml.ScalarNode {
						ref.Tools = append(ref.Tools, it.Value)
					}
				}
			}
			*m = append(*m, ref)
		}
		return nil
	default:
		return fmt.Errorf("agent modules: expected sequence or mapping, got kind %d", node.Kind)
	}
}

type ModuleRef struct {
	ID    string
	Tools []string
}

func (m *ModuleRef) UnmarshalYAML(node *yaml.Node) error {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case yaml.ScalarNode:
		m.ID = node.Value
		return nil
	case yaml.MappingNode:
		if len(node.Content) < 2 {
			return fmt.Errorf("module ref: expected single-key mapping, got %d entries", len(node.Content)/2)
		}
		key, val := node.Content[0], node.Content[1]
		if key.Kind != yaml.ScalarNode {
			return fmt.Errorf("module ref: key must be a scalar string")
		}
		m.ID = key.Value
		if val.Kind == yaml.SequenceNode {
			for _, it := range val.Content {
				if it.Kind == yaml.ScalarNode {
					m.Tools = append(m.Tools, it.Value)
				}
			}
		}
		return nil
	default:
		return fmt.Errorf("module ref: expected scalar or mapping, got kind %d", node.Kind)
	}
}

type InstructionsBlock struct {
	File         string            `yaml:"file,omitempty" json:"file,omitempty"`
	Capabilities AgentCapabilities `yaml:"capabilities,omitempty" json:"capabilities,omitempty"`
	Specialty    string            `yaml:"specialty,omitempty" json:"specialty,omitempty"`
}

type AgentPoolConfig struct {
	MaxWorkers int  `yaml:"max_workers,omitempty" json:"max_workers,omitempty"`
	Progress   bool `yaml:"progress,omitempty" json:"progress,omitempty"`
	AutoRetry  int  `yaml:"auto_retry,omitempty" json:"auto_retry,omitempty"`
}

type Brain struct {
	ProviderID  string         `yaml:"provider_id,omitempty" json:"provider_id,omitempty"`
	Provider    string         `yaml:"provider,omitempty" json:"provider,omitempty"`
	Model       string         `yaml:"model,omitempty" json:"model,omitempty"`
	Kind        string         `yaml:"kind,omitempty" json:"kind,omitempty"`
	Models      []string       `yaml:"models,omitempty" json:"models,omitempty"`
	Backend     Backend        `yaml:"backend,omitempty" json:"backend,omitempty"`
	Config      map[string]any `yaml:"config,omitempty" json:"config,omitempty"`
	Credential  any            `yaml:"credential,omitempty" json:"credential,omitempty"`
	Temperature *float64       `yaml:"temperature,omitempty" json:"temperature,omitempty"`
	MaxTokens   *int           `yaml:"max_tokens,omitempty" json:"max_tokens,omitempty"`
	TopP        *float64       `yaml:"top_p,omitempty" json:"top_p,omitempty"`
	// Forwarded verbatim to the provider as an extra param (see
	// internal/infrastructure/llm/bifrost/service.go) - no enum lock-in here because the
	// accepted values are the provider's own ("minimal"/"low"/"medium"/"high"
	// for OpenAI reasoning models; others vary) and change out from under us.
	// A session's live reasoning picker overrides this at runtime; this is
	// only the default a fresh session starts with.
	ReasoningEffort  string         `yaml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
	Timeout          *float64       `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	NativeToolUse    *bool          `yaml:"native_tool_use,omitempty" json:"native_tool_use,omitempty"`
	Context          *ContextConfig `yaml:"context,omitempty" json:"context,omitempty"`
	Fallback         *Brain         `yaml:"fallback,omitempty" json:"fallback,omitempty"`
	Vision           *bool          `yaml:"vision,omitempty" json:"vision,omitempty"`
	ImageDetail      ImageDetail    `yaml:"image_detail,omitempty" json:"image_detail,omitempty"`
	MaxImagesPerTurn int            `yaml:"max_images_per_turn,omitempty" json:"max_images_per_turn,omitempty"`
	Attribution      *bool          `yaml:"attribution,omitempty" json:"attribution,omitempty"`
}
