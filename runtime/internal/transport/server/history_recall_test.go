package server

import (
	"context"
	"strings"
	"testing"
)

func TestHistoryRecall_TheLogStillHoldsWhatACompactionTookOutOfView(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "history-recall"
	seedWithApp(t, bus, sid, "app1", 12)

	c := newContextCompactor(bus, appsWithBrain(), &fakeLLM{reply: "SUMMARY"}, discardLog())
	if err := c.CompactSession(context.Background(), sid, "summarize", 2); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	snap := mustSnap(t, bus, sid)
	if snap.ContextCompaction == nil || len(snap.Messages) >= 12 {
		t.Fatalf("test setup: nothing was compacted")
	}
	full, err := bus.Transcript(sid)
	if err != nil {
		t.Fatalf("Transcript: %v", err)
	}
	if len(full) != 12 || !strings.Contains(full[0].Content, "message number 1 ") {
		t.Fatalf("the full history must stay readable after compaction: got %d messages", len(full))
	}
}
