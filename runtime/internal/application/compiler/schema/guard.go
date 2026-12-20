package schema

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// GuardMode says what the guard does with its decisions.
type GuardMode string

const (
	GuardOff     GuardMode = "off"
	GuardObserve GuardMode = "observe"
	GuardEnforce GuardMode = "enforce"
)

// AllGuardModes lists the values of security.guard.mode.
var AllGuardModes = []GuardMode{GuardOff, GuardObserve, GuardEnforce}

// GuardEffect is what happens to a call the guard stops, or could not judge.
type GuardEffect string

const (
	GuardAsk   GuardEffect = "ask"
	GuardBlock GuardEffect = "block"
	GuardAllow GuardEffect = "allow"
)

// AllGuardRuleEffects lists the values of a rule's then; AllGuardFailureEffects those of on_failure.
var (
	AllGuardRuleEffects    = []GuardEffect{GuardAsk, GuardBlock}
	AllGuardFailureEffects = []GuardEffect{GuardAsk, GuardBlock, GuardAllow}
)

// GuardSpeaker is someone whose messages can authorize an action.
type GuardSpeaker string

const (
	GuardSpeakerUser    GuardSpeaker = "user"
	GuardSpeakerTrigger GuardSpeaker = "trigger"
	GuardSpeakerAgent   GuardSpeaker = "agent"
	GuardSpeakerContact GuardSpeaker = "contact"
)

// AllGuardSpeakers lists the values of security.guard.authorized_by.
var AllGuardSpeakers = []GuardSpeaker{GuardSpeakerUser, GuardSpeakerTrigger, GuardSpeakerAgent, GuardSpeakerContact}

// The two values of a rule's unless that are not a sentence.
const (
	GuardUnlessUserAsked = "user_asked"
	GuardUnlessNever     = "never"
)

// Defaults of the settings left out of security.guard.
const (
	DefaultGuardHistory          = 5
	DefaultGuardMaxArgumentChars = 20000
	DefaultGuardThreshold        = 0.5
)

// GuardConfig is security.guard: a decision model judges the calls of the tools its rules list, right before they run.
// A tool no rule lists is never judged and waits for nothing.
type GuardConfig struct {
	Mode GuardMode `yaml:"mode,omitempty" json:"mode,omitempty"`
	// Model replaces the server's decision model for this app.
	Model string `yaml:"model,omitempty" json:"model,omitempty"`
	// AuthorizedBy lists whose messages count as a request; only the user's by default.
	AuthorizedBy []GuardSpeaker `yaml:"authorized_by,omitempty" json:"authorized_by,omitempty"`
	// OnFailure applies when the model cannot answer: ask by default.
	OnFailure GuardEffect `yaml:"on_failure,omitempty" json:"on_failure,omitempty"`
	// History is how many of the latest authorizing messages the model reads.
	History int `yaml:"history,omitempty" json:"history,omitempty"`
	// MaxArgumentChars is the longest call the model reads. A longer one is never cut: it counts as a failure.
	MaxArgumentChars int         `yaml:"max_argument_chars,omitempty" json:"max_argument_chars,omitempty"`
	Rules            []GuardRule `yaml:"rules,omitempty" json:"rules,omitempty"`
}

// GuardRule stops a call to one of its tools when When holds and Unless does not.
type GuardRule struct {
	ID string `yaml:"id" json:"id"`
	// Tools are names or patterns: crm.delete_contact, bash.*, *.delete_*.
	Tools []string `yaml:"tools,omitempty" json:"tools,omitempty"`
	// MinRisk also covers every tool of this risk level or above, listed or not: a tool that a server renames or adds
	// later stays covered.
	MinRisk RiskLevel `yaml:"min_risk,omitempty" json:"min_risk,omitempty"`
	// Agents limits the rule to some agents; empty covers all.
	Agents []string `yaml:"agents,omitempty" json:"agents,omitempty"`
	// When is a sentence about the call; empty holds for every call.
	When string `yaml:"when,omitempty" json:"when,omitempty"`
	// Unless is user_asked (the default), never, or a sentence that lets the call through.
	Unless string `yaml:"unless,omitempty" json:"unless,omitempty"`
	// Then is ask (the default) or block.
	Then GuardEffect `yaml:"then,omitempty" json:"then,omitempty"`
	// Message is shown to the person who is asked, and to the agent when the call is stopped: a text, or one per
	// language ({fr: ..., en: ...}).
	Message GuardText `yaml:"message,omitempty" json:"message,omitempty"`
	// WhenThreshold and UnlessThreshold are the probabilities from which the model's answer is a yes.
	WhenThreshold   *float64 `yaml:"when_threshold,omitempty" json:"when_threshold,omitempty"`
	UnlessThreshold *float64 `yaml:"unless_threshold,omitempty" json:"unless_threshold,omitempty"`
}

// Covers reports whether the rule judges this tool (module.tool) when this agent calls it. risk is only read when the rule
// has a min_risk; a tool whose risk is unknown counts as a high one.
func (r *GuardRule) Covers(tool, agentID string, risk func() RiskLevel) bool {
	if len(r.Agents) > 0 && !slices.Contains(r.Agents, agentID) {
		return false
	}
	if slices.ContainsFunc(r.Tools, func(pattern string) bool { return GuardPatternMatches(pattern, tool) }) {
		return true
	}
	if r.MinRisk == "" {
		return false
	}
	level := slices.Index(AllRiskLevels, risk())
	return level < 0 || level >= slices.Index(AllRiskLevels, r.MinRisk)
}

// GuardPatternMatches matches a tool name against a pattern where * stands for any text, a dot or a slash included. As in
// the permissions, the module mcp stands for every MCP server: mcp.delete_file also matches mcp_drive.delete_file.
func GuardPatternMatches(pattern, tool string) bool {
	if action, ok := strings.CutPrefix(pattern, "mcp."); ok && globMatches("mcp_*."+action, tool) {
		return true
	}
	return globMatches(pattern, tool)
}

func globMatches(pattern, tool string) bool {
	head, rest, wild := strings.Cut(pattern, "*")
	if !wild {
		return pattern == tool
	}
	if !strings.HasPrefix(tool, head) {
		return false
	}
	tool = tool[len(head):]
	for {
		part, next, more := strings.Cut(rest, "*")
		if !more {
			return strings.HasSuffix(tool, part)
		}
		i := strings.Index(tool, part)
		if i < 0 {
			return false
		}
		tool, rest = tool[i+len(part):], next
	}
}

// GuardText is a text for people, written once or once per language. A plain text is kept under the empty key.
type GuardText map[string]string

// UnmarshalYAML reads a plain text or a map from a language code to the text.
func (t *GuardText) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		*t = GuardText{"": n.Value}
		return nil
	case yaml.MappingNode:
		var m map[string]string
		if err := n.Decode(&m); err != nil {
			return err
		}
		*t = m
		return nil
	}
	return fmt.Errorf("line %d: write a text, or one text per language such as {fr: ..., en: ...}", n.Line)
}

// In returns the text in lang (fr, or fr-FR), else the plain text, else the English one, else any; empty when there is
// none.
func (t GuardText) In(lang string) string {
	base, _, _ := strings.Cut(strings.ToLower(lang), "-")
	for _, k := range []string{lang, base, "", "en"} {
		if s := strings.TrimSpace(t[k]); s != "" {
			return s
		}
	}
	keys := make([]string, 0, len(t))
	for k := range t {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if s := strings.TrimSpace(t[k]); s != "" {
			return s
		}
	}
	return ""
}
