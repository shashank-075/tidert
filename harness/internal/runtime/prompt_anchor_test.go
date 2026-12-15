package runtime

import (
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

// The provider's count describes the request it read. Once pieces of that request have left the view (a compaction, a
// fitting, condensed tool results), it no longer describes the next one, and the measure never goes below the pieces
// left.
func TestPromptLedger_TheProvidersCountIsUsedOnlyWhileItsPiecesAreAllThere(t *testing.T) {
	l := &promptLedger{prior: DefaultMessageFramePrior}
	var msgs []sessionstore.Message
	for i := 1; i <= 40; i++ {
		msgs = append(msgs, sessionstore.Message{Seq: uint64(i), Role: "user", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: strings.Repeat("word ", 400)}}})
	}
	fixed := []promptPiece{textPiece("system prompt")}
	sent := l.measure(fixed, msgs)
	real := (sent.known + sent.unknown) / 4
	l.learn(sent, real)
	if got := l.measure(fixed, msgs).total(); got != real {
		t.Fatalf("the request the provider counted is measured at its count %d, got %d", real, got)
	}
	more := append(append([]sessionstore.Message(nil), msgs...), sessionstore.Message{Seq: 41, Role: "user", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: "and the deposit?"}}})
	if got := l.measure(fixed, more).total(); got <= real || got > real+len("and the deposit?\n")+l.frameNow() {
		t.Fatalf("one message more is the count plus that message, got %d for %d", got, real)
	}
	left := l.measure(fixed, msgs[34:])
	if left.hasAnchor || left.total() < real*6/40 {
		t.Fatalf("6 of the 40 messages are measured from their own pieces, never below their size: %d", left.total())
	}
}

func TestPromptLedger_ACountFarBelowTheTextIsNotTheSizeOfTheRequest(t *testing.T) {
	l := &promptLedger{prior: DefaultMessageFramePrior}
	var msgs []sessionstore.Message
	for i := 1; i <= 40; i++ {
		msgs = append(msgs, sessionstore.Message{Seq: uint64(i), Role: "user", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: strings.Repeat("word ", 400)}}})
	}
	sent := l.measure(nil, msgs)
	l.learn(sent, 20)
	if got := l.measure(nil, msgs).total(); got < sent.total() {
		t.Fatalf("a provider that reports 20 tokens for 80 KB hides the size of the conversation: %d, want %d", got, sent.total())
	}
	l.seed(sessionstore.SessionSnapshot{ContextProviderTokens: 20, ContextProviderSeq: 41}, msgs)
	if got := l.measure(nil, msgs).total(); got < sent.total() {
		t.Fatalf("the same after a restart: %d, want %d", got, sent.total())
	}
}
