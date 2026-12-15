package routes

import (
	"encoding/json"
	"testing"
)

// TestConvertMessages_PreservesToolCalls verifies the exact bug from
// 2026-05-28: when the daemon sends back a multi-turn tool conversation
// the gateway used to drop `tool_calls` and `tool_call_id`, so the LLM
// saw no history and re-emitted the same tool call indefinitely.
func TestConvertMessages_PreservesToolCalls(t *testing.T) {
	// Exact shape the daemon sends after one tool round-trip.
	raw := `{
		"model": "anthropic/claude-haiku-4-5",
		"messages": [
			{"role": "user", "content": "what is 2+2"},
			{
				"role": "assistant",
				"content": null,
				"tool_calls": [{
					"id": "call_abc123",
					"type": "function",
					"function": {"name": "calculate", "arguments": "{\"a\":2,\"b\":2}"}
				}]
			},
			{
				"role": "tool",
				"tool_call_id": "call_abc123",
				"content": "4"
			}
		]
	}`

	var req openAIChatRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if len(req.Messages) != 3 {
		t.Fatalf("want 3 messages, got %d", len(req.Messages))
	}

	// Assistant turn must keep tool_calls.
	asst := req.Messages[1]
	if len(asst.ToolCalls) != 1 {
		t.Fatalf("assistant.tool_calls: want 1, got %d", len(asst.ToolCalls))
	}
	if asst.ToolCalls[0]["id"] != "call_abc123" {
		t.Fatalf("assistant.tool_calls[0].id = %v", asst.ToolCalls[0]["id"])
	}

	// Tool turn must keep tool_call_id.
	tool := req.Messages[2]
	if tool.ToolCallID != "call_abc123" {
		t.Fatalf("tool.tool_call_id = %q want %q", tool.ToolCallID, "call_abc123")
	}

	// Now the real test: convertMessages must build Bifrost ChatMessages
	// that carry both pieces of information, otherwise the upstream sees
	// a broken conversation and the agent loops.
	out := convertMessages(req.Messages)
	if len(out) != 3 {
		t.Fatalf("convertMessages: want 3, got %d", len(out))
	}

	// Assistant.
	bAsst := out[1]
	if bAsst.ChatAssistantMessage == nil {
		t.Fatalf("convertMessages dropped assistant tool_calls (ChatAssistantMessage is nil)")
	}
	if len(bAsst.ChatAssistantMessage.ToolCalls) != 1 {
		t.Fatalf("bifrost assistant.ToolCalls: want 1, got %d", len(bAsst.ChatAssistantMessage.ToolCalls))
	}
	tc := bAsst.ChatAssistantMessage.ToolCalls[0]
	if tc.ID == nil || *tc.ID != "call_abc123" {
		t.Fatalf("bifrost assistant.ToolCalls[0].ID = %v", tc.ID)
	}
	if tc.Function.Name == nil || *tc.Function.Name != "calculate" {
		t.Fatalf("bifrost assistant.ToolCalls[0].Function.Name = %v", tc.Function.Name)
	}
	if tc.Function.Arguments != `{"a":2,"b":2}` {
		t.Fatalf("bifrost assistant.ToolCalls[0].Function.Arguments = %q", tc.Function.Arguments)
	}

	// Tool result.
	bTool := out[2]
	if bTool.ChatToolMessage == nil {
		t.Fatalf("convertMessages dropped tool_call_id (ChatToolMessage is nil)")
	}
	if bTool.ChatToolMessage.ToolCallID == nil || *bTool.ChatToolMessage.ToolCallID != "call_abc123" {
		t.Fatalf("bifrost tool.ToolCallID = %v", bTool.ChatToolMessage.ToolCallID)
	}
	if bTool.Content == nil || bTool.Content.ContentStr == nil || *bTool.Content.ContentStr != "4" {
		t.Fatalf("bifrost tool.Content was not preserved: %+v", bTool.Content)
	}
}

// TestConvertMessages_WireFormatToUpstream proves that after convertMessages,
// the JSON that Bifrost will serialize and send to OpenAI-compat upstreams
// (the same wire format featherless/copilot/openai/groq/etc. all expect)
// contains `tool_calls` on the assistant message and `tool_call_id` on the
// tool-result message at the top level — exactly what the LLM needs to
// "see" the previous tool call and its result.
//
// Bifrost's ChatMessage flattens *ChatToolMessage and *ChatAssistantMessage
// into the parent JSON object, so if the embedded pointer is set, the field
// shows up at top level in the marshalled payload.
func TestConvertMessages_WireFormatToUpstream(t *testing.T) {
	msgs := []openAIChatMessage{
		{Role: "user", Content: "what is 2+2?"},
		{
			Role: "assistant",
			ToolCalls: []map[string]any{
				{
					"id":   "call_xyz",
					"type": "function",
					"function": map[string]any{
						"name":      "calculate",
						"arguments": `{"a":2,"b":2}`,
					},
				},
			},
		},
		{Role: "tool", ToolCallID: "call_xyz", Content: "4"},
	}

	bf := convertMessages(msgs)

	wire, err := json.Marshal(bf)
	if err != nil {
		t.Fatalf("marshal bifrost messages: %v", err)
	}
	got := string(wire)

	// Assistant turn: top-level tool_calls + the function name + the id.
	mustContain := []string{
		`"role":"assistant"`,
		`"tool_calls":`,
		`"id":"call_xyz"`,
		`"name":"calculate"`,
		`"arguments":"{\"a\":2,\"b\":2}"`,
		// Tool result turn: top-level tool_call_id + content.
		`"role":"tool"`,
		`"tool_call_id":"call_xyz"`,
		`"content":"4"`,
	}
	for _, fragment := range mustContain {
		if !contains(got, fragment) {
			t.Fatalf("wire payload missing %q\nFULL PAYLOAD:\n%s", fragment, got)
		}
	}
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
