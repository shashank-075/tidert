package recall

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
)

type picker func(f fused, c corpus, q string, room, before int) []int

func pickFused(f fused, _ corpus, q string, room, before int) []int { return f.pick(q, room, before) }

func pickDiverse(perTurnWindow int, sessionCap int) picker {
	return func(f fused, c corpus, q string, room, before int) []int {
		used := 0
		var out []int
		perSession := map[string]int{}
		covered := map[int]bool{}
		ranked := Fuse(60, f.own.Lexical(q, len(f.us)), f.ctx.Lexical(q, len(f.us)))
		take := func(d int) bool {
			u := f.us[d]
			if u.turn >= before {
				return false
			}
			cost := benchToks(u.text)
			if used+cost > room {
				return false
			}
			used += cost
			out = append(out, d)
			return true
		}
		for pass := 0; pass < 2; pass++ {
			for _, h := range ranked {
				u := f.us[h.Doc]
				if covered[h.Doc] {
					continue
				}
				s := sessionOf(c.turns[u.turn])
				if pass == 0 && sessionCap > 0 && perSession[s] >= sessionCap {
					continue
				}
				near := false
				for d := h.Doc - perTurnWindow; d <= h.Doc+perTurnWindow && perTurnWindow > 0; d++ {
					if d != h.Doc && covered[d] {
						near = true
					}
				}
				if pass == 0 && near {
					continue
				}
				if take(h.Doc) {
					covered[h.Doc] = true
					perSession[s]++
				}
			}
		}
		sort.Ints(out)
		return out
	}
}

func pickMultiQuery(f fused, c corpus, q string, room, before int) []int {
	lists := [][]Hit{f.own.Lexical(q, len(f.us)), f.ctx.Lexical(q, len(f.us))}
	for _, part := range splitQuestion(q) {
		lists = append(lists, f.own.Lexical(part, len(f.us)))
	}
	used := 0
	var out []int
	for _, h := range Fuse(60, lists...) {
		u := f.us[h.Doc]
		if u.turn >= before {
			continue
		}
		cost := benchToks(u.text)
		if used+cost > room {
			continue
		}
		used += cost
		out = append(out, h.Doc)
	}
	sort.Ints(out)
	return out
}

func splitQuestion(q string) []string {
	var parts []string
	for _, sep := range []string{" and ", ", ", " or "} {
		if strings.Contains(q, sep) {
			for _, p := range strings.Split(q, sep) {
				if len(Words(p)) >= 2 {
					parts = append(parts, p)
				}
			}
			break
		}
	}
	return parts
}

func sessionOf(turn string) string {
	if i := strings.Index(turn, "]"); i > 0 {
		return turn[:i]
	}
	return ""
}

func TestBenchMultiHopEvidence(t *testing.T) {
	if os.Getenv("TIDE_BENCH_LOCOMO") == "" {
		t.Skip()
	}
	cs := locomoCorpora(t)
	budget, recent := 6400, 40
	if v := os.Getenv("TIDE_BENCH_BUDGET"); v != "" {
		fmt.Sscan(v, &budget)
	}
	variants := []struct {
		name string
		p    picker
	}{
		{"fused (run)", pickFused},
		{"diverse neighbours 1", pickDiverse(1, 0)},
		{"diverse neighbours 2", pickDiverse(2, 0)},
		{"session cap 3", pickDiverse(0, 3)},
		{"session cap 5", pickDiverse(0, 5)},
		{"cap 4 + neighbours 1", pickDiverse(1, 4)},
		{"multi-query", pickMultiQuery},
	}
	for _, v := range variants {
		all := map[string][2]int{}
		for _, c := range cs {
			f := newFused(c.turns)
			start := max(0, len(c.turns)-recent)
			tailCost := 0
			for _, tx := range c.turns[start:] {
				tailCost += benchToks(tx)
			}
			for _, q := range c.qs {
				if len(q.gold) == 0 {
					continue
				}
				in := map[int]bool{}
				for i := start; i < len(c.turns); i++ {
					in[i] = true
				}
				for _, d := range v.p(f, c, q.question, budget-tailCost, start) {
					in[f.us[d].turn] = true
				}
				ok := true
				for _, g := range q.gold {
					if !in[g] {
						ok = false
					}
				}
				for _, k := range []string{q.kind, "all"} {
					x := all[k]
					x[1]++
					if ok {
						x[0]++
					}
					all[k] = x
				}
			}
		}
		pct := func(k string) float64 { return 100 * float64(all[k][0]) / float64(all[k][1]) }
		t.Logf("%-24s all evidence: multi-hop %.1f  temporal %.1f  open %.1f  single %.1f  | all %.1f", v.name, pct("1"), pct("2"), pct("3"), pct("4"), pct("all"))
	}
}
