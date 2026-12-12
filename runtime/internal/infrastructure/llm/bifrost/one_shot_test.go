package bifrost

import (
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

func TestBuildChatRequest_AOneShotRequestCarriesNoCacheMarker(t *testing.T) {
	transcript := strings.Repeat("[seq 4 · 2026-12-02 09:41] user: the warehouse door code is 7319\n", 2000)
	for _, oneShot := range []bool{false, true} {
		s := &Service{cfg: Config{CacheLastMessage: true}}
		req := &llm.ChatRequest{
			Provider: "openai", Model: "anthropic/claude-sonnet-5.5", OneShot: oneShot,
			Messages: []llm.ChatMessage{
				{Role: "system", Content: "Summarize the conversation below. Keep every concrete fact."},
				{Role: "user", Content: transcript},
			},
		}
		marked := carriesAnthropicMarkers(s.buildChatRequest(req))
		if marked == oneShot {
			t.Fatalf("one_shot=%v: cache markers on the wire=%v; a summary is read once, writing it to the cache only costs", oneShot, marked)
		}
	}
}
