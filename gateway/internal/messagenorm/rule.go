package messagenorm

// Rule is the fundamental normalisation primitive.
//
// Each rule is a (predicate, mutator) pair. The engine evaluates the
// predicate first; only when it returns true does the mutator run.
// This two-step pattern lets us short-circuit nearly every rule in
// the no-op case (the request is already valid) in 5-20 ns instead
// of paying for the full transformation logic.
//
// Apply MUST be idempotent: running it twice on the same request must
// be a no-op (or yield the same result). This is what lets us safely
// chain multiple rules without ordering bugs.
//
// Apply MUST NOT panic on well-formed input. The engine wraps every
// call in a recover() as a defence-in-depth (a buggy custom rule
// loaded from gateway_provider_quirks could otherwise crash the
// chat hot path), but rules MUST treat panics as bugs and the
// monitoring metric `gateway_normalizer_rule_panics_total` will fire.
type Rule struct {
	// Name is a stable, machine-readable identifier used in metrics
	// and logs. Format: lowercase snake_case (e.g. "ensure_content_field",
	// "anthropic_default_max_tokens"). NEVER change a name once shipped;
	// dashboards key off it.
	Name string

	// Applies returns true if the mutator should run on this request.
	// MUST be cheap (< 50 ns target). MUST NOT mutate `req` — the
	// engine treats it as a pure read.
	Applies func(req *Request) bool

	// Apply mutates the request in place. Only invoked when Applies
	// returned true on the same request snapshot.
	Apply func(req *Request)
}

// ModelMatcher is a fast model-name matcher. Used for rules that fire
// only on specific model families (o1, o3, deepseek-reasoner,
// claude-*-thinking, etc.). Hand-coded matchers avoid regex overhead;
// a typical Matcher runs in 5-15 ns vs. ~100-300 ns for a regex.
type ModelMatcher func(model string) bool

// ModelRule wraps a Rule with a model-name predicate. The engine
// evaluates the matcher first, then the Rule's own Applies.
type ModelRule struct {
	Matcher ModelMatcher
	Rule    Rule
}
