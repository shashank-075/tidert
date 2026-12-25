package compiler

import (
	"fmt"
	"maps"
	"slices"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/position"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

func checkInertFields(entry string, def *schema.AppDefinition, bag *diagnostic.Bag) {
	warn := func(path, hint string) {
		msg := path + ": this field has no effect in this version"
		if hint != "" {
			msg += ": " + hint
		}
		bag.Add(diagnostic.Warningf(diagnostic.CodeInertField, position.Pos{File: entry}, "%s", msg).WithPath(path))
	}

	if def.App.AttachmentsMode != "" {
		warn("app.attachments_mode", "")
	}
	if len(def.App.Features) > 0 {
		warn("app.features", "features an interface reads go under ui.features")
	}

	if rt := def.Runtime; rt != nil {
		if len(rt.Modes) == 0 {
			if rt.MaxTurns != 0 {
				warn("runtime.max_turns", "it applies only when runtime.modes is declared; agents[].max_tool_iterations caps the tool steps of every turn")
			}
			if rt.Timeout != 0 {
				warn("runtime.timeout", "it applies only when runtime.modes is declared")
			}
		}
		if len(rt.DirectModules) > 0 {
			warn("runtime.direct_modules", "use runtime.tool_injection, and runtime.tool_focus.core with focused injection")
		}
		if rt.SessionMode != "" {
			warn("runtime.session_mode", "")
		}
		if rt.Watchers {
			warn("runtime.watchers", "")
		}
		if rt.DefaultChannel != "" {
			warn("runtime.default_channel", "")
		}
		if rt.Workbench != nil {
			warn("runtime.workbench", "")
		}
		if rt.WorkbenchMaxChars != 0 {
			warn("runtime.workbench_max_chars", "")
		}
		if rt.WorkbenchReflection != nil {
			warn("runtime.workbench_reflection", "")
		}
		if rt.WorkbenchErrorMemory != nil {
			warn("runtime.workbench_error_memory", "")
		}
		if rt.PayloadSchema != nil {
			warn("runtime.payload_schema", "")
		}
		if in := rt.Input; in != nil {
			if len(in.Accept) > 0 {
				warn("runtime.input.accept", "")
			}
			if in.MaxSize != "" {
				warn("runtime.input.max_size", "")
			}
			if in.Description != "" {
				warn("runtime.input.description", "")
			}
		}
		if out := rt.Output; out != nil {
			if out.Format != "" {
				warn("runtime.output.format", "")
			}
			if out.Description != "" {
				warn("runtime.output.description", "")
			}
		}
	}

	for i, a := range def.Agents {
		if a.Brain.NativeToolUse != nil {
			warn(fmt.Sprintf("agents.%d.brain.native_tool_use", i), "")
		}
		if a.Capabilities.Config != nil {
			warn(fmt.Sprintf("agents.%d.capabilities", i), "tool rules apply to the whole app: declare them under tools.capabilities; a list of skill names is what this field reads")
		}
	}

	for i, d := range def.Documents {
		if d.Match != "" {
			warn(fmt.Sprintf("documents.%d.match", i), "")
		}
		for j, c := range d.Collections {
			if c.Grain != "" {
				warn(fmt.Sprintf("documents.%d.collections.%d.grain", i, j), "")
			}
		}
	}

	if def.Channel != nil && def.Channel.Lifecycle != nil {
		warn("channel.lifecycle", "")
	}

	if def.Tools != nil {
		warnMCPFields(def.Tools.Modules["mcp"].Config, warn)
	}

	if v := def.Voice; v != nil {
		if v.Engine != "" {
			warn("voice.engine", "a call picks its engine with engine=realtime in its address")
		}
		if v.STTModel != "" {
			warn("voice.stt_model", "a pipeline call names its model with stt_model in its address")
		}
		if v.TTSModel != "" {
			warn("voice.tts_model", "a pipeline call names its model with tts_model in its address")
		}
	}
}

func warnMCPFields(cfg map[string]any, warn func(path, hint string)) {
	const path = "tools.modules.mcp.config."
	for _, name := range []string{"cache", "middleware"} {
		if _, set := cfg[name]; set {
			warn(path+name, "")
		}
	}
	servers, _ := schema.NormalizeServers(cfg["servers"])
	for _, id := range slices.Sorted(maps.Keys(servers)) {
		sc := servers[id]
		for _, f := range []struct {
			name string
			set  bool
			hint string
		}{
			{"cache_ttl", sc.CacheTTL != 0, ""},
			{"cacheable_tools", len(sc.CacheableTools) > 0, ""},
			{"buffer_size", sc.BufferSize != 0, ""},
			{"examples", len(sc.Examples) > 0, "write them in the tool's own description"},
			{"middleware", len(sc.Middleware) > 0, ""},
		} {
			if f.set {
				warn(path+"servers."+id+"."+f.name, f.hint)
			}
		}
	}
}
