package routes

import (
	"strings"
	"testing"

	"github.com/tidert/tidert/gateway/internal/models"
)

func TestTakeOutputLimit_NoOtherNameEscapesTheLimit(t *testing.T) {
	req, err := decodeChatRequest([]byte(`{"model":"m","messages":[],"max_completion_tokens":900,"max_output_tokens":700,"n":4}`))
	if err != nil {
		t.Fatal(err)
	}
	if n := takeOutputLimit(&req); n != 4 || req.MaxTokens == nil || *req.MaxTokens != 700 {
		t.Fatalf("answers %d, limit %v", n, req.MaxTokens)
	}
	if _, left := req.Extra["max_completion_tokens"]; left {
		t.Fatal("the old name would reach the provider beside the limit")
	}
}

func TestPromptTokensAtMost_CountsAnImageAsAnImage(t *testing.T) {
	m := &models.Model{MaxContextTokens: 1_000_000}
	image := `{"image_url":{"url":"data:image/png;base64,` + strings.Repeat("A", 400_000) + `"}}`
	if n := promptTokensAtMost([]byte(image), m); n > 10_000 {
		t.Fatalf("an image counted as %d tokens", n)
	}
	if n := promptTokensAtMost([]byte(strings.Repeat("word ", 1000)), m); n < 2000 {
		t.Fatalf("text counted as %d tokens only", n)
	}
	if n := promptTokensAtMost([]byte(strings.Repeat("a b", 4_000_000)), m); n != 1_000_000 {
		t.Fatalf("a prompt never passes the context window, got %d", n)
	}
}

func BenchmarkPromptTokensAtMost(b *testing.B) {
	m := &models.Model{MaxContextTokens: 1_000_000}
	body := []byte(strings.Repeat("word ", 20_000))
	for i := 0; i < b.N; i++ {
		promptTokensAtMost(body, m)
	}
}
