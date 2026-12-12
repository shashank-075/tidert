package recall

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"
)

func (f fused) pick(q string, room, beforeTurn int) []int {
	used := 0
	var out []int
	for _, h := range Fuse(60, f.own.Lexical(q, len(f.us)), f.ctx.Lexical(q, len(f.us))) {
		u := f.us[h.Doc]
		if u.turn >= beforeTurn {
			continue
		}
		c := benchToks(u.text)
		if used+c > room {
			continue
		}
		used += c
		out = append(out, h.Doc)
	}
	sort.Ints(out)
	return out
}

func TestBenchDumpViews(t *testing.T) {
	out := os.Getenv("TIDE_BENCH_DUMP")
	if out == "" {
		t.Skip("TIDE_BENCH_DUMP")
	}
	convs := loadLocomo(t)
	cs := locomoCorpora(t)
	const budget, recent = 6400, 40
	fh, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	enc := json.NewEncoder(fh)
	for ci := 0; ci < 3; ci++ {
		c := cs[ci]
		f := newFused(c.turns)
		start := max(0, len(c.turns)-recent)
		tailCost := 0
		for _, tx := range c.turns[start:] {
			tailCost += benchToks(tx)
		}
		for qi, q := range c.qs {
			var b strings.Builder
			used := tailCost
			for _, d := range f.pick(q.question, budget-tailCost, start) {
				b.WriteString(f.us[d].text)
				b.WriteByte('\n')
				used += benchToks(f.us[d].text)
			}
			for _, tx := range c.turns[start:] {
				b.WriteString(tx)
				b.WriteByte('\n')
			}
			if err := enc.Encode(map[string]any{"conv": convs[ci].id, "index": qi, "category": q.kind, "question": q.question, "gold": q.answer, "view": strings.TrimRight(b.String(), "\n"), "tokens": used}); err != nil {
				t.Fatal(err)
			}
		}
	}
}
