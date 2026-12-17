package adapter

import (
	"context"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

type Converter struct {
	opts  Options
	cache map[uint64]converted
}

// converted is a message as it was read and what it became. The same message comes back shorter once its old tool result
// is condensed, or longer with a recall: it is converted again then.
type converted struct {
	from sessionstore.Message
	to   []llm.ChatMessage
}

func NewConverter(opts Options) *Converter {
	return &Converter{opts: opts, cache: make(map[uint64]converted)}
}

func (c *Converter) Convert(ctx context.Context, msgs []sessionstore.Message) []llm.ChatMessage {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]llm.ChatMessage, 0, len(msgs))
	for i := range msgs {
		m := msgs[i]
		if m.Seq != 0 {
			if cached, ok := c.cache[m.Seq]; ok && sameContent(&cached.from, &m) {
				out = append(out, cached.to...)
				continue
			}
		}
		conv := convertOne(ctx, m, c.opts)
		if m.Seq != 0 {
			c.cache[m.Seq] = converted{from: m, to: conv}
		}
		out = append(out, conv...)
	}
	return repairToolPairing(out, c.opts)
}

// sameContent compares what the conversion reads. The texts of an unchanged message are the same strings, which Go
// compares without reading them.
func sameContent(a, b *sessionstore.Message) bool {
	return a.Role == b.Role && a.Content == b.Content && a.Reasoning == b.Reasoning &&
		len(a.Attachments) == len(b.Attachments) && sameParts(a.Parts, b.Parts)
}

func sameParts(a, b []sessionstore.MessagePart) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := &a[i], &b[i]
		if x.Type != y.Type || x.Text != y.Text || x.URL != y.URL || x.Blob != y.Blob && (x.Blob == nil || y.Blob == nil || *x.Blob != *y.Blob) {
			return false
		}
		if x.ToolCall != y.ToolCall && (x.ToolCall == nil || y.ToolCall == nil || x.ToolCall.ID != y.ToolCall.ID) {
			return false
		}
		if x.ToolResult == y.ToolResult {
			continue
		}
		if x.ToolResult == nil || y.ToolResult == nil || x.ToolResult.ToolCallID != y.ToolResult.ToolCallID ||
			x.ToolResult.Error != y.ToolResult.Error || !sameParts(x.ToolResult.Parts, y.ToolResult.Parts) {
			return false
		}
	}
	return true
}
