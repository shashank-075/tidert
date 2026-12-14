package app

import (
	"encoding/json"
	"testing"
)

func markedChat() map[string]any {
	return map[string]any{"model": "m1", "messages": []any{
		map[string]any{"role": "system", "content": []any{
			map[string]any{"type": "text", "text": "a long reference", "cache_control": map[string]any{"type": "ephemeral"}},
		}},
		map[string]any{"role": "user", "content": "question"},
	}}
}

func cacheMarkersReceived(t *testing.T, body map[string]any) int {
	t.Helper()
	b, _ := json.Marshal(body["messages"])
	var msgs []struct {
		Content any `json:"content"`
	}
	_ = json.Unmarshal(b, &msgs)
	n := 0
	for _, m := range msgs {
		parts, _ := m.Content.([]any)
		for _, p := range parts {
			if pm, ok := p.(map[string]any); ok && pm["cache_control"] != nil {
				n++
			}
		}
	}
	return n
}

func TestCacheMarkers_ReachAProviderThatTakesThemAndNoOther(t *testing.T) {
	for _, tc := range []struct {
		name  string
		keeps bool
		want  int
	}{{"takes them", true, 1}, {"does not", false, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			for _, stream := range []bool{false, true} {
				up := newUpstream(t)
				up.keepCacheMarkers = tc.keeps
				g := newGateway(t, nil)
				g.routePriced(up, "m1", "claude-haiku-4.5", "openai_compat", sonnet)
				up.reply = jsonOrStream(stream)
				body := markedChat()
				body["stream"] = stream
				if code, out := g.do("POST", "/v1/chat/completions", body); code != 200 {
					t.Fatalf("%d %s", code, out)
				}
				got := up.last()
				if n := cacheMarkersReceived(t, got); n != tc.want {
					t.Fatalf("stream=%v: the provider got %d cache markers, want %d: %v", stream, n, tc.want, got["messages"])
				}
				if got["model"] != "claude-haiku-4.5" {
					t.Fatalf("the provider gets the real model, got %v", got["model"])
				}
			}
		})
	}
}

// A summary or a title is sent once and never read back: with Prompt-Cache: off the gateway adds no marker, so the
// call is not charged for writing the cache. Without it, a Claude call still gets its prefix marked.
func TestCacheMarkers_PromptCacheOffAddsNone(t *testing.T) {
	plain := func() map[string]any {
		return map[string]any{"model": "m1", "messages": []any{
			map[string]any{"role": "system", "content": "Summarize the conversation."},
			map[string]any{"role": "user", "content": "a long transcript"},
		}}
	}
	for _, tc := range []struct {
		name    string
		headers []string
		marked  bool
	}{
		{"by default", nil, true},
		{"off", []string{"X-Runtime-Prompt-Cache", "off"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, stream := range []bool{false, true} {
				up := newUpstream(t)
				up.keepCacheMarkers = true
				g := newGateway(t, nil)
				g.routePriced(up, "m1", "claude-haiku-4.5", "openai_compat", sonnet)
				up.reply = jsonOrStream(stream)
				body := plain()
				body["stream"] = stream
				if code, out := g.do("POST", "/v1/chat/completions", body, tc.headers...); code != 200 {
					t.Fatalf("%d %s", code, out)
				}
				if n := cacheMarkersReceived(t, up.last()); (n > 0) != tc.marked {
					t.Fatalf("stream=%v: the provider got %d cache markers, want marked=%v", stream, n, tc.marked)
				}
			}
		})
	}
}
