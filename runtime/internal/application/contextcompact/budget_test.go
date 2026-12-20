package contextcompact

import (
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func msg(seq uint64, role string, chars int) sessionstore.Message {
	return sessionstore.Message{Seq: seq, Role: role, Content: strings.Repeat("x", chars), Tokens: chars / 3}
}

func sumTokens(msgs []sessionstore.Message) int {
	total := 0
	for i := range msgs {
		total += msgs[i].Tokens
	}
	return total
}

func TestSafeSplitIndexBudget_DropsLargeRecentTail(t *testing.T) {
	msgs := []sessionstore.Message{
		msg(1, "user", 80),
		msg(2, "assistant", 4000),
		msg(3, "user", 80),
		msg(4, "assistant", 4000),
		msg(5, "user", 80),
		msg(6, "assistant", 4000),
	}
	countCut := SafeSplitIndex(msgs, 4)
	if countCut != 2 {
		t.Fatalf("count split = %d, want 2 (keep last 4)", countCut)
	}
	budgetCut := SafeSplitIndexBudget(msgs, 4, 1200, "gpt-4o")
	keptTokens := sumTokens(msgs[budgetCut:])
	keptCount := len(msgs) - budgetCut
	// Budget is the driver: it must keep fewer than the keepRecent=4 comfort
	// floor here (each msg ~1333 tokens > the 1200 budget). It keeps within
	// budget UNLESS a single most-recent message already exceeds it — that one
	// is kept anyway for continuity (the agent must see its latest action), so
	// the only allowed budget overrun is a lone last message.
	if keptTokens > 1300 && keptCount > 1 {
		t.Errorf("budget split kept %d tokens over %d messages, want within budget (cut=%d)", keptTokens, keptCount, budgetCut)
	}
	if budgetCut <= countCut {
		t.Errorf("budget split (cut=%d) should drop MORE than count split (cut=%d)", budgetCut, countCut)
	}
}

func TestSafeSplitIndexBudget_KeepsAtLeastOne(t *testing.T) {
	msgs := []sessionstore.Message{msg(1, "user", 100), msg(2, "assistant", 40000)}
	cut := SafeSplitIndexBudget(msgs, 1, 500, "gpt-4o")
	if cut >= len(msgs) {
		t.Fatalf("cut=%d stranded the whole conversation", cut)
	}
}

func TestSafeSplitIndexBudget_FallsBackToCount(t *testing.T) {
	msgs := []sessionstore.Message{msg(1, "u", 50), msg(2, "a", 50), msg(3, "u", 50), msg(4, "a", 50)}
	if SafeSplitIndexBudget(msgs, 2, 0, "gpt-4o") != SafeSplitIndex(msgs, 2) {
		t.Error("budget<=0 must equal the count split")
	}
}

func TestSafeSplitIndexBudget_NeverOrphansToolResult(t *testing.T) {
	call := sessionstore.Message{Seq: 2, Role: "assistant", Parts: []sessionstore.MessagePart{
		{Type: sessionstore.PartTypeToolCall, ToolCall: &sessionstore.ToolCallSpec{ID: "tc1"}},
	}}
	result := sessionstore.Message{Seq: 3, Role: "tool", ToolCallIDs: []string{"tc1"}, Tokens: 2666, Parts: []sessionstore.MessagePart{
		{Type: sessionstore.PartTypeToolResult, ToolResult: &sessionstore.ToolResultSpec{ToolCallID: "tc1", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: strings.Repeat("y", 8000)}}}},
	}}
	msgs := []sessionstore.Message{msg(1, "user", 50), call, result}
	cut := SafeSplitIndexBudget(msgs, 1, 200, "gpt-4o")
	if hasOrphanToolResult(msgs[cut:]) {
		t.Fatalf("budget split orphaned a tool result (cut=%d)", cut)
	}
}

func TestSized_AnOldToolResultWeighsWhatTheModelReads(t *testing.T) {
	var msgs []sessionstore.Message
	for i := range 6 {
		msgs = append(msgs, sessionstore.Message{Seq: uint64(i + 1), Role: "tool", Tokens: 5000, TokensModel: "gpt-4o", Parts: []sessionstore.MessagePart{{
			Type: sessionstore.PartTypeToolResult, ToolResult: &sessionstore.ToolResultSpec{ToolCallID: "c", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: strings.Repeat("word ", 5000)}}}}}})
	}
	out := Sized(msgs, nil, ResolveObsParams(ObsParams{KeepRecent: 2, MinChars: 1000, HeadChars: 400, TailChars: 400, ClearBatch: 1}), "gpt-4o")
	for i, m := range out {
		if old := i < 4; old && (m.Tokens < 100 || m.Tokens > 400) || !old && m.Tokens != 5000 {
			t.Errorf("message %d weighs %d tokens", i, m.Tokens)
		}
		if toolResultTextLen(m) != 25000 || msgs[i].Tokens != 5000 {
			t.Errorf("message %d: its text and the caller's messages stay as they are", i)
		}
	}
}
