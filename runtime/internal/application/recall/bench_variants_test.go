package recall

import (
	"strconv"
	"strings"
	"testing"
)

func lightStem(w string) string {
	if len(w) <= 3 {
		return w
	}
	for _, suf := range []string{"ingly", "edly", "ing", "ies", "ied", "ed", "es", "ly", "s"} {
		if strings.HasSuffix(w, suf) && len(w)-len(suf) >= 3 {
			base := w[:len(w)-len(suf)]
			if suf == "ies" || suf == "ied" {
				return base + "y"
			}
			if suf == "s" && strings.HasSuffix(base, "s") {
				return w
			}
			return base
		}
	}
	return w
}

func stemAnalyzer() Analyzer {
	return AnalyzerFunc(func(s string) []string {
		ws := Words(s)
		for i, w := range ws {
			ws[i] = lightStem(w)
		}
		return ws
	})
}

func skipFitView(recent, budget int, rank func(ix *Index, q string, n int) []Hit) viewFn {
	return func(ix *Index, c benchConv, q string) map[int]bool {
		n := len(c.texts)
		keep := map[int]bool{}
		used := 0
		for i := max(n-recent, 0); i < n; i++ {
			keep[i] = true
			used += benchToks(c.texts[i])
		}
		for _, h := range rank(ix, q, n) {
			if keep[h.Doc] {
				continue
			}
			cost := benchToks(c.texts[h.Doc])
			if used+cost > budget {
				continue
			}
			used += cost
			keep[h.Doc] = true
		}
		return keep
	}
}

func TestBenchLocomo_Variants(t *testing.T) {
	convs := loadLocomo(t)
	runLocomo(t, "bm25 skip-if-too-big", convs, plainIndex(nil), skipFitView(40, 6400, lexicalRank))
	runLocomo(t, "bm25 light stem", convs, plainIndex(stemAnalyzer()), ragView(40, 6400, lexicalRank))
	runLocomo(t, "bm25 stem + skip", convs, plainIndex(stemAnalyzer()), skipFitView(40, 6400, lexicalRank))
	runLocomo(t, "bm25 no recent window", convs, plainIndex(stemAnalyzer()), skipFitView(0, 6400, lexicalRank))
}

func contextIndex(a Analyzer, prev int) func(c benchConv) *Index {
	return func(c benchConv) *Index {
		ix := NewIndex(DefaultParams(), a)
		for i, s := range c.texts {
			text := s
			for j := 1; j <= prev && i-j >= 0; j++ {
				text = c.texts[i-j] + "\n" + text
			}
			ix.Add(Doc{Seq: uint64(i + 1), Text: text})
		}
		return ix
	}
}

func TestBenchLocomo_Context(t *testing.T) {
	convs := loadLocomo(t)
	for _, p := range []int{1, 2} {
		runLocomo(t, "stem + prev "+string(rune('0'+p)), convs, contextIndex(stemAnalyzer(), p), skipFitView(0, 6400, lexicalRank))
	}
	for _, b := range []float64{0.3, 0.5, 0.9} {
		bb := b
		build := func(c benchConv) *Index {
			ix := NewIndex(Params{K1: 1.2, B: bb}, stemAnalyzer())
			for i, s := range c.texts {
				ix.Add(Doc{Seq: uint64(i + 1), Text: s})
			}
			return ix
		}
		runLocomo(t, "stem b="+strings.TrimRight(strings.TrimRight(strconvF(bb), "0"), "."), convs, build, skipFitView(0, 6400, lexicalRank))
	}
}

func strconvF(f float64) string { return strings.TrimSpace(strings.Replace(fmtF(f), " ", "", -1)) }

func fmtF(f float64) string { return strconv.FormatFloat(f, 'f', 2, 64) }

func windowIndex(a Analyzer, prev, next int, p Params) func(c benchConv) *Index {
	return func(c benchConv) *Index {
		ix := NewIndex(p, a)
		for i := range c.texts {
			var parts []string
			for j := max(i-prev, 0); j <= min(i+next, len(c.texts)-1); j++ {
				parts = append(parts, c.texts[j])
			}
			ix.Add(Doc{Seq: uint64(i + 1), Text: strings.Join(parts, "\n")})
		}
		return ix
	}
}

func TestBenchLocomo_Window(t *testing.T) {
	convs := loadLocomo(t)
	p := Params{K1: 1.2, B: 0.5}
	for _, w := range [][2]int{{3, 0}, {4, 0}, {2, 1}, {3, 1}, {2, 2}} {
		runLocomo(t, "stem b.5 prev "+strconv.Itoa(w[0])+" next "+strconv.Itoa(w[1]), convs, windowIndex(stemAnalyzer(), w[0], w[1], p), skipFitView(0, 6400, lexicalRank))
	}
	fused := map[string]*Index{}
	rank := func(ix *Index, q string, n int) []Hit {
		return Fuse(60, ix.Lexical(q, n), fused[q].Lexical(q, n))
	}
	view := skipFitView(0, 6400, rank)
	turn := windowIndex(stemAnalyzer(), 0, 0, p)
	ctx := windowIndex(stemAnalyzer(), 2, 1, p)
	var full, qs int
	for _, c := range convs {
		a, b := turn(c), ctx(c)
		for _, qa := range c.qa {
			if qa.Category < 1 || qa.Category > 4 {
				continue
			}
			fused[qa.Question] = b
			all, _, tot := evidenceInView(c, qa, view(a, c, qa.Question))
			if tot == 0 {
				continue
			}
			qs++
			if all {
				full++
			}
		}
	}
	t.Logf("%-28s all evidence in view %.2f%% (%d/%d)", "fuse turn + window 2/1", 100*float64(full)/float64(qs), full, qs)
}
