package messagenorm

import "strings"

// contentBlocks is content as a list of blocks, the shape it has when a part carries a cache marker or an image.
func contentBlocks(content any) []any {
	switch c := content.(type) {
	case string:
		if c == "" {
			return nil
		}
		return []any{map[string]any{"type": "text", "text": c}}
	case []any:
		return c
	case []map[string]any:
		out := make([]any, len(c))
		for i := range c {
			out[i] = c[i]
		}
		return out
	}
	return nil
}

// contentText is the text of content, whatever its shape.
func contentText(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	var b strings.Builder
	for _, blk := range contentBlocks(content) {
		if m, ok := blk.(map[string]any); ok {
			if t, _ := m["text"].(string); t != "" {
				if b.Len() > 0 {
					b.WriteString("\n\n")
				}
				b.WriteString(t)
			}
		}
	}
	return b.String()
}

// prefixContent puts text before content and keeps every block of it.
func prefixContent(text string, content any) any {
	if s, ok := content.(string); ok || content == nil {
		return text + s
	}
	return append(contentBlocks(text), contentBlocks(content)...)
}

// joinContent is a followed by b. Two strings give a string; otherwise the blocks of both are kept, markers included, so
// the prefix a provider has cached stays the same.
func joinContent(a, b any) any {
	as, aText := a.(string)
	bs, bText := b.(string)
	if aText && bText {
		return as + "\n\n" + bs
	}
	first, second := contentBlocks(a), contentBlocks(b)
	if len(first) == 0 {
		return b
	}
	if len(second) == 0 {
		return a
	}
	out := make([]any, 0, len(first)+len(second))
	out = append(out, first...)
	if m, ok := second[0].(map[string]any); ok {
		if t, isText := m["text"].(string); isText {
			spaced := make(map[string]any, len(m))
			for k, v := range m {
				spaced[k] = v
			}
			spaced["text"] = "\n\n" + t
			return append(append(out, spaced), second[1:]...)
		}
	}
	return append(out, second...)
}
