package routes

import (
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

func TestFillMissingUsage_TheProvidersNumbersWin(t *testing.T) {
	text := "a long prompt with several words in it"
	req := &schemas.BifrostChatRequest{Model: "gpt-4o", Input: []schemas.ChatMessage{{Role: "user", Content: &schemas.ChatMessageContent{ContentStr: &text}}}}
	var out generatedText
	out.add(contentChunk("chatcmpl-1", "one two three"))

	acc := usageAccumulator{prompt: 900, completion: 77}
	fillMissingUsage(&acc, req, &out)
	if acc.prompt != 900 || acc.completion != 77 || acc.estimated {
		t.Fatalf("reported usage was replaced or marked as an estimate: %+v", acc)
	}

	acc = usageAccumulator{}
	fillMissingUsage(&acc, req, &out)
	if acc.prompt < 8 || acc.completion != 3 || !acc.estimated {
		t.Fatalf("missing usage is counted from what was sent and generated, and marked as an estimate: %+v", acc)
	}
}

func TestResponseID_KeepsTheProvidersIDTraceable(t *testing.T) {
	for in, want := range map[string]string{"chatcmpl-abc": "chatcmpl-abc", "gen_01XYZ": "chatcmpl-gen_01XYZ", "msg_1": "chatcmpl-msg_1"} {
		if got := responseID(in); got != want {
			t.Fatalf("%s -> %s, want %s", in, got, want)
		}
		if got := bifrostToLiteLLM(&schemas.BifrostChatResponse{ID: in})["id"]; got != want {
			t.Fatalf("unary %s -> %v, want %s", in, got, want)
		}
	}
	if a, b := responseID(""), responseID(""); a == b || len(a) < 20 {
		t.Fatal("no provider id gives a fresh id")
	}
}
