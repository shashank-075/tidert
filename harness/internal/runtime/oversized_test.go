package runtime

import (
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/tokencount"
)

func TestSnipOversizedMessages(t *testing.T) {
	big := strings.Repeat("x", 300*1024)
	msgs := []llm.ChatMessage{
		{Role: "user", Content: "small"},
		{Role: "tool", Content: big},
	}
	snipOversizedMessages(msgs, maxMessageBytes, 0, "gpt-4o")

	if msgs[0].Content != "small" {
		t.Errorf("small message must be untouched, got %d bytes", len(msgs[0].Content))
	}
	c := msgs[1].Content
	if len(c) >= len(big) {
		t.Fatalf("oversized message not clipped: %d bytes", len(c))
	}
	if len(c) > maxMessageBytes {
		t.Errorf("clipped message exceeds cap: %d > %d", len(c), maxMessageBytes)
	}
	if !strings.Contains(c, "truncated") {
		t.Errorf("clipped message missing the truncation marker")
	}
	if !strings.HasPrefix(c, "xxx") || !strings.HasSuffix(c, "xxx") {
		t.Errorf("head and tail of the payload must be preserved")
	}
}

func TestSnipOversizedMessages_FitsTheWindowInTokens(t *testing.T) {
	text := "START " + strings.Repeat("facture 2026-12-17, 日本語, 1 234,56 €; ", 2000) + " END"
	msgs := []llm.ChatMessage{{Role: "tool", Content: text}}
	snipOversizedMessages(msgs, maxMessageBytes, 5000, "deepseek-chat")
	got := msgs[0].Content
	if n := tokencount.NearestCount(got, "deepseek-chat"); n > 5000 || n < 4500 {
		t.Fatalf("the message holds %d tokens, want just under 5000", n)
	}
	if !strings.HasPrefix(got, "START") || !strings.HasSuffix(got, "END") || !strings.Contains(got, "truncated") {
		t.Fatal("the beginning, the end and the marker must be there")
	}
}
