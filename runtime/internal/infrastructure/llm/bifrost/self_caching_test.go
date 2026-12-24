package bifrost

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

func wireMessages(t *testing.T, model string, rounds int) []string {
	t.Helper()
	req := &llm.ChatRequest{Provider: "openai", Model: model, Tools: []llm.ToolSpec{{Name: "read"}},
		Messages: []llm.ChatMessage{{Role: "system", Content: "You are an assistant."}, {Role: "user", Content: "Read every file."}}}
	for n := range rounds {
		id := fmt.Sprintf("call_%d", n)
		req.Messages = append(req.Messages,
			llm.ChatMessage{Role: "assistant", Content: fmt.Sprintf("Reading file %d.", n), ToolCalls: []llm.ChatToolCall{{ID: id, Name: "read"}}},
			llm.ChatMessage{Role: "tool", ToolCallID: id, Content: fmt.Sprintf("content of file %d", n)})
	}
	s := &Service{cfg: Config{CacheLastMessage: true}}
	var out []string
	for _, m := range s.buildChatRequest(req).Input {
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(raw))
	}
	return out
}

// DeepSeek caches the longest prefix it has already read. A marker that moves as the conversation grows rewrote the
// messages it left, and the cache stopped at the first of them, about half-way through the conversation.
func TestBuildChatRequest_AModelThatCachesByItselfGetsEachMessageUnchanged(t *testing.T) {
	for rounds := 1; rounds < 12; rounds++ {
		before, after := wireMessages(t, "deepseek/deepseek-v4.1-flash", rounds), wireMessages(t, "deepseek/deepseek-v4.1-flash", rounds+1)
		for i := range before {
			if before[i] != after[i] {
				t.Fatalf("after round %d, message %d of %d was sent differently:\nbefore: %s\nafter:  %s", rounds+1, i, len(before), before[i], after[i])
			}
		}
	}
}

func TestBuildChatRequest_AModelThatNeedsMarkersKeepsThem(t *testing.T) {
	s := &Service{cfg: Config{CacheLastMessage: true}}
	req := &llm.ChatRequest{Provider: "openai", Model: "anthropic/claude-haiku-5.5", Messages: []llm.ChatMessage{
		{Role: "system", Content: "You are an assistant."}, {Role: "user", Content: "Hello"}}}
	if !carriesAnthropicMarkers(s.buildChatRequest(req)) {
		t.Fatal("a Claude request lost its cache markers: nothing of it would be cached")
	}
}
