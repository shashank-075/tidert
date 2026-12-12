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

func systemRecap(levels [][]*treeNode, boundary, budget int) (string, int) {
	var cover []*treeNode
	var add func(x *treeNode)
	add = func(x *treeNode) {
		switch {
		case x.Lo >= boundary:
		case x.Hi <= boundary:
			cover = append(cover, x)
		default:
			for _, c := range x.Children {
				add(c)
			}
		}
	}
	for _, x := range levels[len(levels)-1] {
		add(x)
	}
	used := 0
	for _, x := range cover {
		used += benchToks(x.Text)
	}
	for {
		best := -1
		for i, x := range cover {
			if len(x.Children) == 0 {
				continue
			}
			delta := -benchToks(x.Text)
			for _, c := range x.Children {
				delta += benchToks(c.Text)
			}
			if used+delta <= budget && (best < 0 || x.Lo > cover[best].Lo) {
				best = i
			}
		}
		if best < 0 {
			break
		}
		x := cover[best]
		used -= benchToks(x.Text)
		for _, c := range x.Children {
			used += benchToks(c.Text)
		}
		cover = append(cover[:best], append(append([]*treeNode(nil), x.Children...), cover[best+1:]...)...)
	}
	var b strings.Builder
	for _, x := range cover {
		b.WriteString(x.Text)
		b.WriteByte('\n')
	}
	return b.String(), used
}

func TestBenchDumpSystemViews(t *testing.T) {
	out, dir := os.Getenv("TIDE_BENCH_DUMP_SYSTEM"), os.Getenv("TIDE_BENCH_TREES")
	if out == "" || dir == "" {
		t.Skip("TIDE_BENCH_DUMP_SYSTEM and TIDE_BENCH_TREES")
	}
	convs := loadLocomo(t)
	cs := locomoCorpora(t)
	const budget, recent, recapShare = 6400, 40, 0.3
	fh, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	enc := json.NewEncoder(fh)
	for ci := 0; ci < 3; ci++ {
		c := cs[ci]
		levels := loadTree(t, dir, ci, len(c.turns))
		leaf := levels[0][0].Hi - levels[0][0].Lo
		boundary := (len(c.turns) - recent) / leaf * leaf
		recap, recapCost := systemRecap(levels, boundary, int(recapShare*budget))
		tailCost := 0
		for _, tx := range c.turns[boundary:] {
			tailCost += benchToks(tx)
		}
		f := newFused(c.turns)
		for qi, q := range c.qs {
			var b strings.Builder
			b.WriteString(recap)
			used := recapCost + tailCost
			for _, d := range f.pick(q.question, budget-used, boundary) {
				b.WriteString(f.us[d].text)
				b.WriteByte('\n')
				used += benchToks(f.us[d].text)
			}
			for _, tx := range c.turns[boundary:] {
				b.WriteString(tx)
				b.WriteByte('\n')
			}
			if err := enc.Encode(map[string]any{"conv": convs[ci].id, "index": qi, "category": q.kind, "question": q.question, "gold": q.answer, "view": strings.TrimRight(b.String(), "\n"), "tokens": used}); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("conv %d: %d turns, recap of turns 0-%d in %d tokens, recent %d turns in %d tokens", ci, len(c.turns), boundary, recapCost, len(c.turns)-boundary, tailCost)
	}
}
