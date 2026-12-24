package validate

import (
	"fmt"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

func (v *validator) checkBounds() {
	v.checkApp()
	v.checkRuntimeBounds()
	for i, a := range v.def.Agents {
		v.checkBrainBounds(a.Brain, fmt.Sprintf("agents.%d.brain", i))
		v.checkToolFocus(a.ToolFocus, fmt.Sprintf("agents.%d.tool_focus", i))
		if a.Pool != nil {
			v.checkPool(*a.Pool, fmt.Sprintf("agents.%d.pool", i))
		}
	}
	if v.def.Tools != nil && v.def.Tools.Capabilities != nil {
		c := v.def.Tools.Capabilities
		if c.ApprovalTimeout != 0 && (c.ApprovalTimeout < 30 || c.ApprovalTimeout > 3600) {
			v.errf(diagnostic.CodeOutOfRange, "tools.capabilities.approval_timeout",
				"approval_timeout must be in [30, 3600] (got %d)", c.ApprovalTimeout)
		}
	}
	if v.def.UI != nil {
		v.checkUI(*v.def.UI, "ui")
	}
	if v.def.Runtime != nil {
		for i, t := range v.def.Runtime.Triggers {
			if t.Port != 0 && (t.Port < 1024 || t.Port > 65535) {
				v.errf(diagnostic.CodeOutOfRange,
					fmt.Sprintf("runtime.triggers.%d.port", i),
					"trigger port must be in [1024, 65535] (got %d)", t.Port)
			}
		}
		if v.def.Runtime.Context != nil {
			v.checkContext(*v.def.Runtime.Context, "runtime.context")
		}
	}
}

func (v *validator) checkApp() {
	a := v.def.App
	if l := len(a.ShortName); l > 32 {
		v.errf(diagnostic.CodeBadLength, "app.short_name",
			"short_name must be at most 32 chars (got %d)", l)
	}
}

func (v *validator) checkRuntimeBounds() {
	rt := v.def.Runtime
	if rt == nil {
		return
	}
	v.checkToolFocus(rt.ToolFocus, "runtime.tool_focus")
	if rt.MaxTurns != 0 && rt.MaxTurns < 1 {
		v.errf(diagnostic.CodeOutOfRange, "runtime.max_turns",
			"max_turns must be >= 1 (got %d)", rt.MaxTurns)
	}
	if rt.Timeout != 0 && rt.Timeout <= 0 {
		v.errf(diagnostic.CodeOutOfRange, "runtime.timeout",
			"timeout must be > 0 (got %g)", rt.Timeout)
	}
	if rt.MaxSessionsPerUser < 0 {
		v.errf(diagnostic.CodeOutOfRange, "runtime.max_sessions_per_user",
			"max_sessions_per_user must be >= 0 (got %d)", rt.MaxSessionsPerUser)
	}
	if rt.MaxConcurrentActivations != 0 && rt.MaxConcurrentActivations < 1 {
		v.errf(diagnostic.CodeOutOfRange, "runtime.max_concurrent_activations",
			"max_concurrent_activations must be >= 1 (got %d)", rt.MaxConcurrentActivations)
	}
	if sa := rt.SubAgents; sa != nil {
		for _, f := range []struct {
			name string
			n    int64
		}{{"max_parallel", int64(sa.MaxParallel)}, {"max_runs", int64(sa.MaxRuns)}, {"run_max_tokens", sa.RunMaxTokens}} {
			if f.n < 0 {
				v.errf(diagnostic.CodeOutOfRange, "runtime.sub_agents."+f.name,
					"%s must be >= 0, 0 meaning no limit (got %d)", f.name, f.n)
			}
		}
		if sa.MaxDepth != nil && *sa.MaxDepth < 0 {
			v.errf(diagnostic.CodeOutOfRange, "runtime.sub_agents.max_depth",
				"max_depth must be >= 0, 0 meaning no limit (got %d)", *sa.MaxDepth)
		}
		if sa.RunTimeout < 0 {
			v.errf(diagnostic.CodeOutOfRange, "runtime.sub_agents.run_timeout",
				"run_timeout must be >= 0 seconds, 0 meaning none (got %g)", sa.RunTimeout)
		}
	}
}

func (v *validator) checkToolFocus(f *schema.ToolFocus, base string) {
	if f != nil && f.MaxIdleSearches < 0 {
		v.errf(diagnostic.CodeOutOfRange, base+".max_idle_searches",
			"max_idle_searches must be >= 0, 0 meaning no limit (got %d)", f.MaxIdleSearches)
	}
}

func (v *validator) checkBrainBounds(b schema.Brain, base string) {
	if b.Temperature != nil && (*b.Temperature < 0 || *b.Temperature > 2) {
		v.errf(diagnostic.CodeOutOfRange, base+".temperature",
			"temperature must be in [0, 2] (got %g)", *b.Temperature)
	}
	if b.TopP != nil && (*b.TopP < 0 || *b.TopP > 1) {
		v.errf(diagnostic.CodeOutOfRange, base+".top_p",
			"top_p must be in [0, 1] (got %g)", *b.TopP)
	}
	if b.MaxTokens != nil && *b.MaxTokens <= 0 {
		v.errf(diagnostic.CodeOutOfRange, base+".max_tokens",
			"max_tokens must be > 0 (got %d)", *b.MaxTokens)
	}
	if b.Timeout != nil && *b.Timeout <= 0 {
		v.errf(diagnostic.CodeOutOfRange, base+".timeout",
			"timeout must be > 0 (got %g)", *b.Timeout)
	}
	if b.MaxImagesPerTurn < 0 || b.MaxImagesPerTurn > 100 {
		v.errf(diagnostic.CodeOutOfRange, base+".max_images_per_turn",
			"max_images_per_turn must be in [0, 100] (got %d)", b.MaxImagesPerTurn)
	}
	if b.Fallback != nil {
		v.checkBrainBounds(*b.Fallback, base+".fallback")
	}
}

func (v *validator) checkPool(p schema.AgentPoolConfig, base string) {
	if p.MaxWorkers != 0 && (p.MaxWorkers < 1 || p.MaxWorkers > 100) {
		v.errf(diagnostic.CodeOutOfRange, base+".max_workers",
			"max_workers must be in [1, 100] (got %d)", p.MaxWorkers)
	}
	if p.AutoRetry < 0 || p.AutoRetry > 5 {
		v.errf(diagnostic.CodeOutOfRange, base+".auto_retry",
			"auto_retry must be in [0, 5] (got %d)", p.AutoRetry)
	}
}

func (v *validator) checkUI(u schema.UIBlock, base string) {
	if u.Workspace != nil {
		if w := u.Workspace.WidthPct; w != 0 && (w < 10 || w > 90) {
			v.errf(diagnostic.CodeOutOfRange, base+".workspace.width_pct",
				"width_pct must be in [10, 90] (got %d)", w)
		}
	}
	if u.Activity != nil {
		if n := u.Activity.MaxRecent; n != 0 && (n < 5 || n > 500) {
			v.errf(diagnostic.CodeOutOfRange, base+".activity.max_recent",
				"max_recent must be in [5, 500] (got %d)", n)
		}
	}
	if u.Visual != nil && u.Visual.FontScale != nil {
		if s := *u.Visual.FontScale; s < 0.85 || s > 1.4 {
			v.errf(diagnostic.CodeOutOfRange, base+".visual.font_scale",
				"font_scale must be in [0.85, 1.4] (got %v)", s)
		}
	}
}

func (v *validator) checkContext(c schema.ContextConfig, base string) {
	if c.MaxTokens < 0 || c.MaxTokens > 2_000_000 {
		v.errf(diagnostic.CodeOutOfRange, base+".max_tokens",
			"max_tokens must be in [0, 2_000_000] (got %d)", c.MaxTokens)
	}
	if c.CompressionTrigger != 0 && (c.CompressionTrigger < 0 || c.CompressionTrigger > 1) {
		v.errf(diagnostic.CodeOutOfRange, base+".compression_trigger",
			"compression_trigger must be in [0, 1] (got %g)", c.CompressionTrigger)
	}
	switch c.Memory {
	case "", schema.ContextMemorySession, schema.ContextMemoryShared:
	default:
		v.errf(diagnostic.CodeOutOfRange, base+".memory",
			"memory must be %q or %q (got %q)", schema.ContextMemorySession, schema.ContextMemoryShared, c.Memory)
	}
}

var _ = schema.ModeBackground
