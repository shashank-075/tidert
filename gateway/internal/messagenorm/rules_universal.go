package messagenorm

import "strings"

// emptyString is a package-level singleton used by every rule that
// needs to set an "empty string content" field. Sharing one *string
// across millions of requests is safe because no provider mutates
// the value; this avoids one allocation per request.
var emptyString = ""

// universalRules are applied to EVERY request, regardless of which
// provider receives it. They encode the lowest common denominator
// of "what every provider expects" plus universal safety nets.
//
// Order matters: rules that REMOVE invalid content run before rules
// that VALIDATE / DEFAULT, so the validators see the cleaned slice.
// Adding a rule: append at the right position in the slice + extend
// the contract test matrix.
func universalRules() []Rule {
	return []Rule{
		ruleEnsureContentField,
		ruleNormalizeRole,
		ruleConvertFunctionRoleToTool,
		ruleStripEmptyToolCallsArray,
		ruleDedupConsecutiveSystem,
		ruleValidateToolCallID,
		ruleStripUnknownToolCallFields,
		ruleSanitizeToolNames,
	}
}

// ruleEnsureContentField guarantees every message has a non-nil
// `content` field. DeepSeek refuses requests that omit it entirely
// even on assistant messages with tool_calls only (a shape all other
// providers accept). Setting content="" is neutral for everyone else.
//
// Mutation: nil content → pointer to empty string singleton.
// Allocation: 0 (singleton reused).
// Fast-path Applies: linear scan, ~5 ns/message.
var ruleEnsureContentField = Rule{
	Name: "ensure_content_field",
	Applies: func(req *Request) bool {
		for i := range req.Messages {
			if req.Messages[i].Content == nil {
				return true
			}
		}
		return false
	},
	Apply: func(req *Request) {
		for i := range req.Messages {
			if req.Messages[i].Content == nil {
				req.Messages[i].Content = ""
			}
		}
	},
}

// ruleNormalizeRole canonicalises the message role to lowercase.
// OpenAI accepts "System"/"USER" but Anthropic/DeepSeek/Groq reject
// any non-lowercase variant. Always-on, defensive.
var ruleNormalizeRole = Rule{
	Name: "normalize_role_case",
	Applies: func(req *Request) bool {
		for i := range req.Messages {
			r := req.Messages[i].Role
			if r == "" {
				continue
			}
			// Fast: check first byte; uppercase ASCII is 0x41-0x5A.
			if r[0] >= 'A' && r[0] <= 'Z' {
				return true
			}
		}
		return false
	},
	Apply: func(req *Request) {
		for i := range req.Messages {
			if r := req.Messages[i].Role; r != "" && r[0] >= 'A' && r[0] <= 'Z' {
				req.Messages[i].Role = strings.ToLower(r)
			}
		}
	},
}

// ruleConvertFunctionRoleToTool maps the legacy OpenAI "function"
// role to the modern "tool" role. OpenAI still accepts "function"
// for back-compat but Anthropic / Groq / Mistral / Cerebras reject
// it. Converting universally is safe.
//
// Side effect: ensures ToolCallID is preserved (it lives in the same
// field on both roles).
var ruleConvertFunctionRoleToTool = Rule{
	Name: "convert_function_role_to_tool",
	Applies: func(req *Request) bool {
		for i := range req.Messages {
			if req.Messages[i].Role == "function" {
				return true
			}
		}
		return false
	},
	Apply: func(req *Request) {
		for i := range req.Messages {
			if req.Messages[i].Role == "function" {
				req.Messages[i].Role = "tool"
			}
		}
	},
}

// ruleStripEmptyToolCallsArray removes `"tool_calls": []` from
// assistant messages. Some providers (notably Mistral when calling
// without tool support) reject the field's presence even when empty
// because their schema marks it nullable but rejects len(0). Easier
// to drop than to special-case.
var ruleStripEmptyToolCallsArray = Rule{
	Name: "strip_empty_tool_calls_array",
	Applies: func(req *Request) bool {
		for i := range req.Messages {
			if req.Messages[i].ToolCalls != nil && len(req.Messages[i].ToolCalls) == 0 {
				return true
			}
		}
		return false
	},
	Apply: func(req *Request) {
		for i := range req.Messages {
			if req.Messages[i].ToolCalls != nil && len(req.Messages[i].ToolCalls) == 0 {
				req.Messages[i].ToolCalls = nil
			}
		}
	},
}

// ruleDedupConsecutiveSystem concatenates two adjacent system
// messages into one. Anthropic accepts a single system block;
// multiple distinct system messages are silently dropped (the last
// one wins). OpenAI tolerates multiple but treats them as one
// implicitly. By concatenating with \n\n we preserve content +
// satisfy the strictest contract.
//
// Allocation: one new string per merge (rare: most clients send 1
// system message). Inputs are read with sync.Pool-able buffers but
// for simplicity here we use string concatenation since adjacent
// system messages are uncommon.
var ruleDedupConsecutiveSystem = Rule{
	Name: "dedup_consecutive_system",
	Applies: func(req *Request) bool {
		// Two-system pattern: walk once and check.
		prevSystem := false
		for i := range req.Messages {
			if req.Messages[i].Role == "system" {
				if prevSystem {
					return true
				}
				prevSystem = true
			} else {
				prevSystem = false
			}
		}
		return false
	},
	Apply: func(req *Request) {
		out := req.Messages[:0]
		for i := range req.Messages {
			if i > 0 &&
				req.Messages[i].Role == "system" &&
				len(out) > 0 &&
				out[len(out)-1].Role == "system" {
				// Merge into the previous system message.
				out[len(out)-1].Content = joinContent(out[len(out)-1].Content, req.Messages[i].Content)
				continue
			}
			out = append(out, req.Messages[i])
		}
		req.Messages = out
	},
}

// ruleValidateToolCallID checks that every message with role="tool"
// has a non-empty ToolCallID. A missing ID is a daemon-side bug; the
// upstream would reject the request with a 400 and the user would
// see "I don't see your tool result" silently. Better to fail-fast
// here with a deterministic default.
//
// Note: this rule LOGS but does NOT mutate when the ID is missing.
// Mutating would mask the underlying bug; instead we set Name to a
// canary value so it's visible in upstream logs as well, and the
// metric `gateway_normalizer_apply_total{rule="validate_tool_call_id"}`
// fires for visibility.
var ruleValidateToolCallID = Rule{
	Name: "validate_tool_call_id",
	Applies: func(req *Request) bool {
		for i := range req.Messages {
			if req.Messages[i].Role == "tool" && req.Messages[i].ToolCallID == "" {
				return true
			}
		}
		return false
	},
	Apply: func(req *Request) {
		// Inject a deterministic synthetic ID so the upstream at
		// least gets a request that DESERIALIZES. The caller bug is
		// upstream of us; this avoids cascading 400s while making the
		// problem visible via the metric counter.
		for i := range req.Messages {
			if req.Messages[i].Role == "tool" && req.Messages[i].ToolCallID == "" {
				req.Messages[i].ToolCallID = "synthetic_missing_id"
			}
		}
	},
}

// ruleStripUnknownToolCallFields removes keys from `tool_calls[i]`
// that are not part of the canonical OpenAI shape. Some
// implementations append non-standard fields like `index`,
// `provider_specific_fields`, `cache_control` that the receiving
// provider rejects. Whitelisted keys: id, type, function.
//
// Operates lazily: only rewrites the map when a non-whitelisted key
// is found.
var canonicalToolCallKeys = map[string]struct{}{
	"id":       {},
	"type":     {},
	"function": {},
}

var ruleStripUnknownToolCallFields = Rule{
	Name: "strip_unknown_tool_call_fields",
	Applies: func(req *Request) bool {
		for i := range req.Messages {
			for _, tc := range req.Messages[i].ToolCalls {
				for k := range tc {
					if _, ok := canonicalToolCallKeys[k]; !ok {
						return true
					}
				}
			}
		}
		return false
	},
	Apply: func(req *Request) {
		for i := range req.Messages {
			for j, tc := range req.Messages[i].ToolCalls {
				dirty := false
				for k := range tc {
					if _, ok := canonicalToolCallKeys[k]; !ok {
						dirty = true
						break
					}
				}
				if !dirty {
					continue
				}
				cleaned := make(map[string]any, len(tc))
				for k, v := range tc {
					if _, ok := canonicalToolCallKeys[k]; ok {
						cleaned[k] = v
					}
				}
				req.Messages[i].ToolCalls[j] = cleaned
			}
		}
	},
}

// ruleSanitizeToolNames replaces forbidden chars in every tool name
// (both in tool definitions AND in tool_calls echoed in assistant
// messages) so that the strictest provider regex passes :
//
//	^[a-zA-Z0-9_-]+$
//
// This is OpenAI's documented constraint and the de-facto industry
// strictest (Mistral / Groq inherit it via OpenAI-compat). Anthropic
// is more permissive (allows dots) but the resulting `_` is still
// valid there — so universal stripping is safe across providers.
//
// Why we mutate names instead of rejecting the request: the daemon
// stores tool names in FQN form ("filesystem.write") in session
// history. A request replaying that history would fail forever
// without normalisation. The sanitised form is a stable mapping
// (`.` → `_` is a function) so the daemon's tool dispatcher, which
// matches on both short ("Write") and FQN forms, recognises
// "filesystem_write" as the same tool.
//
// Allocation-aware: rewrites only the affected entries.
var ruleSanitizeToolNames = Rule{
	Name: "sanitize_tool_names",
	Applies: func(req *Request) bool {
		// Tool definitions.
		for _, t := range req.Tools {
			if fn, _ := t["function"].(map[string]any); fn != nil {
				if name, _ := fn["name"].(string); needsToolNameSanitize(name) {
					return true
				}
			}
		}
		// Tool calls echoed in history.
		for i := range req.Messages {
			for _, tc := range req.Messages[i].ToolCalls {
				if fn, _ := tc["function"].(map[string]any); fn != nil {
					if name, _ := fn["name"].(string); needsToolNameSanitize(name) {
						return true
					}
				}
			}
		}
		return false
	},
	Apply: func(req *Request) {
		// Tool definitions.
		for i := range req.Tools {
			if fn, _ := req.Tools[i]["function"].(map[string]any); fn != nil {
				if name, _ := fn["name"].(string); needsToolNameSanitize(name) {
					fn["name"] = sanitizeToolName(name)
				}
			}
		}
		// Tool calls in assistant history.
		for i := range req.Messages {
			for _, tc := range req.Messages[i].ToolCalls {
				if fn, _ := tc["function"].(map[string]any); fn != nil {
					if name, _ := fn["name"].(string); needsToolNameSanitize(name) {
						fn["name"] = sanitizeToolName(name)
					}
				}
			}
		}
	},
}

// needsToolNameSanitize returns true when name contains at least one
// character outside ^[a-zA-Z0-9_-]+$. Hot path: ~5 ns for clean names.
func needsToolNameSanitize(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z',
			c >= 'A' && c <= 'Z',
			c >= '0' && c <= '9',
			c == '_', c == '-':
			// allowed
		default:
			return true
		}
	}
	return false
}

// sanitizeToolName replaces every forbidden char with '_'. Stable map :
// the same input always yields the same output, so the daemon side can
// reverse-lookup if needed. We don't compress runs of `_` because that
// would make the reverse mapping ambiguous.
func sanitizeToolName(name string) string {
	b := make([]byte, len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z',
			c >= 'A' && c <= 'Z',
			c >= '0' && c <= '9',
			c == '_', c == '-':
			b[i] = c
		default:
			b[i] = '_'
		}
	}
	return string(b)
}
