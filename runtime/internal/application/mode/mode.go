package mode

import (
	"fmt"
	"sort"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/policy"
	"github.com/tidert/tidert/runtime/internal/application/toolname"
)

type EffectiveTurn struct {
	ActiveModeID string
	ModeLabel    string
	MaxTurns     int
	Timeout      float64

	SystemPromptSuffix string

	ToolGrants []schema.CapabilityGrant
}

func (e EffectiveTurn) Filtered() bool { return e.ToolGrants != nil }

type AppDefaults struct {
	DefaultMode string
	MaxTurns    int
	Timeout     float64
}

func DefaultModeID(modes map[string]schema.ModeDef, order []string, declared string) string {
	if len(modes) == 0 {
		return ""
	}
	if declared != "" {
		if _, ok := modes[declared]; ok {
			return declared
		}
	}
	if _, ok := modes["auto"]; ok {
		return "auto"
	}
	for _, id := range order {
		if _, ok := modes[id]; ok {
			return id
		}
	}
	return ""
}

func Resolve(modes map[string]schema.ModeDef, order []string, modeID string, def AppDefaults) EffectiveTurn {
	resolvedID := modeID
	if resolvedID == "" {
		resolvedID = DefaultModeID(modes, order, def.DefaultMode)
	}
	md, ok := modes[resolvedID]
	if resolvedID == "" || !ok {
		return EffectiveTurn{
			MaxTurns: def.MaxTurns,
			Timeout:  def.Timeout,
		}
	}

	grants := md.ToolGrants
	if len(grants) == 0 {
		grants = nil
	}

	label := md.Label
	if label == "" {
		label = capitalize(resolvedID)
	}

	maxTurns := def.MaxTurns
	if md.MaxTurns != nil && *md.MaxTurns > 0 {
		maxTurns = *md.MaxTurns
	}
	timeout := def.Timeout
	if md.Timeout != nil && *md.Timeout > 0 {
		timeout = *md.Timeout
	}
	return EffectiveTurn{
		ActiveModeID:       resolvedID,
		ModeLabel:          label,
		MaxTurns:           maxTurns,
		Timeout:            timeout,
		SystemPromptSuffix: md.SystemPrompt,
		ToolGrants:         grants,
	}
}

func ComputeToolPartition(grants []schema.CapabilityGrant, offered []string) (allowed, blocked map[string]struct{}) {
	allowed = make(map[string]struct{}, len(offered))
	blocked = make(map[string]struct{})
	if grants == nil {
		for _, n := range offered {
			allowed[n] = struct{}{}
		}
		return allowed, blocked
	}

	whole := make(map[string]bool)
	scoped := make(map[string]map[string]struct{})
	for _, g := range grants {
		if g.Module == "" {
			continue
		}
		actions := g.EffectiveTools()
		if len(actions) == 0 {
			whole[g.Module] = true
			continue
		}
		set := scoped[g.Module]
		if set == nil {
			set = make(map[string]struct{}, len(actions))
			scoped[g.Module] = set
		}
		for _, a := range actions {
			set[a] = struct{}{}
		}
	}

	for _, name := range offered {
		module, action := splitFQN(name)

		if policy.IsSystemModule(module) || policy.IsMetaTool(action) || policy.IsRuntimeInternalModule(module) {
			allowed[name] = struct{}{}
			continue
		}
		if whole[module] {
			allowed[name] = struct{}{}
			continue
		}
		if set, ok := scoped[module]; ok {
			if _, ok := set[action]; ok {
				allowed[name] = struct{}{}
				continue
			}
		}
		blocked[name] = struct{}{}
	}
	return allowed, blocked
}

func BuildModeSwitchMessage(eff EffectiveTurn, allowed, blocked map[string]struct{}) string {
	return BuildModeSwitchMessageFor(eff, allowed, blocked, false)
}

// BuildModeSwitchMessageFor is BuildModeSwitchMessage for an app that may
// (agentCanSwitch, runtime.agent_can_switch_mode) or may not let the agent
// change mode itself: the note must never contradict what the agent can do.
func BuildModeSwitchMessageFor(eff EffectiveTurn, allowed, blocked map[string]struct{}, agentCanSwitch bool) string {
	label := eff.ModeLabel
	if label == "" {
		label = eff.ActiveModeID
	}
	parts := make([]string, 0, 6)
	if label != "" {
		parts = append(parts, "[Mode: "+label+"]")
	} else {
		parts = append(parts, "[Mode]")
	}
	if len(blocked) == 0 {
		parts = append(parts, "All tools are available in this mode.")
	} else {
		parts = append(parts,
			"Tools available in this mode: "+summarizeToolNames(sortedKeys(allowed)),
			"Tools blocked in this mode: "+summarizeToolNames(sortedKeys(blocked)),
		)
		if agentCanSwitch {
			parts = append(parts, "If you need a blocked tool, switch to a mode that allows it with change_mode. Do not retry a blocked tool.")
		} else {
			parts = append(parts, "If you need a blocked tool, ask the user to switch to a mode that allows it. Do not retry a blocked tool.")
		}
	}
	if agentCanSwitch {
		parts = append(parts, AgentModeSwitchHowTo)
	} else {
		parts = append(parts, ModeSwitcherHowTo)
	}
	return strings.Join(parts, "\n\n")
}

// AgentModeSwitchHowTo replaces ModeSwitcherHowTo when the app lets the agent
// change mode itself.
const AgentModeSwitchHowTo = `You can switch modes yourself with the change_mode tool (the person sees the switch and can cancel it). When your instructions say to move to another mode, call change_mode yourself — never ask the person to switch for you. They can also switch with the mode pill left of Send in the composer.`

// ModeSwitcherHowTo is the platform-wide description of TideRT's mode pill.
// Injected on mode switch and when a tool is blocked by the active mode, so
// every app (not just Craft) can tell the user exactly where to click.
const ModeSwitcherHowTo = `How the user switches modes (TideRT UI — you cannot switch yourself):
1. Chat panel, BOTTOM composer (where they type).
2. On the RIGHT of that bar, immediately LEFT of Send (and left of the mic if shown): a small pill showing the current mode name (e.g. Plan) with a chevron.
3. They click that pill → a menu lists this app's modes → they pick the mode they need.
4. Their NEXT message runs in that mode. Never invent another control (Settings, Preview tab, sidebar). Guide them to that composer pill in plain language.`

// BlockedToolError is the synthetic error when a tool is refused by the mode guard.
func BlockedToolError(toolName, modeLabel, allowedList string) string {
	return BlockedToolErrorFor(toolName, modeLabel, allowedList, false)
}

// BlockedToolErrorFor is BlockedToolError for an app that may let the agent
// change mode itself (then it switches instead of asking the person).
func BlockedToolErrorFor(toolName, modeLabel, allowedList string, agentCanSwitch bool) string {
	if agentCanSwitch {
		if modeLabel == "" {
			modeLabel = "(unknown)"
		}
		if allowedList == "" {
			allowedList = "(none)"
		}
		return fmt.Sprintf(
			"Tool %q is blocked in mode %q. Allowed tools: %s. Do not retry this call. If you really need it, switch to a mode that allows it with change_mode. %s",
			toolName, modeLabel, allowedList, AgentModeSwitchHowTo,
		)
	}
	if modeLabel == "" {
		modeLabel = "(unknown)"
	}
	if allowedList == "" {
		allowedList = "(none)"
	}
	return fmt.Sprintf(
		"Tool %q is blocked in mode %q. Allowed tools: %s. Do not retry this call. Ask the user to switch mode via the composer mode pill (bottom of chat, left of Send). %s",
		toolName, modeLabel, allowedList, ModeSwitcherHowTo,
	)
}

func splitFQN(name string) (module, action string) {
	fqn := toolname.Canonicalize(name)
	if i := strings.IndexByte(fqn, '.'); i >= 0 {
		return fqn[:i], fqn[i+1:]
	}
	return fqn, ""
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func summarizeToolNames(names []string) string {
	if len(names) == 0 {
		return "(none)"
	}
	const maxActionsPerModule = 4
	byModule := make(map[string][]string, len(names))
	moduleOrder := make([]string, 0, len(names))
	for _, n := range names {
		module, action := n, ""
		if i := strings.IndexByte(n, '.'); i >= 0 {
			module, action = n[:i], n[i+1:]
		}
		if _, ok := byModule[module]; !ok {
			moduleOrder = append(moduleOrder, module)
		}
		if action != "" {
			byModule[module] = append(byModule[module], action)
		}
	}
	sort.Strings(moduleOrder)
	parts := make([]string, 0, len(moduleOrder))
	for _, m := range moduleOrder {
		actions := byModule[m]
		switch {
		case len(actions) == 0:
			parts = append(parts, m)
		case len(actions) <= maxActionsPerModule:
			parts = append(parts, m+": "+strings.Join(actions, ", "))
		default:
			parts = append(parts, fmt.Sprintf("%s (%d actions)", m, len(actions)))
		}
	}
	return strings.Join(parts, "; ")
}

func capitalize(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + strings.ToLower(s[1:])
}
