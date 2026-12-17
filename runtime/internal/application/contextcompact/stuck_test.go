package contextcompact

import (
	"fmt"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

// A long conversation in production (2026-12-02 to 12-04) grew from 455 to 976 messages and past the model's
// 1,000,000-token window: every compaction logged « no compactable split (cut=0) », and every message then failed
// with « prompt is too long ». These two histories reproduce the two ways the split can land on 0.

// history builds `turns` turns of user, assistant with a tool call, tool result.
func history(turns, tokens int) []sessionstore.Message {
	var out []sessionstore.Message
	seq := uint64(0)
	add := func(m sessionstore.Message) { seq++; m.Seq = seq; m.Tokens = tokens; out = append(out, m) }
	for i := 0; i < turns; i++ {
		id := fmt.Sprintf("call_%d", i)
		add(sessionstore.Message{Role: "user", Content: "question"})
		add(sessionstore.Message{Role: "assistant", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeToolCall, ToolCall: &sessionstore.ToolCallSpec{ID: id, Name: "find"}}}})
		add(sessionstore.Message{Role: "tool", ToolCallIDs: []string{id}, Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeToolResult, ToolResult: &sessionstore.ToolResultSpec{ToolCallID: id}}}})
	}
	return out
}

func TestStuck_AnOrphanResultFromLongAgoDoesNotBlockEveryCut(t *testing.T) {
	msgs := history(100, 1000)
	// a result whose call is in no message at all (an approval answered after its turn was cancelled, a lost call)
	msgs[len(msgs)-30].Parts = append(msgs[len(msgs)-30].Parts, sessionstore.MessagePart{Type: sessionstore.PartTypeToolResult, ToolResult: &sessionstore.ToolResultSpec{ToolCallID: "call_gone"}})
	if cut := SafeSplitIndexBudget(msgs, 6, 30_000, "gpt-4o"); cut == 0 {
		t.Fatalf("cut = 0 on %d messages of %d tokens: one result whose call exists nowhere stops every compaction", len(msgs), sumTokens(msgs))
	}
}

func TestStuck_MessagesNotCountedYetStillGetCut(t *testing.T) {
	msgs := history(100, 0) // the counts come later, from the background recount
	for i := range msgs {
		msgs[i].Content = string(make([]byte, 4000))
	}
	if cut := SafeSplitIndexBudget(msgs, 6, 30_000, "gpt-4o"); cut == 0 {
		t.Fatalf("cut = 0 on %d messages whose tokens are not counted yet: nothing is ever cut", len(msgs))
	}
}

func TestStuck_APreparedSummaryAppliesDespiteAnOldOrphan(t *testing.T) {
	msgs := history(20, 1000)
	msgs[len(msgs)-1].Parts = append(msgs[len(msgs)-1].Parts, sessionstore.MessagePart{Type: sessionstore.PartTypeToolResult, ToolResult: &sessionstore.ToolResultSpec{ToolCallID: "call_gone"}})
	if _, dropped, ok := ApplyPrepared(msgs, msgs[29].Seq, "summary"); !ok || dropped != 30 {
		t.Fatalf("ApplyPrepared = dropped %d ok %v: a result whose call exists nowhere must not make the summary unusable", dropped, ok)
	}
	// a cut that separates a kept result from its dropped call is still refused
	if _, _, ok := ApplyPrepared(msgs, msgs[28].Seq, "summary"); ok {
		t.Fatal("a cut between a call (dropped) and its result (kept) must be refused")
	}
}
