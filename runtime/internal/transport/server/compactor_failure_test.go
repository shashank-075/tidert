package server

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

func TestCompactionFailure_NoMessageLeavesWhileTheRequestFits(t *testing.T) {
	g := newGainCase(t, "")
	g.llm.err = errors.New("overloaded")
	for range 4 {
		if err := g.c.CompactSession(byItself(true, 12_000), g.sid, "summarize", 2); err != nil {
			t.Fatal(err)
		}
	}
	snap := mustSnap(t, g.bus, g.sid)
	if snap.ContextCompaction != nil || snap.CompactionInflight || len(snap.Messages) != 12 {
		t.Fatalf("the conversation is whole: %+v, %d messages", snap.ContextCompaction, len(snap.Messages))
	}
	if n := g.llm.callCount(); n != 1 {
		t.Fatalf("a turn does not pay for the same outage at each step: %d calls", n)
	}
}

func TestCompactionFailure_WhatIsCutIsKeptInNotesThenSummarized(t *testing.T) {
	g := newGainCase(t, "")
	g.add(t, sessionstore.Event{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: "the artist never travels without her violin"}})
	g.add(t, sessionstore.Event{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant", Content: "noted"}})
	long := strings.Repeat("then ", 1500)
	for range 2 {
		g.add(t, sessionstore.Event{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: long}})
		g.add(t, sessionstore.Event{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant", Content: long}})
	}
	g.llm.err = errors.New("overloaded")
	if err := g.c.CompactSession(byItself(true, 19_000), g.sid, "summarize", 2); err != nil {
		t.Fatal(err)
	}
	cc := mustSnap(t, g.bus, g.sid).ContextCompaction
	if cc == nil || !cc.Recover || !strings.Contains(cc.Summary, "never travels without her violin") {
		t.Fatalf("a request that no longer fits is cut, and the model still reads what the user said: %+v", cc)
	}

	seen := &transcriptModel{reply: "KEY FACTS:\n- the violin"}
	g.c.llm = seen
	for range 2 {
		g.add(t, sessionstore.Event{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: long}})
		g.add(t, sessionstore.Event{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant", Content: long}})
	}
	if err := g.c.CompactSession(byItself(true, 19_000), g.sid, "summarize", 2); err != nil {
		t.Fatal(err)
	}
	cc = mustSnap(t, g.bus, g.sid).ContextCompaction
	if cc.Recover || !strings.Contains(seen.read.String(), "assistant: noted") || !strings.Contains(cc.Summary, "the violin") {
		t.Fatalf("the next summary is written from the messages cut during the outage too: recover %v, summary %q", cc.Recover, cc.Summary)
	}
}

type transcriptModel struct {
	read  strings.Builder
	reply string
}

func (m *transcriptModel) Chat(_ context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	m.read.WriteString(req.Messages[1].Content)
	return &llm.ChatResponse{Content: m.reply}, nil
}

type scriptedModel struct {
	answers []llm.ChatResponse
	asked   []string
}

func (m *scriptedModel) Chat(_ context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	m.asked = append(m.asked, req.Messages[1].Content)
	a := m.answers[min(len(m.asked), len(m.answers))-1]
	return &a, nil
}

func TestSummarize_AnAnswerCutAtTheLimitIsNeverARecap(t *testing.T) {
	cut := llm.ChatResponse{Content: "MISSION: the tour. KEY FA", FinishReason: "length"}
	whole := llm.ChatResponse{Content: "MISSION: the tour. KEY FACTS: violin", FinishReason: "stop"}
	brain := schema.Brain{Provider: "openai", Model: "m"}
	dropped := []sessionstore.Message{{Role: "user", Content: "hello"}}
	m := &scriptedModel{answers: []llm.ChatResponse{cut, cut, whole}}
	out, err := (&llmSummarizer{client: m, brain: brain}).Summarize(context.Background(), dropped, 1024)
	if err != nil || out != whole.Content || len(m.asked) != 3 || !strings.Contains(m.asked[2], "half as many words") {
		t.Fatalf("%q %v after %d calls", out, err, len(m.asked))
	}
	m = &scriptedModel{answers: []llm.ChatResponse{cut}}
	if out, err := (&llmSummarizer{client: m, brain: brain}).Summarize(context.Background(), dropped, 1024); err == nil {
		t.Fatalf("a recap without its end passed for a whole one: %q", out)
	}
}

func TestSummarize_AnEmptyPieceDoesNotEraseThoseBefore(t *testing.T) {
	var dropped []sessionstore.Message
	for range 6 {
		dropped = append(dropped, sessionstore.Message{Role: "user", Content: strings.Repeat("lorem ipsum ", 3000)})
	}
	m := &scriptedModel{answers: []llm.ChatResponse{{Content: "recap of the first part"}, {}, {Content: "recap of the end"}}}
	if out, err := (&llmSummarizer{client: m, brain: schema.Brain{Provider: "openai", Model: "m"}, window: 24_000}).Summarize(context.Background(), dropped, 1024); err == nil {
		t.Fatalf("the first part is lost and nobody knows: %q", out)
	}
}
