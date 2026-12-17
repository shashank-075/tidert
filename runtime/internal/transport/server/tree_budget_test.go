package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/tokencount"
)

func TestTreeBudget_AfterACompactionTheRecapAndTheKeptMessagesFitTheTargetAndTheRecapUsesItsShare(t *testing.T) {
	const window, messages, share = 50_000, 200, 0.3
	bus := newCompactorTestBus(t)
	sid := "tree-budget"
	ctx := context.Background()
	base := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	body := strings.Repeat("the order of Halden Paper ships from gate B on Tuesday. ", 11)
	for i := 1; i <= messages; i++ {
		role, typ := "user", sessionstore.EventUserMessage
		if i%2 == 0 {
			role, typ = "assistant", sessionstore.EventAssistantMessage
		}
		if _, err := bus.AppendDurable(ctx, sessionstore.Event{Type: typ, SessionID: sid, AppID: "app1", TsUnixNano: base.Add(time.Duration(i) * time.Minute).UnixNano(),
			Message: &sessionstore.MessagePayload{Role: role, Content: fmt.Sprintf("message %d: %s", i, body)}}); err != nil {
			t.Fatal(err)
		}
	}
	node := func(ctx context.Context, sid, jwt, system, user string, maxTokens int) (string, string, error) {
		return strings.Repeat("a fact kept by the summary node. ", 60), "fake-model", nil
	}
	b := newTreeBuilder(bus, node, discardLog(), treeTestSettings(), 2)
	defer b.Stop()
	b.Touch(sid, "")
	waitTree(t, bus, sid, 12)

	model := &fakeLLM{reply: "SUMMARY FROM THE MODEL"}
	c := newContextCompactor(bus, appsWithBrain(), model, discardLog())
	c.modelWindow = func(string) int { return window }
	c.tree, c.treeShare = b, share
	before := mustSnap(t, bus, sid)
	total := contextBudgetAt(nil, appsWithBrain().app.Definition.Agents[0].Brain, before, c.modelWindow, 0, 0)
	recapRoom := int(float64(total) * share)
	if err := c.CompactSession(ctx, sid, "summarize", 2); err != nil {
		t.Fatal(err)
	}
	if model.calls != 0 {
		t.Fatal("the tree was ready, no model call is expected")
	}
	snap := mustSnap(t, bus, sid)
	recap := tokencount.NearestCount(snap.ContextCompaction.Summary, "gpt-4o")
	kept := 0
	block := 0
	for i := range snap.Messages {
		n := tokencount.NearestCount(snap.Messages[i].Content, "gpt-4o")
		kept += n
		block = max(block, n)
	}
	if recap > recapRoom {
		t.Fatalf("the recap takes %d tokens, more than its share of %d", recap, recapRoom)
	}
	if recap < recapRoom/2 {
		t.Fatalf("the recap takes %d tokens of the %d it may use: it is measured in the wrong unit", recap, recapRoom)
	}
	if slack := 20 * block; recap+kept > total+slack {
		t.Fatalf("after compaction the recap (%d) and the kept messages (%d) take %d tokens, above the target of %d by more than one block (%d)", recap, kept, recap+kept, total, slack)
	}
	t.Logf("target %d tokens: recap %d (room %d), kept messages %d", total, recap, recapRoom, kept)
}
