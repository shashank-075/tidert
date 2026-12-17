package server

import (
	"context"
	"io"
	"log/slog"
	"testing"
)

func TestCompactor_NoEstimateOnSyncPath(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "sess-no-estimate"
	seedMessages(t, bus, sid, 8)

	c := newContextCompactor(bus, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := c.CompactSession(context.Background(), sid, "truncate", 2); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	snap := mustSnap(t, bus, sid)
	if snap.ContextCompaction == nil {
		t.Fatal("compaction must still record the cutoff marker")
	}
	if kept := messageTokens(snap.Messages, ""); snap.ContextTokens != 0 && snap.ContextTokens < kept {
		t.Fatalf("the occupancy gauge is either left alone or counts the kept messages and the recap (at least %d), never less: got %d", kept, snap.ContextTokens)
	}
}
