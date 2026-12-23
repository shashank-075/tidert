package routes

import (
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"
)

// adapterMapPool recycles the top-level map and choice/usage submaps
// that bifrostToLiteLLM builds for every non-streaming response. The
// JSON encoder serialises out of these maps and the harness can hand
// them back as soon as encoding finishes — see handleUnary which calls
// releaseLiteLLMResponse(out) right after json.Encode.
//
// Net effect under steady-state load: ~4 fewer heap allocs per
// completion (the response map + choices slice + usage map +
// inner-detail maps). On 5K req/s that's 20K allocs/s avoided, a
// measurable GC win.
var adapterMapPool = sync.Pool{
	New: func() any { return make(map[string]any, 8) },
}

func newAdapterMap() map[string]any { return adapterMapPool.Get().(map[string]any) }

func releaseAdapterMap(m map[string]any) {
	for k := range m {
		delete(m, k)
	}
	adapterMapPool.Put(m)
}

// releaseLiteLLMResponse recursively returns the maps inside a
// bifrostToLiteLLM result to the pool. Called by the handler AFTER the
// JSON has been written so we never mutate live data.
func releaseLiteLLMResponse(out map[string]any) {
	if out == nil {
		return
	}
	if choices, ok := out["choices"].([]map[string]any); ok {
		for _, ch := range choices {
			if msg, ok := ch["message"].(map[string]any); ok {
				if psf, ok := msg["provider_specific_fields"].(map[string]any); ok {
					releaseAdapterMap(psf)
				}
				releaseAdapterMap(msg)
			}
			releaseAdapterMap(ch)
		}
	}
	if usage, ok := out["usage"].(map[string]any); ok {
		if d, ok := usage["completion_tokens_details"].(map[string]any); ok {
			releaseAdapterMap(d)
		}
		if d, ok := usage["prompt_tokens_details"].(map[string]any); ok {
			if cc, ok := d["cache_creation_token_details"].(map[string]any); ok {
				releaseAdapterMap(cc)
			}
			releaseAdapterMap(d)
		}
		releaseAdapterMap(usage)
	}
	releaseAdapterMap(out)
}

func bifrostToLiteLLM(bf *schemas.BifrostChatResponse) map[string]any {
	if bf == nil {
		return nil
	}
	id := responseID(bf.ID)

	choices := make([]map[string]any, 0, len(bf.Choices))
	for _, ch := range bf.Choices {
		choice := newAdapterMap()
		choice["finish_reason"] = ch.FinishReason
		choice["index"] = ch.Index

		psf := newAdapterMap()
		psf["citations"] = nil
		psf["thinking_blocks"] = nil

		msg := newAdapterMap()
		msg["content"] = nil
		msg["role"] = "assistant"
		msg["tool_calls"] = nil
		msg["function_call"] = nil
		msg["reasoning_content"] = nil
		msg["provider_specific_fields"] = psf
		if ch.ChatNonStreamResponseChoice != nil && ch.ChatNonStreamResponseChoice.Message != nil {
			m := ch.ChatNonStreamResponseChoice.Message
			if m.Role != "" {
				msg["role"] = string(m.Role)
			}
			if m.Content != nil {
				if m.Content.ContentStr != nil {
					msg["content"] = *m.Content.ContentStr
				} else if m.Content.ContentBlocks != nil {
					msg["content"] = m.Content.ContentBlocks
				}
			}
			if m.ChatAssistantMessage != nil {
				if len(m.ChatAssistantMessage.ToolCalls) > 0 {
					msg["tool_calls"] = m.ChatAssistantMessage.ToolCalls
				}
				if len(m.ChatAssistantMessage.Images) > 0 {
					msg["images"] = m.ChatAssistantMessage.Images
				}
				if m.ChatAssistantMessage.Reasoning != nil {
					// Surface reasoning in BOTH the standard reasoning_content
					// field (what DeepSeek emits and every OpenAI-compatible
					// client — including our daemon — reads) and the legacy
					// thinking_blocks PSF (litellm/anthropic-shaped clients).
					msg["reasoning_content"] = *m.ChatAssistantMessage.Reasoning
					psf := msg["provider_specific_fields"].(map[string]any)
					psf["thinking_blocks"] = *m.ChatAssistantMessage.Reasoning
				}
			}
		} else if ch.ChatStreamResponseChoice != nil && ch.ChatStreamResponseChoice.Delta != nil {
			d := ch.ChatStreamResponseChoice.Delta
			if d.Content != nil {
				msg["content"] = *d.Content
			}
			if d.Role != nil {
				msg["role"] = string(*d.Role)
			}
		}
		choice["message"] = msg
		// XML tool-call normalisation: MiMo / Qwen-derived / GLM-coding
		// / opencode-zen emit `<tool_call>{...}</tool_call>` in content.
		// Lift them into structured tool_calls so OpenAI-compatible
		// clients see them.
		normalizeXMLToolCalls(choice, msg)
		choices = append(choices, choice)
	}

	usage := newAdapterMap()
	usage["completion_tokens"] = 0
	usage["prompt_tokens"] = 0
	usage["total_tokens"] = 0
	compDetails := newAdapterMap()
	compDetails["reasoning_tokens"] = 0
	compDetails["text_tokens"] = 0
	usage["completion_tokens_details"] = compDetails
	cacheCreationDetails := newAdapterMap()
	cacheCreationDetails["ephemeral_5m_input_tokens"] = 0
	cacheCreationDetails["ephemeral_1h_input_tokens"] = 0
	promptDetails := newAdapterMap()
	promptDetails["audio_tokens"] = nil
	promptDetails["cached_tokens"] = 0
	promptDetails["text_tokens"] = 0
	promptDetails["image_tokens"] = nil
	promptDetails["video_tokens"] = nil
	promptDetails["cache_creation_tokens"] = 0
	promptDetails["cache_creation_token_details"] = cacheCreationDetails
	usage["prompt_tokens_details"] = promptDetails
	usage["cache_creation_input_tokens"] = 0
	usage["cache_read_input_tokens"] = 0
	usage["inference_geo"] = "not_available"
	usage["speed"] = nil
	if bf.Usage != nil {
		u := bf.Usage
		usage["completion_tokens"] = u.CompletionTokens
		usage["prompt_tokens"] = u.PromptTokens
		usage["total_tokens"] = u.PromptTokens + u.CompletionTokens
		compDetails["text_tokens"] = u.CompletionTokens
		promptDetails["text_tokens"] = u.PromptTokens
		if u.PromptTokensDetails != nil {
			promptDetails["cached_tokens"] = u.PromptTokensDetails.CachedReadTokens
			usage["cache_read_input_tokens"] = u.PromptTokensDetails.CachedReadTokens
			promptDetails["cache_creation_tokens"] = u.PromptTokensDetails.CachedWriteTokens
			usage["cache_creation_input_tokens"] = u.PromptTokensDetails.CachedWriteTokens
			if u.PromptTokensDetails.CachedWriteTokenDetails != nil {
				cacheCreationDetails["ephemeral_5m_input_tokens"] = u.PromptTokensDetails.CachedWriteTokenDetails.CachedWriteTokens5m
				cacheCreationDetails["ephemeral_1h_input_tokens"] = u.PromptTokensDetails.CachedWriteTokenDetails.CachedWriteTokens1h
			}
		}
		// Preserve completion_tokens_details: reasoning_tokens (o1/o3/DeepSeek-R1),
		// audio_tokens, accepted/rejected predictions. Without these, billing and
		// analytics undercount thinking-model cost and the client never sees how
		// many tokens the model spent reasoning vs producing output.
		if u.CompletionTokensDetails != nil {
			compDetails["reasoning_tokens"] = u.CompletionTokensDetails.ReasoningTokens
			compDetails["text_tokens"] = u.CompletionTokensDetails.TextTokens
			compDetails["audio_tokens"] = u.CompletionTokensDetails.AudioTokens
			compDetails["accepted_prediction_tokens"] = u.CompletionTokensDetails.AcceptedPredictionTokens
			compDetails["rejected_prediction_tokens"] = u.CompletionTokensDetails.RejectedPredictionTokens
		}
	}

	model := bf.Model
	created := bf.Created
	if created == 0 {
		created = 0
	}
	out := newAdapterMap()
	out["id"] = id
	out["created"] = created
	out["model"] = model
	out["object"] = "chat.completion"
	// Surface upstream's system_fingerprint (OpenAI, Azure-OpenAI) so clients
	// can detect model-variant drift across requests. Falls to nil when the
	// upstream omits it (most providers).
	if bf.SystemFingerprint != "" {
		out["system_fingerprint"] = bf.SystemFingerprint
	} else {
		out["system_fingerprint"] = nil
	}
	out["choices"] = choices
	out["usage"] = usage
	return out
}

// streamResponseID is the one id every chunk of a streamed answer carries,
// as OpenAI does: the provider's own id when it is already an OpenAI chat
// id, prefixed otherwise, and a fresh one when the provider sent none.
func streamResponseID(chunk *schemas.BifrostStreamChunk) string {
	if chunk != nil && chunk.BifrostChatResponse != nil {
		return responseID(chunk.BifrostChatResponse.ID)
	}
	return responseID("")
}

// responseID is the id an answer carries: the provider's own chat id, the
// provider's id prefixed with chatcmpl- so it can still be traced to the
// provider's records, or a fresh one when the provider sent none.
func responseID(providerID string) string {
	switch {
	case strings.HasPrefix(providerID, "chatcmpl-"):
		return providerID
	case providerID != "":
		return "chatcmpl-" + providerID
	}
	return "chatcmpl-" + uuid.NewString()
}

func bifrostStreamChunkToLiteLLM(chunk *schemas.BifrostStreamChunk, id string) map[string]any {
	if chunk == nil || chunk.BifrostChatResponse == nil {
		return map[string]any{}
	}
	bf := chunk.BifrostChatResponse
	if id == "" {
		id = streamResponseID(chunk)
	}
	choices := make([]map[string]any, 0, len(bf.Choices))
	for _, ch := range bf.Choices {
		delta := map[string]any{
			"provider_specific_fields": nil,
			"content":                  nil,
			"reasoning_content":        nil,
			"role":                     nil,
			"function_call":            nil,
			"tool_calls":               nil,
			"audio":                    nil,
		}
		var finishReason any = nil
		if ch.FinishReason != nil {
			finishReason = *ch.FinishReason
		}
		if ch.ChatStreamResponseChoice != nil && ch.ChatStreamResponseChoice.Delta != nil {
			d := ch.ChatStreamResponseChoice.Delta
			if d.Content != nil {
				delta["content"] = *d.Content
			}
			if d.Role != nil {
				delta["role"] = string(*d.Role)
			}
			if d.Reasoning != nil {
				delta["reasoning_content"] = *d.Reasoning
			}
			if len(d.ToolCalls) > 0 {
				delta["tool_calls"] = d.ToolCalls
			}
			if len(d.Images) > 0 {
				delta["images"] = d.Images
			}
		}
		choices = append(choices, map[string]any{
			"index":         ch.Index,
			"delta":         delta,
			"finish_reason": finishReason,
			"logprobs":      nil,
		})
	}
	var fingerprint any = nil
	if bf.SystemFingerprint != "" {
		fingerprint = bf.SystemFingerprint
	}
	out := map[string]any{
		"id":                       id,
		"created":                  bf.Created,
		"model":                    bf.Model,
		"object":                   "chat.completion.chunk",
		"system_fingerprint":       fingerprint,
		"choices":                  choices,
		"provider_specific_fields": nil,
		"citations":                nil,
	}
	if bf.Usage != nil {
		u := bf.Usage
		usage := map[string]any{
			"completion_tokens": u.CompletionTokens,
			"prompt_tokens":     u.PromptTokens,
			"total_tokens":      u.PromptTokens + u.CompletionTokens,
		}
		// Preserve token-detail fields on streaming so reasoning_tokens
		// (o1/o3/DeepSeek-R1) and cached_tokens show up in the final
		// chunk's usage and can be billed accurately.
		if u.PromptTokensDetails != nil {
			usage["prompt_tokens_details"] = map[string]any{
				"cached_tokens":         u.PromptTokensDetails.CachedReadTokens,
				"cache_creation_tokens": u.PromptTokensDetails.CachedWriteTokens,
			}
			usage["cache_read_input_tokens"] = u.PromptTokensDetails.CachedReadTokens
			usage["cache_creation_input_tokens"] = u.PromptTokensDetails.CachedWriteTokens
		}
		if u.CompletionTokensDetails != nil {
			usage["completion_tokens_details"] = map[string]any{
				"reasoning_tokens":           u.CompletionTokensDetails.ReasoningTokens,
				"text_tokens":                u.CompletionTokensDetails.TextTokens,
				"audio_tokens":               u.CompletionTokensDetails.AudioTokens,
				"accepted_prediction_tokens": u.CompletionTokensDetails.AcceptedPredictionTokens,
				"rejected_prediction_tokens": u.CompletionTokensDetails.RejectedPredictionTokens,
			}
		}
		out["usage"] = usage
	}
	return out
}

type liteLLMStreamDelta struct {
	ProviderSpecificFields any                                    `json:"provider_specific_fields"`
	Content                *string                                `json:"content"`
	ReasoningContent       *string                                `json:"reasoning_content"`
	Role                   *string                                `json:"role"`
	FunctionCall           any                                    `json:"function_call"`
	ToolCalls              []schemas.ChatAssistantMessageToolCall `json:"tool_calls"`
	Audio                  any                                    `json:"audio"`
	Images                 []schemas.ChatAssistantMessageImage    `json:"images,omitempty"`
}

type liteLLMStreamChoice struct {
	Index        int                `json:"index"`
	Delta        liteLLMStreamDelta `json:"delta"`
	FinishReason *string            `json:"finish_reason"`
	LogProbs     any                `json:"logprobs"`
}

type liteLLMPromptTokensDetails struct {
	CachedTokens        int `json:"cached_tokens"`
	CacheCreationTokens int `json:"cache_creation_tokens"`
}

type liteLLMCompletionTokensDetails struct {
	ReasoningTokens          int `json:"reasoning_tokens"`
	TextTokens               int `json:"text_tokens"`
	AudioTokens              int `json:"audio_tokens"`
	AcceptedPredictionTokens int `json:"accepted_prediction_tokens"`
	RejectedPredictionTokens int `json:"rejected_prediction_tokens"`
}

type liteLLMStreamUsage struct {
	CompletionTokens        int                             `json:"completion_tokens"`
	PromptTokens            int                             `json:"prompt_tokens"`
	TotalTokens             int                             `json:"total_tokens"`
	PromptTokensDetails     *liteLLMPromptTokensDetails     `json:"prompt_tokens_details,omitempty"`
	CacheReadInputTokens    *int                            `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInput      *int                            `json:"cache_creation_input_tokens,omitempty"`
	CompletionTokensDetails *liteLLMCompletionTokensDetails `json:"completion_tokens_details,omitempty"`
}

type liteLLMStreamChunk struct {
	ID                     string                `json:"id"`
	Created                int                   `json:"created"`
	Model                  string                `json:"model"`
	Object                 string                `json:"object"`
	SystemFingerprint      *string               `json:"system_fingerprint"`
	Choices                []liteLLMStreamChoice `json:"choices"`
	ProviderSpecificFields any                   `json:"provider_specific_fields"`
	Citations              any                   `json:"citations"`
	Usage                  *liteLLMStreamUsage   `json:"usage,omitempty"`

	choiceBuf [1]liteLLMStreamChoice
	usageBuf  liteLLMStreamUsage
	ptdBuf    liteLLMPromptTokensDetails
	ctdBuf    liteLLMCompletionTokensDetails
}

func populateLiteLLMStreamChunk(out *liteLLMStreamChunk, chunk *schemas.BifrostStreamChunk, id string) {
	bf := chunk.BifrostChatResponse
	if id == "" {
		id = streamResponseID(chunk)
	}
	out.ID = id
	out.Created = bf.Created
	out.Model = bf.Model
	out.Object = "chat.completion.chunk"
	if bf.SystemFingerprint != "" {
		out.SystemFingerprint = &bf.SystemFingerprint
	}
	if len(bf.Choices) <= len(out.choiceBuf) {
		out.Choices = out.choiceBuf[:len(bf.Choices)]
	} else {
		out.Choices = make([]liteLLMStreamChoice, len(bf.Choices))
	}
	for i, ch := range bf.Choices {
		c := liteLLMStreamChoice{
			Index:        ch.Index,
			FinishReason: ch.FinishReason,
		}
		if ch.ChatStreamResponseChoice != nil && ch.ChatStreamResponseChoice.Delta != nil {
			d := ch.ChatStreamResponseChoice.Delta
			c.Delta.Content = d.Content
			c.Delta.Role = d.Role
			c.Delta.ReasoningContent = d.Reasoning
			c.Delta.Images = d.Images
			if len(d.ToolCalls) > 0 {
				c.Delta.ToolCalls = d.ToolCalls
			}
		}
		out.Choices[i] = c
	}
	if bf.Usage != nil {
		u := bf.Usage
		out.usageBuf = liteLLMStreamUsage{
			CompletionTokens: u.CompletionTokens,
			PromptTokens:     u.PromptTokens,
			TotalTokens:      u.PromptTokens + u.CompletionTokens,
		}
		if u.PromptTokensDetails != nil {
			out.ptdBuf = liteLLMPromptTokensDetails{
				CachedTokens:        u.PromptTokensDetails.CachedReadTokens,
				CacheCreationTokens: u.PromptTokensDetails.CachedWriteTokens,
			}
			out.usageBuf.PromptTokensDetails = &out.ptdBuf
			out.usageBuf.CacheReadInputTokens = &u.PromptTokensDetails.CachedReadTokens
			out.usageBuf.CacheCreationInput = &u.PromptTokensDetails.CachedWriteTokens
		}
		if u.CompletionTokensDetails != nil {
			out.ctdBuf = liteLLMCompletionTokensDetails{
				ReasoningTokens:          u.CompletionTokensDetails.ReasoningTokens,
				TextTokens:               u.CompletionTokensDetails.TextTokens,
				AudioTokens:              u.CompletionTokensDetails.AudioTokens,
				AcceptedPredictionTokens: u.CompletionTokensDetails.AcceptedPredictionTokens,
				RejectedPredictionTokens: u.CompletionTokensDetails.RejectedPredictionTokens,
			}
			out.usageBuf.CompletionTokensDetails = &out.ctdBuf
		}
		out.Usage = &out.usageBuf
	}
}
