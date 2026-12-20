package routes

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

func TestDecodeAnthropicMessagesRequest_ToolLoopAndMedia(t *testing.T) {
	raw := `{
		"model": "glm-5",
		"max_tokens": 2048,
		"system": [
			{"type": "text", "text": "You are a coding assistant.", "cache_control": {"type": "ephemeral"}}
		],
		"tools": [
			{
				"name": "read_file",
				"description": "Read a file",
				"input_schema": {"type": "object", "properties": {"path": {"type": "string"}}, "required": ["path"]}
			},
			{
				"name": "run_cmd",
				"description": "Run a shell command"
			}
		],
		"tool_choice": {"type": "any"},
		"stop_sequences": ["</done>"],
		"messages": [
			{"role": "user", "content": "Inspect main.go and build"},
			{
				"role": "assistant",
				"content": [
					{"type": "thinking", "thinking": "Need to read main.go and run go test", "signature": "sig1"},
					{"type": "text", "text": "Checking files."},
					{"type": "tool_use", "id": "toolu_1", "name": "read_file", "input": {"path": "main.go"}},
					{"type": "tool_use", "id": "toolu_2", "name": "run_cmd", "input": {"cmd": "go test ./..."}}
				]
			},
			{
				"role": "user",
				"content": [
					{
						"type": "tool_result",
						"tool_use_id": "toolu_1",
						"content": [
							{"type": "text", "text": "package main"},
							{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "aGVsbG8="}}
						]
					},
					{
						"type": "tool_result",
						"tool_use_id": "toolu_2",
						"is_error": true,
						"content": "exit status 1"
					},
					{"type": "text", "text": "Fix the failing test."}
				]
			}
		]
	}`

	_, chatReq, err := decodeAnthropicMessagesRequest([]byte(raw), true)
	if err != nil {
		t.Fatalf("decodeAnthropicMessagesRequest: %v", err)
	}
	if chatReq.Model != "glm-5" || chatReq.MaxTokens == nil || *chatReq.MaxTokens != 2048 {
		t.Fatalf("unexpected model/max_tokens: %+v", chatReq)
	}
	if chatReq.ToolChoice != "required" {
		t.Fatalf("tool_choice=%v, want required", chatReq.ToolChoice)
	}
	if len(chatReq.Tools) != 2 {
		t.Fatalf("tools len=%d, want 2", len(chatReq.Tools))
	}
	if len(chatReq.Stop) != 1 || chatReq.Stop[0] != "</done>" {
		t.Fatalf("stop=%v", chatReq.Stop)
	}

	if len(chatReq.Messages) != 6 {
		b, _ := json.MarshalIndent(chatReq.Messages, "", "  ")
		t.Fatalf("messages len=%d, want 6:\n%s", len(chatReq.Messages), b)
	}
	if chatReq.Messages[0].Role != "system" {
		t.Fatalf("msg[0].Role=%q, want system", chatReq.Messages[0].Role)
	}
	if chatReq.Messages[2].Role != "assistant" || len(chatReq.Messages[2].ToolCalls) != 2 {
		t.Fatalf("msg[2] assistant tool_calls=%+v", chatReq.Messages[2])
	}
	if chatReq.Messages[3].Role != "tool" || chatReq.Messages[3].ToolCallID != "toolu_1" || chatReq.Messages[3].Content != "package main" {
		t.Fatalf("msg[3]=%+v", chatReq.Messages[3])
	}
	if chatReq.Messages[4].Role != "tool" || chatReq.Messages[4].ToolCallID != "toolu_2" || chatReq.Messages[4].Content != "Error: exit status 1" {
		t.Fatalf("msg[4]=%+v", chatReq.Messages[4])
	}
	if chatReq.Messages[5].Role != "user" {
		t.Fatalf("msg[5].Role=%q, want user", chatReq.Messages[5].Role)
	}
	parts, ok := chatReq.Messages[5].Content.([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("expected trailing user message to carry text + extracted tool_result image, got %#v", chatReq.Messages[5].Content)
	}
}

func TestApplyAnthropicThinkingToChatRequest(t *testing.T) {
	thinking := map[string]any{"type": "enabled", "budget_tokens": float64(16384)}

	var anthropicReq openAIChatRequest
	applyAnthropicThinkingToChatRequest(&anthropicReq, thinking, schemas.Anthropic, "claude-sonnet-4-5")
	if anthropicReq.Extra["thinking"] == nil {
		t.Fatalf("expected thinking passthrough for anthropic provider: %+v", anthropicReq.Extra)
	}

	var oaiReasoningReq openAIChatRequest
	applyAnthropicThinkingToChatRequest(&oaiReasoningReq, thinking, schemas.OpenAI, "gpt-5")
	if oaiReasoningReq.Extra["reasoning_effort"] != "high" || oaiReasoningReq.Extra["thinking"] != nil {
		t.Fatalf("expected reasoning_effort=high for gpt-5, got %+v", oaiReasoningReq.Extra)
	}

	var genericReq openAIChatRequest
	applyAnthropicThinkingToChatRequest(&genericReq, thinking, schemas.Groq, "llama-3.3-70b")
	if len(genericReq.Extra) != 0 {
		t.Fatalf("expected strict non-reasoning provider to omit raw anthropic thinking, got %+v", genericReq.Extra)
	}
}

func TestBifrostToAnthropicMessage_XMLToolCallsAndCachedUsage(t *testing.T) {
	content := "Let me check.\n<tool_call>\n{\"name\":\"read_file\",\"arguments\":{\"path\":\"go.mod\"}}\n</tool_call>"
	reasoning := "Inspecting go.mod first."
	finish := "stop"
	resp := &schemas.BifrostChatResponse{
		ID:    "chatcmpl-abc123",
		Model: "glm-5-real",
		Choices: []schemas.BifrostResponseChoice{{
			Index:        0,
			FinishReason: &finish,
			ChatNonStreamResponseChoice: &schemas.ChatNonStreamResponseChoice{
				Message: &schemas.ChatMessage{
					Role:    schemas.ChatMessageRoleAssistant,
					Content: &schemas.ChatMessageContent{ContentStr: &content},
					ChatAssistantMessage: &schemas.ChatAssistantMessage{
						Reasoning: &reasoning,
					},
				},
			},
		}},
		Usage: &schemas.BifrostLLMUsage{
			PromptTokens:     1000,
			CompletionTokens: 120,
			PromptTokensDetails: &schemas.ChatPromptTokensDetails{
				CachedReadTokens:  700,
				CachedWriteTokens: 100,
			},
		},
	}

	out := bifrostToAnthropicMessage(resp, "glm-5")
	if out["id"] != "msg_abc123" || out["model"] != "glm-5" || out["stop_reason"] != "tool_use" {
		t.Fatalf("unexpected envelope: %+v", out)
	}
	blocks, ok := out["content"].([]map[string]any)
	if !ok || len(blocks) != 3 {
		t.Fatalf("expected 3 blocks (thinking, text, tool_use), got %#v", out["content"])
	}
	if blocks[0]["type"] != "thinking" || blocks[1]["type"] != "text" || blocks[1]["text"] != "Let me check." || blocks[2]["type"] != "tool_use" {
		t.Fatalf("unexpected blocks: %+v", blocks)
	}
	if blocks[2]["name"] != "read_file" {
		t.Fatalf("unexpected tool_use block: %+v", blocks[2])
	}
	input, _ := blocks[2]["input"].(map[string]any)
	if input["path"] != "go.mod" {
		t.Fatalf("unexpected tool input: %+v", input)
	}
	usage, _ := out["usage"].(map[string]int)
	if usage["input_tokens"] != 200 || usage["cache_read_input_tokens"] != 700 || usage["cache_creation_input_tokens"] != 100 || usage["output_tokens"] != 120 {
		t.Fatalf("unexpected usage accounting: %+v", usage)
	}
	if !strings.HasPrefix(blocks[2]["id"].(string), "call_") {
		t.Fatalf("unexpected synthesized call id: %v", blocks[2]["id"])
	}
}
