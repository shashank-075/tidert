package sessionstore

import "testing"

func TestContextCompactionsAreCountedAndKeptAcrossSnapshots(t *testing.T) {
	s := &SessionState{SessionID: "s"}
	for seq := uint64(1); seq <= 6; seq++ {
		Apply(s, &Event{Seq: seq, Type: EventUserMessage, SessionID: "s", Message: &MessagePayload{Role: "user", Content: "hi"}})
	}
	compacted := func(seq, cutoff uint64) {
		Apply(s, &Event{Seq: seq, Type: EventContextCompacted, SessionID: "s", CtxCompact: &ContextCompactPayload{CutoffSeq: cutoff, Summary: "recap"}})
	}
	compacted(7, 2)
	compacted(7, 2)
	compacted(8, 0)
	compacted(9, 1)
	if s.ContextCompactions != 1 {
		t.Fatalf("a replayed, empty or older compaction must not count: got %d, want 1", s.ContextCompactions)
	}
	compacted(10, 4)
	if s.ContextCompactions != 2 {
		t.Fatalf("got %d context compactions, want 2", s.ContextCompactions)
	}

	snap := s.Snapshot()
	fresh := &SessionState{}
	hydrateFromSnapshot(fresh, &snap)
	if fresh.ContextCompactions != 2 {
		t.Fatalf("restore lost the count: %d", fresh.ContextCompactions)
	}
	for _, format := range []SnapshotFormat{SnapshotJSON, SnapshotBinary} {
		dir := t.TempDir()
		if _, err := WriteSnapshotAtomic(dir, snap, format, false); err != nil {
			t.Fatalf("write (%d): %v", format, err)
		}
		got, _, err := ReadSnapshot(dir)
		if err != nil || got == nil || got.ContextCompactions != 2 {
			t.Fatalf("disk round-trip (%d): %+v, %v", format, got, err)
		}
	}
}
