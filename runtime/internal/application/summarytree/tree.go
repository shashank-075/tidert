package summarytree

import "sort"

type Config struct {
	BlockMessages int
	BlockBytes    int
	Fanout        int
	InputBytes    int
}

func DefaultConfig() Config {
	return Config{BlockMessages: 20, BlockBytes: 24000, Fanout: 4, InputBytes: 400000}
}

func (c Config) Normalized() Config {
	d := DefaultConfig()
	if c.BlockMessages <= 0 {
		c.BlockMessages = d.BlockMessages
	}
	if c.BlockBytes <= 0 {
		c.BlockBytes = d.BlockBytes
	}
	if c.Fanout < 2 {
		c.Fanout = d.Fanout
	}
	if c.InputBytes <= 0 {
		c.InputBytes = d.InputBytes
	}
	return c
}

type Member struct {
	Seq   uint64
	Bytes int
}

type Span struct {
	Level    int
	From, To uint64
	First    int
	Last     int
	Bytes    int
	Children []int
}

type Shape struct {
	Members []Member
	Levels  [][]Span
	byFirst []map[int]int
}

func Build(members []Member, cfg Config) Shape {
	cfg = cfg.Normalized()
	sh := Shape{Members: members}
	var blocks []Span
	start, bytes := 0, 0
	for i, m := range members {
		bytes += m.Bytes
		if i-start+1 >= cfg.BlockMessages || bytes >= cfg.BlockBytes {
			blocks = append(blocks, Span{Level: 1, From: members[start].Seq, To: m.Seq, First: start, Last: i, Bytes: bytes})
			start, bytes = i+1, 0
		}
	}
	if len(blocks) == 0 {
		return sh
	}
	sh.Levels = append(sh.Levels, blocks)
	for prev := blocks; len(prev) >= cfg.Fanout; {
		var next []Span
		for i := 0; i+cfg.Fanout <= len(prev); i += cfg.Fanout {
			sp := Span{Level: prev[i].Level + 1, From: prev[i].From, To: prev[i+cfg.Fanout-1].To, First: prev[i].First, Last: prev[i+cfg.Fanout-1].Last}
			for j := i; j < i+cfg.Fanout; j++ {
				sp.Bytes += prev[j].Bytes
				sp.Children = append(sp.Children, j)
			}
			next = append(next, sp)
		}
		sh.Levels = append(sh.Levels, next)
		prev = next
	}
	sh.byFirst = make([]map[int]int, len(sh.Levels))
	for li, level := range sh.Levels {
		sh.byFirst[li] = make(map[int]int, len(level))
		for idx, sp := range level {
			sh.byFirst[li][sp.First] = idx
		}
	}
	return sh
}

type Key struct {
	Level    int
	From, To uint64
}

func (s Span) Key() Key { return Key{s.Level, s.From, s.To} }

type Job struct {
	Span   Span
	Source string
}

const (
	FromOriginals = "originals"
	FromChildren  = "children"
)

func (sh Shape) Missing(have func(Key) bool, cfg Config) []Job {
	cfg = cfg.Normalized()
	var jobs []Job
	for li, level := range sh.Levels {
		for _, sp := range level {
			if have(sp.Key()) {
				continue
			}
			if sp.Bytes <= cfg.InputBytes || li == 0 {
				jobs = append(jobs, Job{Span: sp, Source: FromOriginals})
				continue
			}
			ready := true
			for _, c := range sp.Children {
				if !have(sh.Levels[li-1][c].Key()) {
					ready = false
					break
				}
			}
			if ready {
				jobs = append(jobs, Job{Span: sp, Source: FromChildren})
			}
		}
	}
	return jobs
}

func (sh Shape) Boundaries() []uint64 {
	if len(sh.Levels) == 0 {
		return nil
	}
	out := make([]uint64, len(sh.Levels[0]))
	for i, b := range sh.Levels[0] {
		out[i] = b.To
	}
	return out
}

type Piece struct {
	Span Span
	Cost int
}

func (sh Shape) Cut(upTo uint64, budget int, cost func(Key) (int, bool)) ([]Piece, bool) {
	if len(sh.Levels) == 0 {
		return nil, false
	}
	type item struct {
		li, idx int
	}
	var cut []item
	pos := 0
	blocks := sh.Levels[0]
	for pos < len(blocks) && blocks[pos].To <= upTo {
		placed := false
		for li := len(sh.Levels) - 1; li >= 0 && !placed; li-- {
			idx, ok := sh.byFirst[li][blocks[pos].First]
			if !ok {
				continue
			}
			sp := sh.Levels[li][idx]
			if sp.To > upTo {
				continue
			}
			if _, has := cost(sp.Key()); !has {
				continue
			}
			cut = append(cut, item{li, idx})
			for pos < len(blocks) && blocks[pos].To <= sp.To {
				pos++
			}
			placed = true
		}
		if !placed {
			return nil, false
		}
	}
	if len(cut) == 0 || cut[len(cut)-1].li < 0 || sh.Levels[cut[len(cut)-1].li][cut[len(cut)-1].idx].To != upTo {
		return nil, false
	}
	costOf := func(it item) int {
		c, _ := cost(sh.Levels[it.li][it.idx].Key())
		return c
	}
	used := 0
	for _, it := range cut {
		used += costOf(it)
	}
	if used > budget {
		return nil, false
	}
	for {
		order := make([]int, len(cut))
		for i := range order {
			order[i] = i
		}
		sort.SliceStable(order, func(a, b int) bool {
			return sh.Levels[cut[order[a]].li][cut[order[a]].idx].To > sh.Levels[cut[order[b]].li][cut[order[b]].idx].To
		})
		refined := false
		for _, i := range order {
			it := cut[i]
			if it.li == 0 {
				continue
			}
			sp := sh.Levels[it.li][it.idx]
			var kids []item
			delta := -costOf(it)
			ok := true
			for _, c := range sp.Children {
				k := item{it.li - 1, c}
				kc, has := cost(sh.Levels[k.li][k.idx].Key())
				if !has {
					ok = false
					break
				}
				delta += kc
				kids = append(kids, k)
			}
			if !ok || used+delta > budget {
				continue
			}
			used += delta
			cut = append(cut[:i], append(kids, cut[i+1:]...)...)
			refined = true
			break
		}
		if !refined {
			break
		}
	}
	out := make([]Piece, len(cut))
	for i, it := range cut {
		out[i] = Piece{Span: sh.Levels[it.li][it.idx], Cost: costOf(it)}
	}
	return out, true
}
