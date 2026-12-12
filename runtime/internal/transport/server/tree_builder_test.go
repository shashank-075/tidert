package server

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/summarytree"
)

type fakeSpanSummarizer struct {
	mu    sync.Mutex
	calls []string
	delay time.Duration
}

var seqRe = regexp.MustCompile(`\[seq (\d+)`)

func (f *fakeSpanSummarizer) fn(ctx context.Context, sid, jwt, system, user string, maxTokens int) (string, string, error) {
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return "", "", ctx.Err()
		}
	}
	f.mu.Lock()
	f.calls = append(f.calls, system+"\n---\n"+user)
	f.mu.Unlock()
	seqs := seqRe.FindAllStringSubmatch(user, -1)
	if len(seqs) == 0 {
		return "summary of children: " + strconv.Itoa(strings.Count(user, "summary")), "fake-model", nil
	}
	return fmt.Sprintf("summary of seq %s to %s", seqs[0][1], seqs[len(seqs)-1][1]), "fake-model", nil
}

func seedTreeSession(t *testing.T, bus *sessionstore.Bus, sid string, n int) []uint64 {
	t.Helper()
	ctx := context.Background()
	var seqs []uint64
	base := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	for i := 1; i <= n; i++ {
		role, typ := "user", sessionstore.EventUserMessage
		if i%2 == 0 {
			role, typ = "assistant", sessionstore.EventAssistantMessage
		}
		seq, err := bus.AppendDurable(ctx, sessionstore.Event{Type: typ, SessionID: sid, AppID: "app1", TsUnixNano: base.Add(time.Duration(i) * time.Hour).UnixNano(),
			Message: &sessionstore.MessagePayload{Role: role, Content: fmt.Sprintf("message %d about order %d", i, 1000+i)}})
		if err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, seq)
	}
	return seqs
}

func waitTree(t *testing.T, bus *sessionstore.Bus, sid string, want int) []sessionstore.TreeNode {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, _ := bus.State(sid)
		nodes := st.Snapshot().TreeNodes
		if len(nodes) >= want {
			return nodes
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d tree nodes after 10 s, want %d", len(nodes), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func treeTestSettings() treeSettings {
	s := treeSettingsFromEnv()
	s.shape = summarytree.Config{BlockMessages: 20, BlockBytes: 1 << 30, Fanout: 4, InputBytes: 1 << 30}
	return s
}

func TestTreeBuilder_EveryNodeIsWrittenFromExactlyTheOriginalMessagesOfItsRange(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "tree-originals"
	seqs := seedTreeSession(t, bus, sid, 90)
	f := &fakeSpanSummarizer{}
	b := newTreeBuilder(bus, f.fn, discardLog(), treeTestSettings(), 2)
	defer b.Stop()
	b.Touch(sid, "jwt")
	nodes := waitTree(t, bus, sid, 5)
	time.Sleep(100 * time.Millisecond)
	if st, _ := bus.State(sid); len(st.Snapshot().TreeNodes) != 5 {
		t.Fatalf("90 messages in blocks of 20 with a fan-out of 4 make 4 blocks and 1 parent, got %d nodes", len(st.Snapshot().TreeNodes))
	}
	for _, n := range nodes {
		if n.Source != sessionstore.TreeSourceOriginals || n.Version != treeDerivationVersion {
			t.Fatalf("node %+v", n)
		}
		want := fmt.Sprintf("summary of seq %d to %d", n.FromSeq, n.ToSeq)
		if n.Text != want {
			t.Fatalf("node %d-%d was written from %q, not from its own range", n.FromSeq, n.ToSeq, n.Text)
		}
	}
	for _, call := range f.calls {
		got := seqRe.FindAllStringSubmatch(call, -1)
		first, _ := strconv.Atoi(got[0][1])
		last, _ := strconv.Atoi(got[len(got)-1][1])
		inRange := 0
		for _, s := range seqs {
			if s >= uint64(first) && s <= uint64(last) {
				inRange++
			}
		}
		if len(got) != inRange {
			t.Fatalf("a summary of seq %d-%d was given %d messages, the range holds %d", first, last, len(got), inRange)
		}
		if !strings.Contains(call, "2026-03-") || !strings.Contains(call, "at most 120 words") && !strings.Contains(call, "at most 200 words") {
			t.Fatalf("each message must carry its date and the prompt its word limit:\n%.300s", call)
		}
	}
	if seqs[79] != nodes[len(nodes)-1].ToSeq && seqs[79] != nodes[3].ToSeq {
		t.Fatalf("the last closed block must end at message 80 (seq %d)", seqs[79])
	}

	calls := len(f.calls)
	b.Touch(sid, "jwt")
	time.Sleep(200 * time.Millisecond)
	if len(f.calls) != calls {
		t.Fatal("a node that exists is never written again")
	}
}

func TestTreeBuilder_ARangeTooLargeForTheSummarizerIsWrittenFromItsChildrenAndSaysSo(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "tree-children"
	seedTreeSession(t, bus, sid, 80)
	set := treeTestSettings()
	set.shape.InputBytes = 1000
	f := &fakeSpanSummarizer{}
	b := newTreeBuilder(bus, f.fn, discardLog(), set, 2)
	defer b.Stop()
	b.Touch(sid, "")
	nodes := waitTree(t, bus, sid, 5)
	var parent sessionstore.TreeNode
	for _, n := range nodes {
		if n.Level == 2 {
			parent = n
		}
	}
	if parent.Source != sessionstore.TreeSourceChildren || !strings.HasPrefix(parent.Text, "summary of children: 4") {
		t.Fatalf("the parent must be written from its 4 children and record it: %+v", parent)
	}
}

func TestTreeBuilder_ASlowSummarizerNeverDelaysTheCaller(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "tree-slow"
	seedTreeSession(t, bus, sid, 40)
	f := &fakeSpanSummarizer{delay: 2 * time.Second}
	b := newTreeBuilder(bus, f.fn, discardLog(), treeTestSettings(), 1)
	start := time.Now()
	for range 50 {
		b.Touch(sid, "")
	}
	if took := time.Since(start); took > 50*time.Millisecond {
		t.Fatalf("50 touches took %v while the summarizer is slow", took)
	}
	b.Stop()
}

func TestTreeBuilder_RangesAlreadyCompactedAreReadBackFromTheLog(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "tree-compacted"
	seqs := seedTreeSession(t, bus, sid, 40)
	if _, err := bus.AppendDurable(context.Background(), sessionstore.Event{Type: sessionstore.EventContextCompacted, SessionID: sid,
		CtxCompact: &sessionstore.ContextCompactPayload{CutoffSeq: seqs[29], Strategy: "summarize", Summary: "recap"}}); err != nil {
		t.Fatal(err)
	}
	f := &fakeSpanSummarizer{}
	b := newTreeBuilder(bus, f.fn, discardLog(), treeTestSettings(), 2)
	defer b.Stop()
	b.Touch(sid, "")
	nodes := waitTree(t, bus, sid, 2)
	if nodes[0].Text != fmt.Sprintf("summary of seq %d to %d", seqs[0], seqs[19]) {
		t.Fatalf("the first block, out of the context since the compaction, must be written from the log's originals: %q", nodes[0].Text)
	}
}
