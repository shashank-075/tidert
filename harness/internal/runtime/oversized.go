package runtime

import (
	"fmt"

	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/tokencount"
)

const maxMessageBytes = 100 * 1024

// snipOversizedMessages shortens every text longer than maxBytes, or holding more than maxTokens tokens of model.
func snipOversizedMessages(msgs []llm.ChatMessage, maxBytes, maxTokens int, model string) {
	snip := func(s string) string {
		if maxBytes > 0 {
			s = snipText(s, maxBytes)
		}
		if maxTokens > 0 && len(s) > maxTokens && tokencount.NearestCount(s, model) > maxTokens {
			s = snipTokens(s, maxTokens, model)
		}
		return s
	}
	for i := range msgs {
		msgs[i].Content = snip(msgs[i].Content)
		for j := range msgs[i].Parts {
			msgs[i].Parts[j].Text = snip(msgs[i].Parts[j].Text)
		}
	}
}

func snipTokens(s string, maxTokens int, model string) string {
	const markerRoom = 40
	side := (maxTokens - markerRoom) / 2
	head, tail := tokencount.Prefix(s, model, side), tokencount.Suffix(s, model, side)
	return head + snipMarker(len(s)-len(head)-len(tail)) + tail
}

func snipMarker(dropped int) string {
	return fmt.Sprintf("\n…[%d bytes truncated — oversized message clipped]…\n", dropped)
}

func snipText(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	const markerRoom = 80
	head := (maxBytes - markerRoom) / 2
	if head < 0 {
		head = 0
	}
	tail := maxBytes - markerRoom - head
	if tail < 0 {
		tail = 0
	}
	dropped := len(s) - head - tail
	return s[:head] +
		snipMarker(dropped) +
		s[len(s)-tail:]
}
