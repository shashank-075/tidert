package messagenorm

// Message is the in-package representation of a single chat message.
// Mirrors the OpenAI on-the-wire shape (the lowest common denominator
// every provider accepts) so rules can mutate without going through
// a typed-struct conversion dance.
//
// Content is `any` because the spec admits string, []ContentBlock,
// or nil. Rules that need to operate on text content type-assert at
// the call site.
type Message struct {
	Role       string
	Content    any              // string | []map[string]any | nil
	Name       string           // function-call legacy
	ToolCallID string           // tool role: must reference a prior call
	ToolCalls  []map[string]any // assistant role: outbound tool calls
}

// Request is the in-package representation of a chat completion
// request. Rules can read + mutate Messages, Tools, Params, Headers
// in place.
//
// Params is a free-form map of OpenAI-style top-level fields
// (max_tokens, temperature, top_p, response_format, stream_options,
// parallel_tool_calls, etc.). Rules that target a specific provider's
// param shape walk this map. Bifrost / the dispatcher reads back from
// it on the way out.
//
// Headers is for HTTP-level normalisation (OpenRouter requires
// HTTP-Referer; some providers want X-Title). Rules may append; the
// dispatcher merges them into the outgoing request before send.
type Request struct {
	Model    string
	Messages []Message
	Tools    []map[string]any
	Params   map[string]any
	Headers  map[string]string

	// providerID is set by Normalize() before the rule chain runs so
	// each rule can read it without re-parsing the slug.
	providerID ProviderID
}
