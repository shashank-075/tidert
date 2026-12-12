package recall

import "unicode/utf8"

type Span struct {
	Start int
	End   int
}

func Split(text string, maxBytes int) []Span {
	if maxBytes <= 0 || len(text) <= maxBytes {
		if len(text) == 0 {
			return nil
		}
		return []Span{{0, len(text)}}
	}
	var out []Span
	start := 0
	for start < len(text) {
		for start < len(text) && isSpace(text[start]) {
			start++
		}
		if start >= len(text) {
			break
		}
		if len(text)-start <= maxBytes {
			out = append(out, Span{start, len(text)})
			break
		}
		end := cutPoint(text, start, start+maxBytes)
		out = append(out, Span{start, end})
		start = end
	}
	return out
}

func cutPoint(text string, start, limit int) int {
	min := start + (limit-start)/2
	if i := lastIndexIn(text, min, limit, "\n\n"); i > 0 {
		return i + 2
	}
	if i := lastIndexIn(text, min, limit, "\n"); i > 0 {
		return i + 1
	}
	best := -1
	for i := limit - 1; i >= min; i-- {
		c := text[i]
		if (c == '.' || c == '!' || c == '?' || c == ';') && i+1 < len(text) && isSpace(text[i+1]) {
			best = i + 1
			break
		}
	}
	if best > 0 {
		return best
	}
	for i := limit - 1; i >= min; i-- {
		if isSpace(text[i]) {
			return i + 1
		}
	}
	for limit > start && !utf8.RuneStart(text[limit]) {
		limit--
	}
	if limit == start {
		return start + 1
	}
	return limit
}

func lastIndexIn(text string, from, to int, sep string) int {
	for i := to - len(sep); i >= from; i-- {
		if text[i:i+len(sep)] == sep {
			return i
		}
	}
	return -1
}

func isSpace(c byte) bool { return c == ' ' || c == '\n' || c == '\t' || c == '\r' }
