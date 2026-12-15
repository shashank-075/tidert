package bifrost

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/providers/openai"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

func TestBuildChatRequest_AssistantReasoningRoundTrip(t *testing.T) {
	s := &Service{}
	req := &llm.ChatRequest{
		Provider: "openai",
		Model:    "deepseek-v4-flash",
		Messages: []llm.ChatMessage{{
			Role:             "assistant",
			ReasoningContent: "I should locate the files first.",
			ToolCalls:        []llm.ChatToolCall{{ID: "c1", Name: "filesystem.glob"}},
		}},
	}

	out := s.buildChatRequest(req)
	if len(out.Input) != 1 || out.Input[0].ChatAssistantMessage == nil {
		t.Fatalf("assistant message not built: %+v", out.Input)
	}
	am := out.Input[0].ChatAssistantMessage
	if am.Reasoning == nil || *am.Reasoning != "I should locate the files first." {
		t.Fatalf("reasoning not set on bifrost assistant msg: %+v", am.Reasoning)
	}

	wire, err := json.Marshal(openai.ConvertBifrostMessagesToOpenAIMessages(out.Input))
	if err != nil {
		t.Fatalf("marshal wire: %v", err)
	}
	if !strings.Contains(string(wire), `"reasoning_content"`) {
		t.Fatalf("outbound wire form missing reasoning_content:\n%s", wire)
	}
}

func TestBuildChatRequest_ToolCallsAlwaysCarryReasoningField(t *testing.T) {
	s := &Service{}
	req := &llm.ChatRequest{
		Provider: "openai",
		Model:    "deepseek-v4-flash",
		Messages: []llm.ChatMessage{{
			Role:      "assistant",
			ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "filesystem.write"}},
		}},
	}
	out := s.buildChatRequest(req)
	if len(out.Input) != 1 || out.Input[0].ChatAssistantMessage == nil {
		t.Fatalf("assistant message not built: %+v", out.Input)
	}
	if out.Input[0].ChatAssistantMessage.Reasoning == nil {
		t.Fatal("reasoning field must be present on a tool-call assistant message even when empty")
	}
	wire, err := json.Marshal(openai.ConvertBifrostMessagesToOpenAIMessages(out.Input))
	if err != nil {
		t.Fatalf("marshal wire: %v", err)
	}
	if !strings.Contains(string(wire), `"reasoning_content"`) {
		t.Fatalf("wire form for a tool-call message must carry reasoning_content:\n%s", wire)
	}
}

func TestBuildChatRequest_NoReasoningNoField(t *testing.T) {
	s := &Service{}
	req := &llm.ChatRequest{
		Provider: "openai",
		Model:    "deepseek-v4-flash",
		Messages: []llm.ChatMessage{{Role: "assistant", Content: "done"}},
	}
	out := s.buildChatRequest(req)
	if len(out.Input) == 1 && out.Input[0].ChatAssistantMessage != nil &&
		out.Input[0].ChatAssistantMessage.Reasoning != nil {
		t.Fatalf("reasoning should be nil when none was set")
	}
}

func TestBuildChatRequest_GroqGetsNoReasoningBack(t *testing.T) {
	cases := map[string]*llm.ChatRequest{
		"declared groq": {
			BYOK: true, Provider: "groq", Model: "openai/gpt-oss-120b",
			BaseURL: "https://api.groq.com/openai/v1",
		},
		"groq endpoint under another name": {
			BYOK: true, Provider: "openai", Model: "openai/gpt-oss-120b",
			BaseURL: "https://api.groq.com/openai/v1",
		},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			req.Messages = []llm.ChatMessage{
				{Role: "user", Content: "hi"},
				{Role: "assistant", Content: "Hello!", ReasoningContent: "greet the user"},
				{Role: "assistant", ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "filesystem.glob"}}},
				{Role: "tool", ToolCallID: "c1", Content: "[]"},
			}
			out := (&Service{}).buildChatRequest(req)
			wire, err := json.Marshal(openai.ConvertBifrostMessagesToOpenAIMessages(out.Input))
			if err != nil {
				t.Fatalf("marshal wire: %v", err)
			}
			if strings.Contains(string(wire), "reasoning_content") {
				t.Fatalf("Groq rejects reasoning_content, yet it was sent:\n%s", wire)
			}
			if !strings.Contains(string(wire), `"tool_calls"`) {
				t.Fatalf("the tool call itself must still be sent:\n%s", wire)
			}
		})
	}
}
