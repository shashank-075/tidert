package summarytree

import (
	"math/rand"
	"testing"
)

func members(r *rand.Rand, n int) []Member {
	out := make([]Member, n)
	seq := uint64(0)
	for i := range out {
		seq += uint64(1 + r.Intn(3))
		out[i] = Member{Seq: seq, Bytes: 20 + r.Intn(2000)}
	}
	return out
}

func allNodes(sh Shape, size func(Span) int) func(Key) (int, bool) {
	costs := map[Key]int{}
	for _, l := range sh.Levels {
		for _, sp := range l {
			costs[sp.Key()] = size(sp)
		}
	}
	return func(k Key) (int, bool) { c, ok := costs[k]; return c, ok }
}

func TestBuild_BoundariesNeverMoveAsTheLogGrows(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	all := members(r, 3000)
	cfg := Config{BlockMessages: 20, BlockBytes: 12000, Fanout: 4}
	full := Build(all, cfg)
	for _, n := range []int{17, 400, 1999, 2500} {
		part := Build(all[:n], cfg)
		for li, level := range part.Levels {
			for i, sp := range level {
				if sp.Key() != full.Levels[li][i].Key() {
					t.Fatalf("with %d messages, node %d of level %d is %v; with all messages it is %v", n, i, li+1, sp.Key(), full.Levels[li][i].Key())
				}
			}
		}
	}
}

func TestBuild_ChildrenPartitionTheirParentInOrder(t *testing.T) {
	sh := Build(members(rand.New(rand.NewSource(2)), 5000), Config{BlockMessages: 10, Fanout: 3})
	for li := 1; li < len(sh.Levels); li++ {
		for _, sp := range sh.Levels[li] {
			kids := sp.Children
			if sh.Levels[li-1][kids[0]].From != sp.From || sh.Levels[li-1][kids[len(kids)-1]].To != sp.To {
				t.Fatalf("children of %v do not span it", sp.Key())
			}
			for j := 1; j < len(kids); j++ {
				if sh.Levels[li-1][kids[j]].First != sh.Levels[li-1][kids[j-1]].Last+1 {
					t.Fatalf("children of %v leave a gap or overlap", sp.Key())
				}
			}
		}
	}
}

func TestCut_EveryMessageIsRepresentedExactlyOnceUnderTheBudget(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	checked, multi := 0, 0
	defer func() {
		if checked < 150 || multi < 50 {
			t.Fatalf("only %d cuts checked, %d with several levels: the property was barely exercised", checked, multi)
		}
	}()
	for trial := 0; trial < 300; trial++ {
		ms := members(r, 50+r.Intn(4000))
		cfg := Config{BlockMessages: 5 + r.Intn(30), BlockBytes: 4000 + r.Intn(40000), Fanout: 2 + r.Intn(5)}
		sh := Build(ms, cfg)
		bounds := sh.Boundaries()
		if len(bounds) == 0 {
			continue
		}
		upTo := bounds[r.Intn(len(bounds))]
		cost := allNodes(sh, func(sp Span) int { return 200 + 50*sp.Level })
		budget := 200 + r.Intn(40000)
		pieces, ok := sh.Cut(upTo, budget, cost)
		if !ok {
			continue
		}
		used, next := 0, 0
		for _, p := range pieces {
			if p.Span.First != next {
				t.Fatalf("trial %d: the cut skips or repeats messages at index %d (piece starts at %d)", trial, next, p.Span.First)
			}
			next = p.Span.Last + 1
			used += p.Cost
		}
		if pieces[len(pieces)-1].Span.To != upTo {
			t.Fatalf("trial %d: the cut ends at %d, not at %d", trial, pieces[len(pieces)-1].Span.To, upTo)
		}
		if used > budget {
			t.Fatalf("trial %d: the cut costs %d over a budget of %d", trial, used, budget)
		}
		checked++
		levels := map[int]bool{}
		for _, p := range pieces {
			levels[p.Span.Level] = true
		}
		if len(levels) > 1 {
			multi++
		}
	}
}

func TestCut_RecentHistoryIsFinerThanOldHistory(t *testing.T) {
	sh := Build(members(rand.New(rand.NewSource(4)), 2000), Config{BlockMessages: 20, BlockBytes: 1 << 30, Fanout: 4})
	b := sh.Boundaries()
	cost := allNodes(sh, func(Span) int { return 1000 })
	pieces, ok := sh.Cut(b[len(b)-1], 12000, cost)
	if !ok {
		t.Fatal("no cut")
	}
	for i := 1; i < len(pieces); i++ {
		if pieces[i].Span.Level > pieces[i-1].Span.Level {
			t.Fatalf("piece %d is coarser (level %d) than an older one (level %d)", i, pieces[i].Span.Level, pieces[i-1].Span.Level)
		}
	}
	if pieces[len(pieces)-1].Span.Level != 1 {
		t.Fatal("the most recent part must be at the finest level the budget allows")
	}
	all, _ := sh.Cut(b[len(b)-1], 1<<30, cost)
	if len(all) != len(b) {
		t.Fatalf("with room for everything the cut must be every block: %d of %d", len(all), len(b))
	}
}

func TestCut_MissingNodesAreReplacedByFinerOnesOrRefused(t *testing.T) {
	sh := Build(members(rand.New(rand.NewSource(5)), 400), Config{BlockMessages: 20, BlockBytes: 1 << 30, Fanout: 4})
	b := sh.Boundaries()
	onlyBlocks := func(k Key) (int, bool) { return 100, k.Level == 1 }
	pieces, ok := sh.Cut(b[len(b)-1], 1<<30, onlyBlocks)
	if !ok || len(pieces) != len(b) {
		t.Fatal("with only the lowest level built, the cut is made of blocks")
	}
	missingOne := func(k Key) (int, bool) { return 100, !(k.Level == 1 && k.From == sh.Levels[0][3].From) }
	if p, ok := sh.Cut(b[len(b)-1], 1<<30, missingOne); ok {
		for _, x := range p {
			if x.Span.First <= sh.Levels[0][3].First && x.Span.Last >= sh.Levels[0][3].Last && x.Span.Level == 1 {
				t.Fatal("a block with no summary cannot be in the cut")
			}
		}
	}
	if _, ok := sh.Cut(b[len(b)-1], 50, onlyBlocks); ok {
		t.Fatal("a cut over the budget must be refused")
	}
}

func TestMissing_UpperNodesAreWrittenFromOriginalsUnlessTooLarge(t *testing.T) {
	ms := make([]Member, 160)
	for i := range ms {
		ms[i] = Member{Seq: uint64(i + 1), Bytes: 1000}
	}
	cfg := Config{BlockMessages: 20, BlockBytes: 1 << 30, Fanout: 4, InputBytes: 50000}
	sh := Build(ms, cfg)
	jobs := sh.Missing(func(Key) bool { return false }, cfg)
	for _, j := range jobs {
		if j.Span.Level == 2 {
			t.Fatal("a level-2 node of 80,000 bytes over a 50,000-byte input cannot be written before its children exist")
		}
		if j.Source != FromOriginals {
			t.Fatalf("level %d written from %s", j.Span.Level, j.Source)
		}
	}
	have := func(k Key) bool { return k.Level == 1 }
	jobs = sh.Missing(have, cfg)
	if len(jobs) != 2 || jobs[0].Source != FromChildren {
		t.Fatalf("once the blocks exist, the two level-2 nodes are written from them and say so: %+v", jobs)
	}
	cfg.InputBytes = 1 << 30
	for _, j := range sh.Missing(func(Key) bool { return false }, cfg) {
		if j.Source != FromOriginals {
			t.Fatal("every node that fits the summarizer's input is written from the original messages")
		}
	}
}
