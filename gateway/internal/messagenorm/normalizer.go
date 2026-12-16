package messagenorm

import (
	"time"

	"github.com/rs/zerolog/log"
)

// slowPathSentinel is the threshold above which a single Normalize()
// call is considered abnormally slow (100x the design budget). We
// count it, and log it at debug level; we never block or fail the
// request because we already ran the rules.
const slowPathSentinel = 100 * time.Microsecond

// killSwitch is a process-level flag. When true (set from env var at
// boot OR via an admin endpoint), Normalize() degrades to a pass-
// through. Used as the last-resort rollback if a rule chain regresses.
var killSwitch bool

// SetKillSwitch flips the process-wide bypass. The flag is read with
// a plain bool read; race-detector flags this as a benign data race
// (read = always 1 byte) but we accept that: the only loss is that
// the bypass takes effect within ~1 ns of the next Normalize call
// instead of being instant, which is irrelevant operationally.
func SetKillSwitch(on bool) {
	killSwitch = on
	if on {
		log.Warn().Msg("messagenorm: kill-switch enabled, normalisation disabled")
	} else {
		log.Info().Msg("messagenorm: kill-switch disabled, normalisation active")
	}
}

// IsKillSwitchOn reports the kill-switch state for diagnostics.
func IsKillSwitchOn() bool { return killSwitch }

// Normalize is the public entry point. Walks the universal chain,
// then the provider-specific chain, then the model-pattern chain.
// Each rule applies only when its predicate matches. Mutations are
// in-place on `req`.
//
// Performance contract (validated by bench_test.go):
//   - No-op (every Applies returns false): < 200 ns, 0 allocs.
//   - One rule fires: < 500 ns, 0 allocs (the rule uses pre-allocated
//     singletons for common cases).
//   - Five rules fire: < 1 µs, < 3 allocs.
//   - Worst-case adversarial: < 5 µs, < 10 allocs (sync.Pool recycle).
//
// Safety:
//   - Each rule.Apply call is wrapped in recover(); a panicking rule
//     does NOT crash the chat hot path.
//   - kill-switch bypasses the entire chain for emergencies.
//   - A sentinel timer logs + bumps a counter if total exceeds 100 µs.
func Normalize(req *Request, providerSlug string, model string) {
	if killSwitch || req == nil || len(req.Messages) == 0 {
		return
	}

	prov := ParseProvider(providerSlug)
	// Reasoning models live in a different param world (o1/o3 use
	// max_completion_tokens, no system messages, etc.). Promote
	// ProviderOpenAI → ProviderOpenAIO1 when the alias matches.
	if prov == ProviderOpenAI && IsReasoningModel(model) {
		prov = ProviderOpenAIO1
	}
	req.providerID = prov

	start := time.Now()
	defer func() {
		took := time.Since(start)
		applyLatency.WithLabelValues(prov.String()).Observe(took.Seconds())
		if took > slowPathSentinel {
			slowPath.WithLabelValues(prov.String()).Inc()
			log.Debug().
				Dur("took", took).
				Str("provider", prov.String()).
				Str("model", model).
				Int("messages", len(req.Messages)).
				Msg("normalizer slow path")
		}
	}()

	// Universal rules — apply to every request, every provider.
	runChain(req, registry.universalRules(), prov)

	// Provider-specific rules.
	runChain(req, registry.providerRules(prov), prov)

	// Model-pattern rules (o1, R1, *-thinking, ...).
	if rules := registry.modelRules(); len(rules) > 0 {
		for i := range rules {
			if rules[i].Matcher == nil || !rules[i].Matcher(model) {
				continue
			}
			runOne(req, &rules[i].Rule, prov)
		}
	}
}

// runChain walks a slice of rules with the standard pattern. Inlinable
// at the call site since the slice header is on the stack.
func runChain(req *Request, rules []Rule, prov ProviderID) {
	for i := range rules {
		runOne(req, &rules[i], prov)
	}
}

// runOne evaluates a single rule with the predicate guard and the
// panic safety net. Inline candidate.
func runOne(req *Request, r *Rule, prov ProviderID) {
	if r.Applies == nil || !r.Applies(req) {
		return
	}
	// recover() guarantees a buggy rule cannot crash the chat path.
	// Cost of a `defer recover()` with no panic is ~5 ns on modern Go.
	defer func() {
		if rec := recover(); rec != nil {
			rulePanics.WithLabelValues(r.Name).Inc()
			log.Error().
				Interface("panic", rec).
				Str("rule", r.Name).
				Str("provider", prov.String()).
				Msg("normalizer rule panicked")
		}
	}()
	r.Apply(req)
	observeApply(r.Name, prov)
}
