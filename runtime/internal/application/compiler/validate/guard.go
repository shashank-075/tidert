package validate

import (
	"fmt"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

// checkGuard refuses a guard that would not protect what its author thinks it does: no rule, a rule without tools, or
// one that says nothing a permission does not already say.
func (v *validator) checkGuard() {
	if v.def.Security == nil || v.def.Security.Guard == nil {
		return
	}
	const at = "security.guard"
	g := v.def.Security.Guard
	v.enum(at+".mode", string(g.Mode), enumStrings(schema.AllGuardModes))
	v.enum(at+".on_failure", string(g.OnFailure), enumStrings(schema.AllGuardFailureEffects))
	for i, s := range g.AuthorizedBy {
		v.enum(fmt.Sprintf("%s.authorized_by.%d", at, i), string(s), enumStrings(schema.AllGuardSpeakers))
	}
	if g.History < 0 {
		v.errf(diagnostic.CodeOutOfRange, at+".history", "%s.history must be 1 or more", at)
	}
	if g.MaxArgumentChars < 0 {
		v.errf(diagnostic.CodeOutOfRange, at+".max_argument_chars", "%s.max_argument_chars must be 1 or more", at)
	}
	if len(g.Rules) == 0 && g.Mode != schema.GuardOff {
		v.errf(diagnostic.CodeMissingRequired, at, "%s has no rules, so it protects nothing: add a rule with the tools to judge", at)
	}
	seen := map[string]bool{}
	for i := range g.Rules {
		v.checkGuardRule(fmt.Sprintf("%s.rules.%d", at, i), &g.Rules[i], seen)
	}
}

func (v *validator) checkGuardRule(at string, r *schema.GuardRule, seen map[string]bool) {
	switch {
	case strings.TrimSpace(r.ID) == "":
		v.errf(diagnostic.CodeMissingRequired, at, "%s needs an id: it names the rule in approvals and traces", at)
	case seen[r.ID]:
		v.errf(diagnostic.CodeDuplicateID, at+".id", "%s: the id %q is already used by another rule", at, r.ID)
	}
	seen[r.ID] = true
	if len(r.Tools) == 0 && r.MinRisk == "" {
		v.errf(diagnostic.CodeMissingRequired, at, "%s covers no tool: list its tools, or set min_risk", at)
	}
	v.enum(at+".min_risk", string(r.MinRisk), enumStrings(schema.AllRiskLevels))
	v.enum(at+".then", string(r.Then), enumStrings(schema.AllGuardRuleEffects))
	if strings.TrimSpace(r.When) == "" && strings.TrimSpace(r.Unless) == schema.GuardUnlessNever {
		v.errf(diagnostic.CodeMissingRequired, at,
			"%s stops every call to its tools: add a when, or use tools.capabilities.approve or deny, which need no model", at)
	}
	for field, t := range map[string]*float64{"when_threshold": r.WhenThreshold, "unless_threshold": r.UnlessThreshold} {
		if t != nil && (*t <= 0 || *t >= 1) {
			v.errf(diagnostic.CodeOutOfRange, at+"."+field, "%s.%s must be between 0 and 1, both excluded", at, field)
		}
	}
	if r.WhenThreshold != nil && strings.TrimSpace(r.When) == "" {
		v.errf(diagnostic.CodeMissingRequired, at+".when_threshold", "%s.when_threshold needs a when", at)
	}
	if r.UnlessThreshold != nil && strings.TrimSpace(r.Unless) == schema.GuardUnlessNever {
		v.errf(diagnostic.CodeMissingRequired, at+".unless_threshold", "%s.unless_threshold has no effect with unless: never", at)
	}
}
