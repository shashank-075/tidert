package routes

import (
	"testing"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/traces"
	"github.com/tidert/tidert/gateway/internal/truncation"
)

func breakdownRequest(model string) *schemas.BifrostChatRequest {
	str := func(s string) *string { return &s }
	name := "crm_search"
	return &schemas.BifrostChatRequest{
		Model: model,
		Input: []schemas.ChatMessage{
			{Role: schemas.ChatMessageRoleSystem, Content: &schemas.ChatMessageContent{ContentStr: str("You answer the customers of a hardware shop.")}},
			{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: str("Where is my order 4417?")}},
			{Role: schemas.ChatMessageRoleAssistant, Content: &schemas.ChatMessageContent{ContentStr: str("Let me look.")},
				ChatAssistantMessage: &schemas.ChatAssistantMessage{ToolCalls: []schemas.ChatAssistantMessageToolCall{{Function: schemas.ChatAssistantMessageToolCallFunction{Name: &name, Arguments: `{"order":4417}`}}}}},
			{Role: schemas.ChatMessageRoleTool, Content: &schemas.ChatMessageContent{ContentStr: str("Order 4417 left the Lyon warehouse on Monday with 12 parcels.")}},
		},
		Params: &schemas.ChatParameters{Tools: []schemas.ChatTool{
			{Type: schemas.ChatToolTypeFunction, Function: &schemas.ChatToolFunction{Name: "crm_search", Description: str("Finds a customer's orders by number, name or email address.")}},
			{Type: schemas.ChatToolTypeFunction, Function: &schemas.ChatToolFunction{Name: "ping", Description: str("Ping.")}},
		}},
	}
}

// With a public tokenizer every piece of the prompt is counted with it, and the provider's count gives the framing.
func TestPromptBreakdown_APublicTokenizerCountsEveryPiece(t *testing.T) {
	const model = "gpt-4o-mini"
	if _, ok := truncation.ExactTokens(model, "x"); !ok {
		t.Skip("built without the token engine")
	}
	req := breakdownRequest(model)
	b := promptBreakdown(req, 500)
	if b["measured"] != true {
		t.Fatalf("a public tokenizer measures the prompt: %v", b)
	}
	parts := b["tokens"].(map[string]int)
	want := func(kind, text string) {
		n, _ := truncation.ExactTokens(model, text)
		if parts[kind] != n {
			t.Fatalf("%s is %d tokens, its text is %d", kind, parts[kind], n)
		}
	}
	want("instructions", "You answer the customers of a hardware shop.")
	want("user", "Where is my order 4417?")
	want("assistant", "Let me look.")
	want("tool_calls", "crm_search\n{\"order\":4417}")
	want("tool_results", "Order 4417 left the Lyon warehouse on Monday with 12 parcels.")
	sum := 0
	for _, n := range parts {
		sum += n
	}
	if b["framing"] != 500-sum {
		t.Fatalf("the framing is the provider's count less the pieces: %v, want %d", b["framing"], 500-sum)
	}
	list := b["tool_list"].([]map[string]any)
	if len(list) != 2 || list[0]["name"] != "crm_search" || list[0]["tokens"].(int)+list[1]["tokens"].(int) != parts["tools"] {
		t.Fatalf("the tools are listed by weight and add up to the tools part: %v", list)
	}
	if b := promptBreakdown(req, 0); b["framing"] != nil {
		t.Fatalf("without the provider's count there is no framing: %v", b)
	}
}

// A model whose maker publishes no tokenizer is never counted with a neighbour's: the breakdown says it is not measured.
func TestPromptBreakdown_AClosedTokenizerIsNotMeasured(t *testing.T) {
	b := promptBreakdown(breakdownRequest("claude-sonnet-5-5"), 500)
	if b["measured"] != false || b["tokens"] != nil || b["framing"] != nil || b["tool_list"] != nil {
		t.Fatalf("a closed model is not measured: %v", b)
	}
	if p := b["pieces"].(map[string]int); p["tools"] != 2 || p["user"] != 1 || p["tool_calls"] != 1 {
		t.Fatalf("the pieces are still counted: %v", p)
	}
}

// Building the trace of a call never computes what its prompt was made of: the usage recorder that builds it also
// writes what the call is billed.
func TestPromptBreakdown_TheUsageRecorderNeverComputesIt(t *testing.T) {
	called := false
	traces.FromUsage(db.UsageEvent{Model: "m", ContextParts: func() map[string]any { called = true; return nil }})
	if called {
		t.Fatal("the breakdown was computed while the trace was built")
	}
}
