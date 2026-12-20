package messagenorm

// OpenAI-family quirks:
//   - Standard chat completion accepts most fields liberally.
//   - The o1/o3 reasoning family is incompatible with several params:
//       - max_tokens         → must be max_completion_tokens
//       - temperature        → only 1.0 supported (drop or set to 1)
//       - top_p              → only 1.0 supported
//       - parallel_tool_calls → unsupported, must be removed
//       - tools              → first o1/o1-mini versions had no tools;
//                              o3-mini supports them; we leave tools
//                              in by default and let the upstream
//                              reject if the specific model is too old.
//       - stream             → o1-mini/o1 early versions did not
//                              support streaming; current versions do.
//   - The o1 family ALSO rejects system messages entirely — we
//     re-fold them into the first user message as a prefix.

func init() {
	// Mainline OpenAI: minimal set, just safety nets.
	registry.setProviderRules(ProviderOpenAI, []Rule{
		ruleOpenAIStripVendorExtras,
	})
	// o1/o3 family: stricter param contract.
	registry.setProviderRules(ProviderOpenAIO1, []Rule{
		ruleOpenAIRenameMaxTokens,
		ruleOpenAIStripBlockedParams,
		ruleOpenAIFoldSystemIntoUser,
		ruleOpenAIStripVendorExtras,
	})
}

// ruleOpenAIStripVendorExtras removes provider-vendor fields that
// other backends inject (DeepSeek's reasoning_content, Anthropic's
// thinking, etc.). OpenAI's API ignores most extras but a
// strict update could one day reject them; staying defensive is cheap.
//
// NOTE on cache_control: we DO send cache_control to all providers
// universally (send-to-all policy — no per-provider selection). The
// OpenAI API ignores unknown fields per their documented stance, so
// leaving it through is harmless TODAY. If OpenAI ever tightens, we
// re-add via the runtime quirks DB (gateway_provider_quirks, Phase 5)
// — hot-patchable in <100 ms without a binary redeploy.
var openAIVendorExtraKeys = []string{
	"reasoning_content", // DeepSeek
	"thinking",          // Various
	// "cache_control" — intentionally NOT stripped (send-to-all policy).
}

var ruleOpenAIStripVendorExtras = Rule{
	Name: "openai_strip_vendor_extras",
	Applies: func(req *Request) bool {
		for i := range req.Messages {
			if hasAnyKey(req.Messages[i].Content, openAIVendorExtraKeys) {
				return true
			}
		}
		return false
	},
	Apply: func(req *Request) {
		for i := range req.Messages {
			stripAnyKey(&req.Messages[i].Content, openAIVendorExtraKeys)
		}
	},
}

// ruleOpenAIRenameMaxTokens converts max_tokens → max_completion_tokens.
// o1/o3 family requires the new field name and rejects the old.
var ruleOpenAIRenameMaxTokens = Rule{
	Name: "openai_rename_max_tokens",
	Applies: func(req *Request) bool {
		if req.Params == nil {
			return false
		}
		_, hasOld := req.Params["max_tokens"]
		return hasOld
	},
	Apply: func(req *Request) {
		if v, ok := req.Params["max_tokens"]; ok {
			if _, alreadySet := req.Params["max_completion_tokens"]; !alreadySet {
				req.Params["max_completion_tokens"] = v
			}
			delete(req.Params, "max_tokens")
		}
	},
}

// ruleOpenAIStripBlockedParams removes params that o1/o3 actively
// reject. temperature/top_p/parallel_tool_calls/seed all fail with
// 400 on these models.
var o1BlockedParams = []string{
	"temperature",
	"top_p",
	"presence_penalty",
	"frequency_penalty",
	"parallel_tool_calls",
	"logprobs",
	"top_logprobs",
}

var ruleOpenAIStripBlockedParams = Rule{
	Name: "openai_o1_strip_blocked_params",
	Applies: func(req *Request) bool {
		if req.Params == nil {
			return false
		}
		for _, k := range o1BlockedParams {
			if _, ok := req.Params[k]; ok {
				return true
			}
		}
		return false
	},
	Apply: func(req *Request) {
		for _, k := range o1BlockedParams {
			delete(req.Params, k)
		}
	},
}

// ruleOpenAIFoldSystemIntoUser folds every system message into the
// FIRST user message as a "System:\n...\n\n" prefix. o1 family
// rejects role=system. We preserve semantics by injecting the system
// content into the first user turn so the model still sees it.
//
// If there's no user message (rare: system-only conversation), we
// convert the system message itself to a user message.
var ruleOpenAIFoldSystemIntoUser = Rule{
	Name: "openai_o1_fold_system_into_user",
	Applies: func(req *Request) bool {
		for i := range req.Messages {
			if req.Messages[i].Role == "system" {
				return true
			}
		}
		return false
	},
	Apply: func(req *Request) {
		var sysParts []string
		out := req.Messages[:0]
		for i := range req.Messages {
			if req.Messages[i].Role == "system" {
				if s := contentText(req.Messages[i].Content); s != "" {
					sysParts = append(sysParts, s)
				}
				continue
			}
			out = append(out, req.Messages[i])
		}
		req.Messages = out
		if len(sysParts) == 0 {
			return
		}
		prefix := "System:\n" + joinNonEmpty(sysParts, "\n\n") + "\n\n"
		// Find the first user message; prepend the system prefix.
		for i := range req.Messages {
			if req.Messages[i].Role == "user" {
				req.Messages[i].Content = prefixContent(prefix, req.Messages[i].Content)
				return
			}
		}
		// No user message: prepend a synthetic one carrying the system.
		req.Messages = append([]Message{{Role: "user", Content: prefix}}, req.Messages...)
	},
}

// hasAnyKey checks whether a message content (which may be a string,
// nil, or []map[string]any block list) contains any of the given keys
// in any block. Used by vendor-extra cleanup to skip work in the
// common case.
func hasAnyKey(content any, keys []string) bool {
	blocks, ok := content.([]any)
	if !ok {
		return false
	}
	for _, blk := range blocks {
		m, ok := blk.(map[string]any)
		if !ok {
			continue
		}
		for _, k := range keys {
			if _, present := m[k]; present {
				return true
			}
		}
	}
	return false
}

// stripAnyKey removes the given keys from every block map in a
// content-block list. No-op if content isn't a block list.
func stripAnyKey(content *any, keys []string) {
	blocks, ok := (*content).([]any)
	if !ok {
		return
	}
	for _, blk := range blocks {
		m, ok := blk.(map[string]any)
		if !ok {
			continue
		}
		for _, k := range keys {
			delete(m, k)
		}
	}
}
