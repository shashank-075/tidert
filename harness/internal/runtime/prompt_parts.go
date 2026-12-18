package runtime

import (
	"strings"

	"github.com/tidert/tidert/runtime/pkg/harness"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

// partsOf splits a measured request into what it is made of. Every piece is the count the measure itself used; a
// recall block and the text of a message that also calls tools are counted on their own, once, like any piece. The
// framing is what remains of the total once every piece is placed: measured when the total is the provider's count of
// the last request.
func (e *Engine) partsOf(sessionID string, l *promptLedger, fixed []promptPiece, system int, view []sessionstore.Message, recalls []sessionstore.RecallBlock, m promptMeasure) harness.ContextParts {
	var out harness.ContextParts
	var missing []promptPiece
	l.mu.Lock()
	cost := func(p promptPiece) int {
		if n, ok := l.count(p); ok {
			return l.weigh(n)
		}
		missing = append(missing, promptPiece{key: p.key, raw: p.text()})
		return l.uncounted(l.nearest(p.key, p.text()), p.key.size)
	}
	for i, p := range fixed {
		n := cost(p)
		if i < system {
			out.Instructions += n
			continue
		}
		out.Tools += n
		out.ToolList = append(out.ToolList, harness.ToolTokens{Name: toolName(p.raw), Tokens: n})
	}
	lastUser := -1
	for i := len(view) - 1; i >= 0; i-- {
		if view[i].Role == "user" && view[i].Seq > 0 {
			lastUser = i
			break
		}
	}
	for i := range view {
		msg := &view[i]
		p := messagePiece(msg)
		var whole int
		if i < len(l.memoKeys) && l.memoKeys[i] == p.key && l.memoTok[i] >= 0 {
			whole = l.weigh(int(l.memoTok[i]))
		} else {
			whole = cost(p)
		}
		out.Media += l.image * p.images
		recall := 0
		if msg.Seq > 0 {
			if r, ok := sessionstore.RecallFor(recalls, msg.Seq); ok && r.Text != "" {
				recall = min(cost(textPiece(r.Text)), whole)
			}
		}
		out.Recalls += recall
		own := whole - recall
		switch {
		case msg.Seq == 0 && msg.Role == "system":
			out.Summary += own
		case msg.Role == "user":
			out.User += own
			if i == lastUser {
				out.LastUser = own
			}
		case msg.Role == "tool":
			out.ToolResults += own
		case msg.Role == "assistant":
			if !callsTools(msg) {
				out.Assistant += own
				break
			}
			text := 0
			if t := spokenText(msg); t != "" {
				text = min(cost(textPiece(t)), own)
			}
			out.Assistant += text
			out.ToolCalls += own - text
		default:
			out.Instructions += own
		}
	}
	l.mu.Unlock()

	placed := out.Instructions + out.Tools + out.Summary + out.Recalls + out.User + out.Assistant + out.ToolCalls + out.ToolResults + out.Media
	out.Framing = max(m.total()-placed, 0)
	out.FramingMeasured = m.hasAnchor && m.total() >= placed
	out.Total = placed + out.Framing
	out.Exact = m.exact() && len(missing) == 0
	if len(missing) > 0 {
		e.countLater(sessionID, l.brain.Provider, l.brain.Model, l, missing)
	}
	return out
}

func toolName(raw string) string {
	name, _, _ := strings.Cut(raw, "\n")
	return name
}

func callsTools(m *sessionstore.Message) bool {
	for i := range m.Parts {
		if m.Parts[i].Type == sessionstore.PartTypeToolCall && m.Parts[i].ToolCall != nil {
			return true
		}
	}
	return false
}

// spokenText is the text of a message, without its tool calls, written the way messageText writes it.
func spokenText(m *sessionstore.Message) string {
	var b strings.Builder
	for i := range m.Parts {
		if p := &m.Parts[i]; p.Type == sessionstore.PartTypeText && p.Text != "" {
			b.WriteString(p.Text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}
