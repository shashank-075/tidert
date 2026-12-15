package routes

import (
	"net/http"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/tidert/tidert/gateway/internal/wire"
)

// hasWireCacheMarkers reports whether the client put a cache_control marker
// on a message part or a tool.
func hasWireCacheMarkers(req openAIChatRequest) bool {
	for _, m := range req.Messages {
		if parts, ok := m.Content.([]any); ok {
			for _, p := range parts {
				if pm, ok := p.(map[string]any); ok && pm["cache_control"] != nil {
					return true
				}
			}
		}
	}
	for _, t := range req.Tools {
		if t["cache_control"] != nil {
			return true
		}
	}
	return false
}

// keepWireCacheMarkers sends the messages and tools as the client wrote
// them, markers included, to a provider that takes them: Bifrost's OpenAI
// encoder strips cache_control for every OpenAI-compatible provider but
// OpenRouter, and the extra params it merges last replace those fields.
func keepWireCacheMarkers(params *schemas.ChatParameters, req openAIChatRequest) *schemas.ChatParameters {
	if params == nil {
		params = &schemas.ChatParameters{}
	}
	if params.ExtraParams == nil {
		params.ExtraParams = make(map[string]any, 2)
	}
	params.ExtraParams["messages"] = req.Messages
	if len(req.Tools) > 0 {
		params.ExtraParams["tools"] = req.Tools
	}
	return params
}

func takesAnthropicMarkers(model string) bool {
	return strings.Contains(strings.ToLower(model), "claude")
}

func markWireCachePrefix(req *openAIChatRequest) {
	marker := map[string]any{"type": "ephemeral"}
	if n := len(req.Tools); n > 0 {
		last := make(map[string]any, len(req.Tools[n-1])+1)
		for k, v := range req.Tools[n-1] {
			last[k] = v
		}
		last["cache_control"] = marker
		req.Tools[n-1] = last
	}
	lastSystem := -1
	for i, m := range req.Messages {
		if m.Role == "system" {
			lastSystem = i
		}
	}
	if lastSystem >= 0 {
		markMessage(&req.Messages[lastSystem], marker)
	}
	if last := len(req.Messages) - 1; last > lastSystem {
		markMessage(&req.Messages[last], marker)
	}
}

func markMessage(m *openAIChatMessage, marker map[string]any) {
	switch c := m.Content.(type) {
	case string:
		if c == "" {
			return
		}
		m.Content = []any{map[string]any{"type": "text", "text": c, "cache_control": marker}}
	case []any:
		for i := len(c) - 1; i >= 0; i-- {
			if p, ok := c[i].(map[string]any); ok && p["type"] == "text" {
				marked := make(map[string]any, len(p)+1)
				for k, v := range p {
					marked[k] = v
				}
				marked["cache_control"] = marker
				parts := append([]any(nil), c...)
				parts[i] = marked
				m.Content = parts
				return
			}
		}
	}
}

// promptCacheOff reports whether the caller asked for no cache marker on this request (Prompt-Cache: off).
func promptCacheOff(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(wire.Header(r.Header, "Prompt-Cache")), "off")
}
