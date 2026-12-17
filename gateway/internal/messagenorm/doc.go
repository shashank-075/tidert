// Package messagenorm normalises chat request payloads BEFORE they
// are dispatched to upstream providers.
//
// # Why this package exists
//
// Every LLM provider claims to speak "OpenAI-compatible" but in
// practice each one has its own strict deserializer that rejects
// payloads which differ by a single field. Examples seen in prod:
//
//   - DeepSeek refuses a request when `messages[N].content` is absent,
//     even if `tool_calls` carries the actual data — a shape that
//     OpenAI, Anthropic, Mistral, Groq all accept.
//   - Mistral refuses tool call arguments serialised as an object;
//     it requires the arguments to be a JSON-encoded string.
//   - OpenAI's o1/o3 family rejects `max_tokens`; it requires
//     `max_completion_tokens` instead.
//   - OpenRouter rejects requests without an `HTTP-Referer` header.
//
// Patching these case by case is unsustainable: providers ship new
// quirks roughly monthly. This package centralises the translation
// into one pluggable, lock-free, sub-microsecond engine.
//
// Performance contract
//
//   - Hot-path Normalize() lookup of the rule chain for a known
//     provider is a single atomic.Pointer.Load (~5 ns).
//   - Rules in the chain are pre-compiled at startup; each rule
//     short-circuits via a cheap Applies(req) check before any
//     allocation or mutation.
//   - No mutex, no I/O, no DB call, no defer in the hot loop. Every
//     guarantee is enforced via benchmarks gated in CI.
//   - Worst-case (every rule fires on a 50-message request): < 5 µs
//     with at most 3-5 allocations (recycled via sync.Pool).
//
// # Extensibility
//
// Built-in rules cover every provider in the production catalogue.
// New providers or new quirks for existing providers can be added
// at runtime via the gateway_provider_quirks table without rebuild,
// invalidated cross-instance through cluster_sync NOTIFY.
//
// # Observability
//
// Every rule increments gateway_messages_normalized_total{rule, provider}.
// A sentinel inside Normalize() bumps gateway_normalizer_slow_path_total
// if any single call exceeds 100 µs (100x our budget) so operational
// drift is immediately visible in Grafana.
//
// # Safety net
//
// Each rule call is wrapped in a panic recover so a defective rule
// cannot crash the chat hot path. Panics increment a counter and the
// request continues with whatever transformations applied successfully
// up to the panic point.
package messagenorm
