package validate

import (
	"sort"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

var armedChannelAdapters = map[string]struct{}{
	"cron": {}, "webhook": {}, "rss": {},
	"telegram": {}, "discord": {}, "whatsapp": {}, "connector": {},
}

// hasArmedChannelTrigger is true when tide-background can actually arm
// at least one provider (matches discovery.BuildPlan V1 adapters).
func hasArmedChannelTrigger(def *schema.AppDefinition) bool {
	if def.Tools == nil {
		return false
	}
	mod, ok := def.Tools.Modules["channels"]
	if !ok {
		return false
	}
	providers, _ := mod.Config["providers"].(map[string]any)
	for _, raw := range providers {
		p, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		adapter, _ := p["adapter"].(string)
		if _, ok := armedChannelAdapters[adapter]; ok {
			return true
		}
	}
	return false
}

// onlyChannelPlugins is true when every provider names a channel plugin.
func onlyChannelPlugins(config map[string]any) bool {
	providers, _ := config["providers"].(map[string]any)
	for _, raw := range providers {
		p, _ := raw.(map[string]any)
		if channel, _ := p["channel"].(string); channel == "" {
			return false
		}
	}
	return len(providers) > 0
}

// Deprecated: prefer hasArmedChannelTrigger. Kept for any external callers.
func hasChannelTrigger(def *schema.AppDefinition) bool {
	return hasArmedChannelTrigger(def)
}

func (v *validator) checkMode() {
	if v.def.Runtime == nil {
		return
	}
	rt := v.def.Runtime
	m := mode(v.def)

	// No explicit runtime.mode: it still compiles (defaults to conversation),
	// but say so loudly instead of silently — a background/one_shot app left
	// without its mode is the single most common "compiles but does nothing"
	// mistake. The author (or the building agent) must pick one on purpose.
	if rt.Mode == "" {
		v.warnf(diagnostic.CodeModeNotSet, "runtime.mode",
			"runtime.mode is not set — defaulting to conversation. Set it explicitly: conversation (someone chats with it), background (runs on its own via a channel — cron/webhook/…), one_shot (one input in, one output out), or voice (someone talks with it).")
	}

	if len(rt.Triggers) > 0 {
		v.errf(diagnostic.CodeModeFieldMisuse, "runtime.triggers",
			"runtime.triggers[] is not armed by tide-background; use tools.modules.channels.config.providers (cron/webhook/rss/telegram/…)")
	}
	if rt.Flow != nil {
		v.errf(diagnostic.CodeModeFieldMisuse, "runtime.flow",
			"runtime.flow is never read by the flow engine; declare the graph under the top-level flow: block instead")
	}
	if m == "background" && !hasArmedChannelTrigger(v.def) {
		v.errf(diagnostic.CodeMissingTrigger, "runtime",
			"mode: background requires at least one armed channel provider (cron, webhook, rss, telegram, whatsapp, discord, or connector)")
	}
	// pushTriggersAs (internal/transport/server/api_apps_bg.go) arms every enabled
	// provider it finds under tools.modules.channels on install/publish -
	// it never checks runtime.mode. Left behind after switching a background
	// app back to conversation/one_shot (the builder didn't strip it either,
	// until this rule + the matching client-side fix), those triggers would
	// arm for real against an app that no longer looks background at all.
	// A channel plugin is the exception: people converse through it.
	if m != "background" && v.def.Tools != nil {
		if mod, ok := v.def.Tools.Modules["channels"]; ok && (m != "conversation" || !onlyChannelPlugins(mod.Config)) {
			v.errf(diagnostic.CodeModeFieldMisuse, "tools.modules.channels",
				"tools.modules.channels is only valid in mode: background (current mode: %s) - tide-background arms every provider found here regardless of mode", m)
		}
	}

	if m != "one_shot" {
		if rt.Input != nil {
			v.errf(diagnostic.CodeBadInputOutput, "runtime.input",
				"runtime.input is only valid in mode: one_shot (current mode: %s)", m)
		}
		if rt.Output != nil {
			v.errf(diagnostic.CodeBadInputOutput, "runtime.output",
				"runtime.output is only valid in mode: one_shot (current mode: %s)", m)
		}
	}

	// ui.greeting / ui.workspace / ui.activity / ui.theme / ui.features have
	// real meaning even for a background app (shown on its install/detail
	// card, hidden from a workspace switcher, the builder's own from-zero
	// scaffold stamps ui.features on every new app regardless of mode, ...) -
	// lead-triage, a shipped builtin, uses greeting + workspace in
	// mode: background. Only the fields that actually configure interactive
	// chat-composer UI (no client ever opens a headless background app's
	// composer) are rejected here, mirroring what the builder canvas now
	// refuses to let a background app's "+" menu create in the first place.
	if m == "background" && v.def.UI != nil {
		composerOnly := []struct {
			path string
			set  bool
		}{
			{"ui.composer", v.def.UI.Composer != nil},
			{"ui.widgets", v.def.UI.Widgets != nil},
			{"ui.slots", v.def.UI.Slots != nil},
			{"ui.tool_renderers", v.def.UI.ToolRenderers != nil},
			{"ui.message_actions", v.def.UI.MessageActions != nil},
			{"ui.client_tools", len(v.def.UI.ClientTools) > 0},
		}
		for _, f := range composerOnly {
			if f.set {
				v.errf(diagnostic.CodeModeFieldMisuse, f.path,
					"%s configures the interactive chat composer, which mode: background has no client for", f.path)
			}
		}
	}

	if m == "pipeline" {
		v.errf(diagnostic.CodeModeFieldMisuse, "runtime.mode",
			"mode: pipeline is not executed by the daemon; use conversation/one_shot/background with a flow: graph (or call_app) instead")
		return
	}

	if m != "pipeline" && len(rt.Pipeline) > 0 {
		v.errf(diagnostic.CodeModeFieldMisuse, "runtime.pipeline",
			"runtime.pipeline is only valid in mode: pipeline (current mode: %s)", m)
	}
	if m == "pipeline" && len(rt.Pipeline) == 0 {
		v.errf(diagnostic.CodeBadInputOutput, "runtime.pipeline",
			"mode: pipeline requires at least one pipeline step")
	}

	if (m == "one_shot" || m == "pipeline") && rt.EntryAgent == "" && len(v.def.Agents) > 1 && !hasCoordinator(v.def) {
		v.errf(diagnostic.CodeNoEntryAgent, "runtime",
			"mode: %s with multiple agents requires runtime.entry_agent or a coordinator role", m)
	}
}

var knownModeIcons = map[string]struct{}{
	"lightbulb": {}, "map": {}, "sparkles": {}, "wrench": {}, "shield": {},
}

var knownModeAccents = map[string]struct{}{
	"primary": {}, "secondary": {}, "cyan": {}, "purple": {},
	"red": {}, "green": {}, "orange": {},
}

func (v *validator) checkComposerModes() {
	if v.def.Runtime == nil || len(v.def.Runtime.Modes) == 0 {
		return
	}
	rt := v.def.Runtime
	for _, id := range composerModeIDs(rt) {
		md := rt.Modes[id]
		base := "runtime.modes." + id

		if md.Icon != "" {
			if _, ok := knownModeIcons[md.Icon]; !ok {
				v.warnf(diagnostic.CodeUnknownEnumHint, base+".icon",
					"unknown mode icon %q (known: lightbulb, map, sparkles, wrench, shield); the client will pick a default", md.Icon)
			}
		}
		if md.Accent != "" {
			if _, ok := knownModeAccents[md.Accent]; !ok {
				v.warnf(diagnostic.CodeUnknownEnumHint, base+".accent",
					"unknown mode accent %q (known: primary, secondary, cyan, purple, red, green, orange); the client will fall back to the theme accent", md.Accent)
			}
		}
		if md.MaxTurns != nil && *md.MaxTurns < 1 {
			v.errf(diagnostic.CodeOutOfRange, base+".max_turns",
				"max_turns must be >= 1 (got %d)", *md.MaxTurns)
		}
		if md.Timeout != nil && *md.Timeout <= 0 {
			v.errf(diagnostic.CodeOutOfRange, base+".timeout",
				"timeout must be > 0 (got %g)", *md.Timeout)
		}
	}
}

func composerModeIDs(rt *schema.RuntimeBlock) []string {
	seen := make(map[string]struct{}, len(rt.Modes))
	order := make([]string, 0, len(rt.Modes))
	for _, id := range rt.ModesOrder {
		if _, ok := rt.Modes[id]; ok {
			if _, dup := seen[id]; !dup {
				order = append(order, id)
				seen[id] = struct{}{}
			}
		}
	}
	rest := make([]string, 0, len(rt.Modes))
	for id := range rt.Modes {
		if _, ok := seen[id]; !ok {
			rest = append(rest, id)
		}
	}
	sort.Strings(rest)
	return append(order, rest...)
}

func hasCoordinator(def *schema.AppDefinition) bool {
	for _, a := range def.Agents {
		if a.Role == "coordinator" {
			return true
		}
	}
	return false
}
