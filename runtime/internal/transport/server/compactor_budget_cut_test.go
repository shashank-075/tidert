package server

import (
	"context"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/contextcompact"
)

func TestCompactor_ASummaryKeepsWhatTheBudgetLeavesRoomFor(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "budget-cut"
	seedWithApp(t, bus, sid, "app1", 12)

	fake := &fakeLLM{reply: "SUMMARY OF THE OLDER TURNS"}
	c := newContextCompactor(bus, appsWithBrain(), fake, discardLog())
	c.modelWindow = func(string) int { return 2_500_000 }

	snap := mustSnap(t, bus, sid)
	cfg, brain, _, _ := c.resolveContextConfig(context.Background(), snap.AppID, sid)
	want := contextcompact.SafeSplitIndexBudget(snap.Messages, 2, contextMessageBudget(cfg, brain, snap, c.modelWindow), brain.Model)
	if want <= 0 || want >= 10 {
		t.Fatalf("test setup: the budget cut is %d, want one between 1 and 9", want)
	}

	if err := c.CompactSession(context.Background(), sid, "summarize", 2); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	got := mustSnap(t, bus, sid).ContextCompaction
	if got == nil || got.Strategy != "summarize" {
		t.Fatalf("no summarize compaction: %+v", got)
	}
	if got.CutoffSeq != snap.Messages[want-1].Seq {
		t.Fatalf("cutoff = %d, want %d: the summary ignored the budget and dropped turns the window had room for", got.CutoffSeq, snap.Messages[want-1].Seq)
	}
}
