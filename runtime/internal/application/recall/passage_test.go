package recall

import (
	"strings"
	"testing"
)

func TestSplit_PassagesCoverTheTextInOrderWithinTheLimit(t *testing.T) {
	text := strings.Repeat("The invoice INV-4471 is due on Friday. ", 40) + "\n\n" + strings.Repeat("é", 300) + " end"
	spans := Split(text, 200)
	if len(spans) < 2 {
		t.Fatalf("got %d spans", len(spans))
	}
	prev := 0
	var b strings.Builder
	for _, s := range spans {
		if s.Start < prev || s.End <= s.Start || s.End-s.Start > 200 {
			t.Fatalf("bad span %+v after %d", s, prev)
		}
		b.WriteString(strings.TrimSpace(text[s.Start:s.End]))
		prev = s.End
	}
	if strings.ReplaceAll(b.String(), " ", "") != strings.ReplaceAll(strings.ReplaceAll(text, "\n", ""), " ", "") {
		t.Fatal("the passages lose or duplicate text")
	}
}

func TestSplit_AShortTextIsOnePassage(t *testing.T) {
	if s := Split("hello", 200); len(s) != 1 || s[0] != (Span{0, 5}) {
		t.Fatalf("got %+v", s)
	}
}
