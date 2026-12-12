package sessionstore

import (
	"context"
	"testing"
	"time"
)

func nodeEvent(seq uint64, sid string, level int, from, to uint64, text string, version int) Event {
	return Event{Seq: seq, Type: EventContextNodeSummarized, SessionID: sid, TsUnixNano: time.Now().UnixNano(),
		TreeNode: &TreeNodePayload{Level: level, FromSeq: from, ToSeq: to, Messages: int(to - from + 1), Text: text, Source: TreeSourceOriginals, Version: version}}
}

func TestTree_NodesAreAppendOnlyAndSurviveCompactionAndRotation(t *testing.T) {
	paths := NewPaths(t.TempDir())
	sid := "sess-tree"
	events := setupSession(t, paths, sid, 40)
	extra := []Event{
		nodeEvent(41, sid, 1, 1, 20, "block one", 1),
		nodeEvent(42, sid, 1, 1, 20, "block one again", 1),
		nodeEvent(43, sid, 1, 21, 40, "block two", 1),
		nodeEvent(44, sid, 2, 1, 40, "both blocks", 1),
		nodeEvent(45, sid, 1, 1, 20, "block one, better method", 2),
		nodeEvent(46, sid, 1, 0, 20, "invalid", 1),
		nodeEvent(47, sid, 1, 30, 20, "invalid", 1),
		{Seq: 48, Type: EventContextCompacted, SessionID: sid, CtxCompact: &ContextCompactPayload{CutoffSeq: 38, Strategy: "summarize", Summary: "recap"}},
	}
	writeEventsTo(t, paths.EventsFile(sid), extra)
	state := buildStateFromEvents(append(events, extra...))

	before := state.Snapshot()
	if len(before.TreeNodes) != 4 {
		t.Fatalf("%d nodes, want 4 (duplicate and invalid ones ignored, a newer version kept)", len(before.TreeNodes))
	}
	Apply(state, &Event{Seq: 49, Type: EventContextNodeSummarized, SessionID: sid, TreeNode: &TreeNodePayload{Level: 1, FromSeq: 41, ToSeq: 45, Text: "later", Source: TreeSourceOriginals, Version: 1}})
	if len(before.TreeNodes) != 4 {
		t.Fatal("a snapshot taken earlier must not see nodes added after it")
	}

	c := NewCompactor(CompactorConfig{Paths: paths, MaxConcurrent: 1})
	if _, err := c.Compact(context.Background(), buildStateFromEvents(append(events, extra...)), CompactOptions{TruncateMode: TruncateSync}); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(paths, sid, LoadOptions{Mode: JSONLStrict})
	if err != nil {
		t.Fatal(err)
	}
	got := loaded.State.Snapshot().TreeNodes
	if len(got) != 4 || got[0].Text != "block one" || got[3].Text != "block one, better method" || got[3].Version != 2 {
		t.Fatalf("the tree did not survive a context compaction and a log rotation: %+v", got)
	}
	if !(Event{Type: EventContextNodeSummarized}).HiddenFromClient() {
		t.Fatal("tree nodes are context for the model, not messages for the client")
	}
}
