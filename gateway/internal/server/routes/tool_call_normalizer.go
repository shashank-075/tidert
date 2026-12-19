package routes

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

// Some providers (Xiaomi MiMo, Qwen-derived, GLM-coding, opencode-zen)
// emit tool calls as XML-tagged text inside `content` instead of the
// OpenAI-style structured `tool_calls` array:
//
//   <tool_call>
//   {"name":"get_weather","arguments":{"city":"Paris"}}
//   </tool_call>
//
// Drop-in OpenAI clients (and our own daemon) never look at `content`
// for tool calls, so without normalisation the calls are silently
// dropped and `finish_reason` stays `"stop"`. The aggregator promise
// breaks: every consumer would have to know each provider's dialect.
//
// This normaliser runs on the assembled response right before it's
// returned to the caller. It is a no-op when:
//   - the message already has structured tool_calls (provider was good)
//   - the content has no <tool_call> tags
//
// When it fires, it lifts every <tool_call> block, parses the JSON,
// synthesises a "call_<8hex>" id, and writes them into the OpenAI shape.
// finish_reason is rewritten to "tool_calls". The lifted XML blocks are
// stripped from the content; surrounding prose is preserved as preamble.

// toolCallRe matches each XML-tagged tool call block. Multi-line
// content inside the tags is captured; multiple blocks per response are
// supported. Tag is matched loosely (no namespace, no attributes) since
// providers vary the exact spelling - some emit <tool_call>, others
// <tool_use>, others <function_call>.
var toolCallRe = regexp.MustCompile(`(?s)<(tool_call|tool_use|function_call)>(.*?)</(tool_call|tool_use|function_call)>`)

// normalizeXMLToolCalls scans the message map for XML-tagged tool calls
// in `content`, extracts them into structured `tool_calls`, and sets
// the choice's `finish_reason` to "tool_calls" when at least one call
// was lifted.
//
// Mutates `msg` and `choice` in place. Returns true when a normalisation
// happened (useful for metrics / debug logs).
func normalizeXMLToolCalls(choice map[string]any, msg map[string]any) bool {
	// Bail if there are already structured tool_calls - upstream did
	// the right thing.
	if tc, ok := msg["tool_calls"]; ok && tc != nil {
		// Treat empty slices as "no calls" so a provider-emitted
		// empty array doesn't suppress XML parsing.
		switch v := tc.(type) {
		case []any:
			if len(v) > 0 {
				return false
			}
		case []map[string]any:
			if len(v) > 0 {
				return false
			}
		}
	}
	content, ok := msg["content"].(string)
	if !ok || content == "" {
		return false
	}
	matches := toolCallRe.FindAllStringSubmatchIndex(content, -1)
	if len(matches) == 0 {
		return false
	}

	calls := make([]map[string]any, 0, len(matches))
	for _, m := range matches {
		// SubmatchIndex layout: [whole_start, whole_end, tag1_start, tag1_end, body_start, body_end, tag2_start, tag2_end]
		bodyStart, bodyEnd := m[4], m[5]
		body := strings.TrimSpace(content[bodyStart:bodyEnd])
		if body == "" {
			continue
		}
		// The JSON inside <tool_call> tags can be wrapped in
		// fenced ```json blocks or have leading/trailing whitespace.
		// Strip common decorations.
		body = strings.TrimPrefix(body, "```json")
		body = strings.TrimPrefix(body, "```")
		body = strings.TrimSuffix(body, "```")
		body = strings.TrimSpace(body)

		var parsed map[string]any
		if err := json.Unmarshal([]byte(body), &parsed); err != nil {
			// Not parseable JSON - leave this block alone and keep
			// it in content so the user can see the malformed output.
			continue
		}
		name, _ := parsed["name"].(string)
		if name == "" {
			// Some providers nest under "function" or use "tool".
			if fn, ok := parsed["function"].(map[string]any); ok {
				name, _ = fn["name"].(string)
				if a, ok := fn["arguments"]; ok && parsed["arguments"] == nil {
					parsed["arguments"] = a
				}
			}
			if name == "" {
				name, _ = parsed["tool"].(string)
			}
		}
		if name == "" {
			continue
		}
		// Arguments must be a JSON string per the OpenAI shape, but
		// providers emit the object inline. Re-marshal when needed.
		var argsStr string
		switch a := parsed["arguments"].(type) {
		case string:
			argsStr = a
		case nil:
			argsStr = "{}"
		default:
			if b, err := json.Marshal(a); err == nil {
				argsStr = string(b)
			} else {
				argsStr = "{}"
			}
		}
		calls = append(calls, map[string]any{
			"id":   "call_" + strings.ReplaceAll(uuid.NewString()[:8], "-", ""),
			"type": "function",
			"function": map[string]any{
				"name":      name,
				"arguments": argsStr,
			},
		})
	}
	if len(calls) == 0 {
		return false
	}

	// Strip every parsed <tool_call> block from content so the caller
	// doesn't see duplicated payloads. Surrounding prose stays.
	cleaned := toolCallRe.ReplaceAllString(content, "")
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		msg["content"] = nil
	} else {
		msg["content"] = cleaned
	}
	msg["tool_calls"] = calls
	// Rewrite finish_reason so OpenAI clients know to run the tools and
	// resubmit. Preserve existing non-"stop" reasons (e.g. "length").
	if fr, ok := choice["finish_reason"].(string); !ok || fr == "" || fr == "stop" {
		choice["finish_reason"] = "tool_calls"
	} else if fr, ok := choice["finish_reason"].(*string); ok && (fr == nil || *fr == "" || *fr == "stop") {
		tr := "tool_calls"
		choice["finish_reason"] = &tr
	}
	return true
}

// emitXMLToolCallsCorrection scans the per-choice content accumulated
// during a stream for `<tool_call>` blocks. When found, it writes ONE
// corrective SSE chunk per choice carrying:
//
//	{ delta: { tool_calls: [...] }, finish_reason: "tool_calls" }
//
// Streaming clients that watch delta.tool_calls + finish_reason will
// pick up the structured calls; the textual XML they already received
// remains in the message log (cosmetic noise, not a functional break).
//
// No-op when the buffer has no XML calls or fails to parse - the
// upstream's original chunks already reached the wire untouched.
func captureStreamXMLCandidate(bufs *map[int]*strings.Builder, index int, delta string) {
	if delta == "" {
		return
	}
	if buf, ok := (*bufs)[index]; ok {
		buf.WriteString(delta)
		return
	}
	if idx := strings.IndexByte(delta, '<'); idx >= 0 {
		if *bufs == nil {
			*bufs = make(map[int]*strings.Builder, 1)
		}
		buf := &strings.Builder{}
		buf.WriteString(delta[idx:])
		(*bufs)[index] = buf
	}
}

func emitXMLToolCallsCorrection(w http.ResponseWriter, flusher http.Flusher, bufs map[int]*strings.Builder, chunkID, model string) {
	if len(bufs) == 0 {
		return
	}
	for idx, sb := range bufs {
		if sb == nil {
			continue
		}
		content := sb.String()
		if content == "" || !strings.Contains(content, "<tool_") {
			continue
		}
		// Re-use the same parsing path as the unary normaliser by
		// building a minimal choice/msg pair and letting it mutate them.
		msg := map[string]any{"content": content, "tool_calls": nil}
		choice := map[string]any{"finish_reason": "stop"}
		if !normalizeXMLToolCalls(choice, msg) {
			continue
		}
		// Build a streaming chunk that only carries the structured
		// tool_calls + new finish_reason. Leave delta.content empty
		// so the client doesn't double-print the assistant text.
		id := chunkID
		if id == "" {
			id = "chatcmpl-" + uuid.NewString()
		}
		out := map[string]any{
			"id":      id,
			"created": 0,
			"model":   model,
			"object":  "chat.completion.chunk",
			"choices": []map[string]any{
				{
					"index": idx,
					"delta": map[string]any{
						"tool_calls": msg["tool_calls"],
					},
					"finish_reason": "tool_calls",
				},
			},
		}
		if err := writeSSEEvent(w, out); err == nil {
			flusher.Flush()
		}
	}
}
