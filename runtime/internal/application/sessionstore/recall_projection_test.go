package sessionstore

import (
	"context"
	"testing"
	"time"
)

func TestRecall_ABlockIsImmutableSurvivesRotationAndLeavesWithItsMessage(t *testing.T) {
	paths := NewPaths(t.TempDir())
	sid := "sess-recall"
	events := setupSession(t, paths, sid, 20)
	now := time.Now().UnixNano()
	extra := []Event{
		{Seq: 21, Type: EventContextRecalled, SessionID: sid, TsUnixNano: now, Recall: &RecallPayload{TargetSeq: 17, Text: "<recalled>A</recalled>", Seqs: []uint64{1}}},
		{Seq: 22, Type: EventContextRecalled, SessionID: sid, TsUnixNano: now, Recall: &RecallPayload{TargetSeq: 17, Text: "<recalled>B</recalled>"}},
		{Seq: 23, Type: EventContextRecalled, SessionID: sid, TsUnixNano: now, Recall: &RecallPayload{TargetSeq: 5, Text: "<recalled>old</recalled>"}},
	}
	writeEventsTo(t, paths.EventsFile(sid), extra)
	events = append(events, extra...)
	state := buildStateFromEvents(events)
	if r, ok := RecallFor(state.Snapshot().Recalls, 17); !ok || r.Text != "<recalled>A</recalled>" {
		t.Fatalf("the first block for a message must win and never change: %+v", r)
	}

	c := NewCompactor(CompactorConfig{Paths: paths, MaxConcurrent: 1})
	if _, err := c.Compact(context.Background(), state, CompactOptions{TruncateMode: TruncateSync}); err != nil {
		t.Fatalf("compact: %v", err)
	}
	loaded, err := Load(paths, sid, LoadOptions{Mode: JSONLStrict})
	if err != nil {
		t.Fatal(err)
	}
	snap := loaded.State.Snapshot()
	if r, ok := RecallFor(snap.Recalls, 17); !ok || r.Text != "<recalled>A</recalled>" || len(r.Seqs) != 1 {
		t.Fatalf("the block did not survive log rotation and reload: %+v", snap.Recalls)
	}

	cut := Event{Seq: loaded.State.LastSeq + 1, Type: EventContextCompacted, SessionID: sid, TsUnixNano: now,
		CtxCompact: &ContextCompactPayload{CutoffSeq: 10, Strategy: "summarize", Summary: "recap"}}
	Apply(loaded.State, &cut)
	snap = loaded.State.Snapshot()
	if _, ok := RecallFor(snap.Recalls, 5); ok {
		t.Fatal("a block whose message left the view must leave with it")
	}
	if _, ok := RecallFor(snap.Recalls, 17); !ok {
		t.Fatal("a block whose message is still in view must stay")
	}
	if !(Event{Type: EventContextRecalled}).HiddenFromClient() {
		t.Fatal("recalled blocks are context for the model, not messages for the client")
	}
}
