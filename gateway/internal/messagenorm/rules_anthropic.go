package messagenorm

// Anthropic quirks:
//   - `system` lives at the TOP LEVEL of the request, not as a message
//     with role=system. Embedded system messages are silently dropped.
//   - `max_tokens` is REQUIRED. The API rejects requests without it.
//   - Tool result content must be a string OR a content-blocks array;
//     null/object is rejected.
//   - User messages must NOT carry `name`.
//   - cache_control is per-block on content arrays; we don't synthesise
//     it (caller's choice) but we strip invalid placements.
//   - The first non-system message must be `user`. Some clients start
//     with assistant; we silently prepend a placeholder user msg.

func init() {
	registry.setProviderRules(ProviderAnthropic, []Rule{
		ruleAnthropicDefaultMaxTokens,
		ruleAnthropicStripUserName,
		ruleAnthropicNormaliseToolResultContent,
		ruleAnthropicEnsureFirstMessageUser,
		ruleAnthropicStripOpenAIOnlyParams,
	})
}

// anthropicOpenAIOnlyParams lists top-level request fields that come
// from OpenAI's API and Anthropic actively REJECTS with 400
// "Extra inputs are not permitted":
//
//   - stream_options       : OpenAI-only stream usage opt-in
//   - parallel_tool_calls  : OpenAI-only; Anthropic parallels implicitly
//   - presence_penalty / frequency_penalty / n / seed / logprobs / top_logprobs
//     : OpenAI sampling knobs Anthropic doesn't support
//   - response_format      : OpenAI structured output ; Anthropic uses
//     its own tool-use pattern instead
//   - service_tier         : OpenAI scaled-tier opt-in
//
// We strip silently — caller's choice was an OpenAI request shape;
// surfacing a 400 would be hostile when we can normalise transparently.
var anthropicOpenAIOnlyParams = []string{
	"stream_options",
	"parallel_tool_calls",
	"presence_penalty",
	"frequency_penalty",
	"n",
	"seed",
	"logprobs",
	"top_logprobs",
	"response_format",
	"service_tier",
}

var ruleAnthropicStripOpenAIOnlyParams = Rule{
	Name: "anthropic_strip_openai_only_params",
	Applies: func(req *Request) bool {
		if req.Params == nil {
			return false
		}
		for _, k := range anthropicOpenAIOnlyParams {
			if _, ok := req.Params[k]; ok {
				return true
			}
		}
		return false
	},
	Apply: func(req *Request) {
		if req.Params == nil {
			return
		}
		for _, k := range anthropicOpenAIOnlyParams {
			delete(req.Params, k)
		}
	},
}

// ruleAnthropicDefaultMaxTokens sets max_tokens=4096 when absent.
// Anthropic's API REQUIRES the field; without it returns 400. The
// daemon usually sets a higher cap (8K-16K); this is a defensive
// floor for clients that omit it entirely.
var ruleAnthropicDefaultMaxTokens = Rule{
	Name: "anthropic_default_max_tokens",
	Applies: func(req *Request) bool {
		if req.Params == nil {
			return true
		}
		_, hasMax := req.Params["max_tokens"]
		return !hasMax
	},
	Apply: func(req *Request) {
		if req.Params == nil {
			req.Params = make(map[string]any, 1)
		}
		req.Params["max_tokens"] = 4096
	},
}

// ruleAnthropicStripUserName removes `name` from non-tool messages.
// OpenAI permits `name` on user/assistant; Anthropic rejects it.
var ruleAnthropicStripUserName = Rule{
	Name: "anthropic_strip_user_name",
	Applies: func(req *Request) bool {
		for i := range req.Messages {
			r := req.Messages[i].Role
			if (r == "user" || r == "assistant") && req.Messages[i].Name != "" {
				return true
			}
		}
		return false
	},
	Apply: func(req *Request) {
		for i := range req.Messages {
			r := req.Messages[i].Role
			if r == "user" || r == "assistant" {
				req.Messages[i].Name = ""
			}
		}
	},
}

// ruleAnthropicNormaliseToolResultContent ensures tool-result messages
// carry a string content (Anthropic accepts string or content-blocks
// array; nil/object is rejected).
var ruleAnthropicNormaliseToolResultContent = Rule{
	Name: "anthropic_normalise_tool_result_content",
	Applies: func(req *Request) bool {
		for i := range req.Messages {
			if req.Messages[i].Role != "tool" {
				continue
			}
			switch req.Messages[i].Content.(type) {
			case string:
				continue
			case []any, []map[string]any:
				continue
			default:
				return true
			}
		}
		return false
	},
	Apply: func(req *Request) {
		for i := range req.Messages {
			if req.Messages[i].Role != "tool" {
				continue
			}
			switch req.Messages[i].Content.(type) {
			case string, []any, []map[string]any:
				continue
			default:
				req.Messages[i].Content = ""
			}
		}
	},
}

// ruleAnthropicEnsureFirstMessageUser prepends a one-token user
// placeholder if the first non-system message is an assistant
// message. Anthropic rejects conversations starting with assistant.
// Rare in practice (the daemon always starts with a user query) but
// possible in agent chains that resume from a saved snapshot.
var ruleAnthropicEnsureFirstMessageUser = Rule{
	Name: "anthropic_ensure_first_message_user",
	Applies: func(req *Request) bool {
		i := afterSystem(req.Messages)
		return i < len(req.Messages) && req.Messages[i].Role == "assistant"
	},
	Apply: func(req *Request) {
		i := afterSystem(req.Messages)
		out := make([]Message, 0, len(req.Messages)+1)
		out = append(out, req.Messages[:i]...)
		out = append(out, Message{Role: "user", Content: "."})
		req.Messages = append(out, req.Messages[i:]...)
	},
}

// afterSystem is the index of the first message that is not a leading system message.
func afterSystem(msgs []Message) int {
	i := 0
	for i < len(msgs) && msgs[i].Role == "system" {
		i++
	}
	return i
}

// joinNonEmpty concatenates non-empty strings with sep. Avoids the
// strings.Join behaviour of leaving stray separators on edge cases.
func joinNonEmpty(parts []string, sep string) string {
	out := ""
	for _, p := range parts {
		if p == "" {
			continue
		}
		if out == "" {
			out = p
		} else {
			out = out + sep + p
		}
	}
	return out
}
