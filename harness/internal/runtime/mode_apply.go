package runtime

import (
	"context"
	"sort"
	"strings"

	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/turn"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/mode"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
)

type indexProvider interface {
	IndexFor(appID, agentID, userID string) *index.ToolIndex
}

type modeGuard struct {
	allowed     map[string]struct{}
	label       string
	allowedList string
	canSwitch   bool // runtime.agent_can_switch_mode: the agent switches itself
}

func (g *modeGuard) blocks(canonicalName string) bool {
	if g == nil {
		return false
	}
	_, ok := g.allowed[canonicalName]
	return !ok
}

func (g *modeGuard) blockedError(toolName string) string {
	return mode.BlockedToolErrorFor(toolName, g.label, g.allowedList, g.canSwitch)
}

type modeGuardCtxKey struct{}

func withModeGuard(ctx context.Context, g *modeGuard) context.Context {
	if g == nil {
		return ctx
	}
	return context.WithValue(ctx, modeGuardCtxKey{}, g)
}

func modeGuardFromCtx(ctx context.Context) *modeGuard {
	g, _ := ctx.Value(modeGuardCtxKey{}).(*modeGuard)
	return g
}

func (e *Engine) applyTurnMode(
	ctx context.Context,
	tr *turn.Turn,
	app *appmgr.RuntimeApp,
	in TurnInput,
	agentID string,
	snap *sessionstore.SessionSnapshot,
	tools *[]llm.ToolSpec,
) (guard *modeGuard, maxTurns int, timeout float64, behaviorProfile, modePrompt string) {
	var (
		modes           map[string]schema.ModeDef
		order           []string
		declaredDefault string
		defMax          int
		defTimeout      float64
		canSwitch       bool
	)
	if app != nil && app.Definition != nil && app.Definition.Runtime != nil {
		rt := app.Definition.Runtime
		modes = rt.Modes
		order = rt.ModesOrder
		declaredDefault = rt.DefaultMode
		defMax = rt.MaxTurns
		defTimeout = rt.Timeout
		canSwitch = rt.AgentCanSwitchMode
	}
	if len(modes) == 0 {
		return nil, 0, 0, "", ""
	}

	requested := in.Mode
	if requested == "" {
		requested = snap.ActiveMode
	}
	eff := mode.Resolve(modes, order, requested, mode.AppDefaults{
		DefaultMode: declaredDefault,
		MaxTurns:    defMax,
		Timeout:     defTimeout,
	})
	if eff.ActiveModeID == "" {
		return nil, 0, 0, "", ""
	}

	offered := make([]string, 0, len(*tools))
	for _, t := range *tools {
		offered = append(offered, t.Name)
	}
	if ip, ok := e.Context.(indexProvider); ok {
		if idx := ip.IndexFor(in.AppID, agentID, in.UserID); idx != nil {
			offered = append(offered, idx.FQNList()...)
		}
	}
	allowed, blocked := mode.ComputeToolPartition(eff.ToolGrants, offered)

	if eff.Filtered() {
		kept := make([]llm.ToolSpec, 0, len(allowed))
		for _, t := range *tools {
			if _, ok := allowed[t.Name]; ok {
				kept = append(kept, t)
			}
		}
		*tools = kept

		canon := make(map[string]struct{}, len(allowed))
		for n := range allowed {
			canon[toolname.Canonicalize(n)] = struct{}{}
		}
		guard = &modeGuard{
			allowed:     canon,
			label:       eff.ModeLabel,
			allowedList: sortedJoin(allowed),
			canSwitch:   canSwitch,
		}
	}

	if eff.ActiveModeID != snap.ActiveMode {
		msg := mode.BuildModeSwitchMessageFor(eff, allowed, blocked, canSwitch)
		e.injectSystemDirective(ctx, in, tr.ID, msg, DirectiveModeSwitch, map[string]any{
			"mode_id":          eff.ActiveModeID,
			"mode_label":       eff.ModeLabel,
			"behavior_profile": eff.BehaviorProfile,
		}, nil)
		if st, err := e.Sessions.State(in.SessionID); err == nil && st != nil {
			*snap = st.Snapshot()
		}
	}

	promptSuffix := eff.SystemPromptSuffix
	// When the app lets the agent switch modes, the SYSTEM (which knows the real
	// declared modes) tells the agent what's available and how to switch - the
	// app author never writes this. Only added on opt-in; otherwise byte-for-byte
	// unchanged.
	if canSwitch {
		if guide := buildModeSwitchGuide(modes, order, eff.ActiveModeID); guide != "" {
			if promptSuffix != "" {
				promptSuffix += "\n\n" + guide
			} else {
				promptSuffix = guide
			}
		}
	}

	return guard, eff.MaxTurns, eff.Timeout, eff.BehaviorProfile, promptSuffix
}

// buildModeSwitchGuide renders the live list of modes an agent can switch to,
// straight from what the app declares, plus which one is active and how to move.
func buildModeSwitchGuide(modes map[string]schema.ModeDef, order []string, active string) string {
	if len(modes) == 0 {
		return ""
	}
	ids := order
	if len(ids) == 0 {
		ids = make([]string, 0, len(modes))
		for id := range modes {
			ids = append(ids, id)
		}
		sort.Strings(ids)
	}
	var b strings.Builder
	b.WriteString("## Modes\n\n")
	b.WriteString("You can switch modes yourself, mid-turn, with `change_mode(mode: \"<id>\")`. A mode changes which tools are available and how you work. Available modes:\n")
	for _, id := range ids {
		md, ok := modes[id]
		if !ok {
			continue
		}
		line := "- `" + id + "`"
		if md.Label != "" {
			line += " (" + md.Label + ")"
		}
		if md.Description != "" {
			line += " - " + md.Description
		}
		b.WriteString(line + "\n")
	}
	if active != "" {
		b.WriteString("\nYou are currently in mode `" + active + "`. Switch when the task calls for a different mode's tools; the user sees the switch and can cancel it.")
	}
	return b.String()
}

// modePartition computes the tool surface + guard for `targetMode`, derived from
// the FULL tool list `base` (never an already-filtered one). It is PURE: no
// directive injection, no snapshot writes, no input mutation - the opposite of
// applyTurnMode, which owns those side effects for the initial per-turn setup.
//
// It exists for the mid-turn re-apply: when the agent calls change_mode, that
// tool already emits the mode_switch event and updates ActiveMode; the engine
// loop then calls this to re-derive `tools` + `guard` for the next iteration,
// from the complete surface (so a switch to a less-restrictive mode gets its
// tools back). ok is false when the app declares no modes or the mode can't be
// resolved - the caller then keeps what it had. guard is nil when the mode does
// not restrict tools (full access), which the dispatch path treats as "no
// restriction". The partition logic mirrors applyTurnMode's lines above; kept
// separate on purpose so the proven initial path stays untouched.
func (e *Engine) modePartition(app *appmgr.RuntimeApp, in TurnInput, agentID, targetMode string, base []llm.ToolSpec) (tools []llm.ToolSpec, guard *modeGuard, ok bool) {
	if app == nil || app.Definition == nil || app.Definition.Runtime == nil {
		return nil, nil, false
	}
	rt := app.Definition.Runtime
	if len(rt.Modes) == 0 {
		return nil, nil, false
	}
	eff := mode.Resolve(rt.Modes, rt.ModesOrder, targetMode, mode.AppDefaults{
		DefaultMode: rt.DefaultMode,
		MaxTurns:    rt.MaxTurns,
		Timeout:     rt.Timeout,
	})
	if eff.ActiveModeID == "" {
		return nil, nil, false
	}
	if !eff.Filtered() {
		// The mode grants everything: the whole surface, no guard.
		return base, nil, true
	}
	offered := make([]string, 0, len(base))
	for _, t := range base {
		offered = append(offered, t.Name)
	}
	if ip, okp := e.Context.(indexProvider); okp {
		if idx := ip.IndexFor(in.AppID, agentID, in.UserID); idx != nil {
			offered = append(offered, idx.FQNList()...)
		}
	}
	allowed, _ := mode.ComputeToolPartition(eff.ToolGrants, offered)
	kept := make([]llm.ToolSpec, 0, len(base))
	for _, t := range base {
		if _, okk := allowed[t.Name]; okk {
			kept = append(kept, t)
		}
	}
	canon := make(map[string]struct{}, len(allowed))
	for n := range allowed {
		canon[toolname.Canonicalize(n)] = struct{}{}
	}
	return kept, &modeGuard{allowed: canon, label: eff.ModeLabel, allowedList: sortedJoin(allowed), canSwitch: rt.AgentCanSwitchMode}, true
}

func sortedJoin(set map[string]struct{}) string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}
