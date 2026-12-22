package channelhost

import (
	"strings"
	"unicode/utf16"
)

// splitText cuts a text into messages of at most limit UTF-16 units, the way platforms count, at the best break
// there is: a paragraph, a line, a word. It never cuts inside a character. A limit of 0 means none.
func splitText(text string, limit int) []string {
	text = strings.TrimSpace(text)
	var out []string
	for text != "" {
		end := prefix(text, limit)
		if end < len(text) {
			for _, sep := range []string{"\n\n", "\n", " "} {
				if i := strings.LastIndex(text[:end], sep); i > 0 {
					end = i
					break
				}
			}
		}
		if part := strings.TrimSpace(text[:end]); part != "" {
			out = append(out, part)
		}
		text = strings.TrimSpace(text[end:])
	}
	return out
}

// prefix is the length in bytes of the longest start of text that fits, at least one character.
func prefix(text string, limit int) int {
	if limit <= 0 {
		return len(text)
	}
	units := 0
	for i, r := range text {
		units += max(utf16.RuneLen(r), 1)
		if units > limit && i > 0 {
			return i
		}
	}
	return len(text)
}
