package routes

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	anthropicprov "github.com/maximhq/bifrost/core/providers/anthropic"
	"github.com/maximhq/bifrost/core/schemas"
)

func TestNormalize_TheSystemPromptIsKeptBesideARecap(t *testing.T) {
	const prompt, recap = "You are the accountant.", "Context checkpoint\n<recap>\nBudget 42\n</recap>"
	marked := []any{map[string]any{"type": "text", "text": prompt, "cache_control": map[string]any{"type": "ephemeral"}}}
	for _, provider := range []string{"openai", "openrouter", "vercel", "deepseek", "mistral", "groq", "gemini", "bedrock", "vertex", "anthropic"} {
		for _, model := range []string{"deepseek/deepseek-v4.1-flash", "gpt-4o", "o1-mini", "claude-sonnet-4-5"} {
			for shape, system := range map[string]any{"text": prompt, "blocks": marked} {
				for _, two := range []bool{false, true} {
					req := &openAIChatRequest{Messages: []openAIChatMessage{{Role: "system", Content: system}}}
					if two {
						req.Messages = append(req.Messages, openAIChatMessage{Role: "system", Content: recap})
					}
					req.Messages = append(req.Messages, openAIChatMessage{Role: "user", Content: []any{map[string]any{"type": "text", "text": "How much is left?"}}})
					normalizeRequestForProvider(req, provider, model)
					raw, err := json.Marshal(req.Messages)
					if err != nil {
						t.Fatal(err)
					}
					want := []string{prompt, "How much is left?"}
					if two {
						want = append(want, "Budget 42")
					}
					for _, w := range want {
						if strings.Count(string(raw), w) != 1 {
							t.Errorf("%s %s, prompt as %s, recap %v: %q is there %d times: %s", provider, model, shape, two, w, strings.Count(string(raw), w), raw)
						}
					}
				}
			}
		}
	}
}

func TestNormalize_AnthropicGetsTheSystemPromptAndItsCacheMarker(t *testing.T) {
	marked := []any{map[string]any{"type": "text", "text": "You are the accountant.", "cache_control": map[string]any{"type": "ephemeral"}}}
	req := openAIChatRequest{Model: "claude-haiku-4.5", Messages: []openAIChatMessage{
		{Role: "system", Content: marked}, {Role: "system", Content: "Recap: budget 42"}, {Role: "user", Content: "How much is left?"}}}
	normalizeRequestForProvider(&req, "anthropic", "claude-haiku-4.5")
	messages := convertMessages(req.Messages)
	bctx := schemas.NewBifrostContext(context.Background(), time.Now().Add(time.Minute))
	out, err := anthropicprov.ToAnthropicChatRequest(bctx, &schemas.BifrostChatRequest{Provider: schemas.Anthropic, Model: "claude-haiku-4.5", Input: messages, Params: buildParams(req)})
	if err != nil {
		t.Fatal(err)
	}
	system, err := json.Marshal(out.System)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"You are the accountant.", "Recap: budget 42", "cache_control"} {
		if !strings.Contains(string(system), want) {
			t.Errorf("%q is missing from the system field: %s", want, system)
		}
	}
}
