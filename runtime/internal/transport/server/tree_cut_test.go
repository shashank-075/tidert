package server

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var pieceRe = regexp.MustCompile(`\[messages seq (\d+) to (\d+)\]`)

func TestTreeCut_CompactionUsesTheTreeWithoutAModelCallAndCoversEveryMessageOnce(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "tree-cut"
	seedWithApp(t, bus, sid, "app1", 90)
	f := &fakeSpanSummarizer{}
	b := newTreeBuilder(bus, f.fn, discardLog(), treeTestSettings(), 2)
	defer b.Stop()
	b.Touch(sid, "")
	waitTree(t, bus, sid, 5)

	model := &fakeLLM{reply: "SUMMARY FROM THE MODEL"}
	c := newContextCompactor(bus, appsWithBrain(), model, discardLog())
	c.tree, c.treeShare = b, 0.3
	if err := c.CompactSession(context.Background(), sid, "summarize", 2); err != nil {
		t.Fatal(err)
	}
	if model.calls != 0 {
		t.Fatalf("the compaction called the model %d times although the tree was ready", model.calls)
	}
	snap := mustSnap(t, bus, sid)
	cc := snap.ContextCompaction
	full, _ := bus.Transcript(sid)
	if cc == nil || cc.CutoffSeq != full[79].Seq {
		t.Fatalf("the cut must end on the last closed block, message 80 (seq %d); got %+v", full[79].Seq, cc)
	}
	if strings.Contains(cc.Summary, "SUMMARY FROM THE MODEL") {
		t.Fatal("the recap must come from the tree")
	}
	covered := map[uint64]int{}
	for _, m := range pieceRe.FindAllStringSubmatch(cc.Summary, -1) {
		from, _ := strconv.ParseUint(m[1], 10, 64)
		to, _ := strconv.ParseUint(m[2], 10, 64)
		for _, msg := range full {
			if msg.Seq >= from && msg.Seq <= to {
				covered[msg.Seq]++
			}
		}
	}
	for _, msg := range full {
		inView := false
		for _, v := range snap.Messages {
			if v.Seq == msg.Seq {
				inView = true
			}
		}
		n := covered[msg.Seq]
		if inView {
			n++
		}
		if n != 1 {
			t.Fatalf("message seq %d is represented %d times (in the cut %d, verbatim %v)", msg.Seq, n, covered[msg.Seq], inView)
		}
	}
}

func TestTreeCut_WithoutATreeCompactionWorksAsBefore(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "tree-cut-cold"
	seedWithApp(t, bus, sid, "app1", 12)
	b := newTreeBuilder(bus, (&fakeSpanSummarizer{}).fn, discardLog(), treeTestSettings(), 1)
	defer b.Stop()
	model := &fakeLLM{reply: "SUMMARY FROM THE MODEL"}
	c := newContextCompactor(bus, appsWithBrain(), model, discardLog())
	c.tree, c.treeShare = b, 0.3
	if err := c.CompactSession(context.Background(), sid, "summarize", 2); err != nil {
		t.Fatal(err)
	}
	if model.calls == 0 || !strings.Contains(mustSnap(t, bus, sid).ContextCompaction.Summary, "SUMMARY FROM THE MODEL") {
		t.Fatal("with no tree yet, compaction must fall back to the summary it always made")
	}
}

func TestTreeCut_ACutNeverStopsBeforeAnEarlierCompaction(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "tree-cut-floor"
	seedWithApp(t, bus, sid, "app1", 90)
	full, _ := bus.Transcript(sid)
	model := &fakeLLM{reply: "SUMMARY FROM THE MODEL"}
	c := newContextCompactor(bus, appsWithBrain(), model, discardLog())
	if err := c.CompactSession(context.Background(), sid, "summarize", 2); err != nil {
		t.Fatal(err)
	}
	prev := mustSnap(t, bus, sid).ContextCompaction.CutoffSeq
	if prev <= full[79].Seq {
		t.Skipf("test setup: the first compaction cut at %d, not past the last block (%d)", prev, full[79].Seq)
	}
	b := newTreeBuilder(bus, (&fakeSpanSummarizer{}).fn, discardLog(), treeTestSettings(), 2)
	defer b.Stop()
	b.Touch(sid, "")
	waitTree(t, bus, sid, 5)
	snap := mustSnap(t, bus, sid)
	if _, ok := b.cut(&snap, prev, 1<<20, "gpt-4o"); ok {
		t.Fatal("a cut ending before the previous cutoff would leave the messages between them represented nowhere")
	}
}
