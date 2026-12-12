package recall

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type treeNode struct {
	Lo, Hi   int
	Text     string
	Children []*treeNode
}

func loadTree(t *testing.T, dir string, ci, n int) [][]*treeNode {
	raw, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("conv%d-tree.json", ci)))
	if err != nil {
		t.Skip(err)
	}
	var lv [][]struct {
		Lo   int    `json:"lo"`
		Hi   int    `json:"hi"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &lv); err != nil {
		t.Fatal(err)
	}
	levels := make([][]*treeNode, len(lv))
	for li, l := range lv {
		for _, x := range l {
			levels[li] = append(levels[li], &treeNode{Lo: x.Lo, Hi: x.Hi, Text: x.Text})
		}
	}
	for li := 1; li < len(levels); li++ {
		for _, p := range levels[li] {
			for _, c := range levels[li-1] {
				if c.Lo >= p.Lo && c.Hi <= p.Hi {
					p.Children = append(p.Children, c)
				}
			}
		}
	}
	top := levels[len(levels)-1]
	if top[len(top)-1].Hi != n {
		t.Fatalf("conv %d: tree covers %d turns, corpus has %d", ci, top[len(top)-1].Hi, n)
	}
	return levels
}

func turnScores(ix *Index, q string, n int) []float64 {
	s := make([]float64, n)
	for _, h := range ix.Lexical(q, n) {
		s[h.Doc] = h.Score
	}
	return s
}

func cutView(levels [][]*treeNode, turns []string, score []float64, budget, recent int) string {
	cut := append([]*treeNode(nil), levels[len(levels)-1]...)
	n := len(turns)
	pinned := n - recent
	leafCost := func(x *treeNode) int {
		c := 0
		for i := x.Lo; i < x.Hi; i++ {
			c += benchToks(turns[i])
		}
		return c
	}
	expanded := map[*treeNode]bool{}
	used := 0
	for _, x := range cut {
		used += benchToks(x.Text)
	}
	for {
		var best *treeNode
		bestS := 0.0
		for _, x := range cut {
			if expanded[x] {
				continue
			}
			s := 0.0
			for i := x.Lo; i < x.Hi; i++ {
				s = max(s, score[i])
			}
			force := x.Hi > pinned
			if force {
				s = 1e18
			}
			if s > bestS {
				var delta int
				if x.Children != nil {
					for _, c := range x.Children {
						delta += benchToks(c.Text)
					}
				} else {
					delta = leafCost(x)
				}
				delta -= benchToks(x.Text)
				if used+delta <= budget || force {
					best, bestS = x, s
				}
			}
		}
		if best == nil {
			break
		}
		for i, x := range cut {
			if x != best {
				continue
			}
			if best.Children != nil {
				for _, c := range best.Children {
					used += benchToks(c.Text)
				}
				used -= benchToks(best.Text)
				cut = append(cut[:i], append(append([]*treeNode(nil), best.Children...), cut[i+1:]...)...)
			} else {
				used += leafCost(best) - benchToks(best.Text)
				expanded[best] = true
			}
			break
		}
	}
	var b strings.Builder
	for _, x := range cut {
		if expanded[x] {
			for i := x.Lo; i < x.Hi; i++ {
				b.WriteString(turns[i])
				b.WriteByte('\n')
			}
		} else {
			b.WriteString(x.Text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

type fused struct {
	us       []unit
	own, ctx *Index
}

func newFused(turns []string) fused {
	f := fused{us: passageUnitsCtxBytesBefore(turns, 800, 400), own: NewIndex(DefaultParams(), nil), ctx: NewIndex(DefaultParams(), nil)}
	for i, u := range f.us {
		f.own.Add(Doc{Seq: uint64(i + 1), Text: u.text})
		f.ctx.Add(Doc{Seq: uint64(i + 1), Text: u.index})
	}
	return f
}

func (f fused) fill(q string, room, beforeTurn int, b *strings.Builder) {
	used := 0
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
		b.WriteString(u.text)
		b.WriteByte('\n')
	}
}

func recentTail(turns []string, recent int) (string, int, int) {
	start := max(0, len(turns)-recent)
	var b strings.Builder
	c := 0
	for _, tx := range turns[start:] {
		b.WriteString(tx)
		b.WriteByte('\n')
		c += benchToks(tx)
	}
	return b.String(), c, start
}

func TestBenchTreeVsRecall(t *testing.T) {
	dir := os.Getenv("TIDE_BENCH_TREES")
	if dir == "" || os.Getenv("TIDE_BENCH_LOCOMO") == "" {
		t.Skip("TIDE_BENCH_TREES and TIDE_BENCH_LOCOMO")
	}
	cs := locomoCorpora(t)
	const recent = 40
	for _, budget := range []int{6400, 12800} {
		hits := map[string]int{}
		n := 0
		for ci, c := range cs {
			levels := loadTree(t, dir, ci, len(c.turns))
			ix := NewIndex(DefaultParams(), nil)
			for i, tx := range c.turns {
				ix.Add(Doc{Seq: uint64(i + 1), Text: tx})
			}
			f := newFused(c.turns)
			tail, tailCost, start := recentTail(c.turns, recent)
			topCost := 0
			var top strings.Builder
			for _, x := range levels[len(levels)-1] {
				top.WriteString(x.Text)
				top.WriteByte('\n')
				topCost += benchToks(x.Text)
			}
			for _, q := range c.qs {
				if !eligible(c, q) {
					continue
				}
				n++
				a := strings.ToLower(strings.TrimSpace(q.answer))
				views := map[string]string{}
				views["cut (paper)"] = cutView(levels, c.turns, turnScores(ix, q.question, len(c.turns)), budget, recent)
				var r strings.Builder
				f.fill(q.question, budget-tailCost, start, &r)
				views["recall + recent"] = r.String() + tail
				var h strings.Builder
				h.WriteString(top.String())
				f.fill(q.question, budget-tailCost-topCost, start, &h)
				views["top summaries + recall + recent"] = h.String() + tail
				for k, v := range views {
					if strings.Contains(strings.ToLower(v), a) {
						hits[k]++
					}
				}
			}
		}
		for _, k := range []string{"cut (paper)", "recall + recent", "top summaries + recall + recent"} {
			t.Logf("budget %5d %-34s answer in view %.2f%% (%d/%d)", budget, k, 100*float64(hits[k])/float64(n), hits[k], n)
		}
	}
}

func passageUnitsCtxBytesBefore(turns []string, maxBytes, ctxBytes int) []unit {
	prev := benchBeforeOnly
	benchBeforeOnly = true
	defer func() { benchBeforeOnly = prev }()
	return passageUnitsCtxBytes(turns, maxBytes, ctxBytes)
}
