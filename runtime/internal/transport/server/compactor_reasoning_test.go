package server

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/tokencount"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

type thinkingModel struct {
	needs int
	asked []int
}

func (m *thinkingModel) Chat(_ context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	m.asked = append(m.asked, *req.MaxTokens)
	if *req.MaxTokens < m.needs {
		return &llm.ChatResponse{Content: "", FinishReason: "length"}, nil
	}
	return &llm.ChatResponse{Content: "handoff summary", FinishReason: "stop"}, nil
}

func TestSummarizer_AReasoningModelGetsRoomToWriteTheSummary(t *testing.T) {
	dropped := []sessionstore.Message{{Role: "user", Content: "hello"}, {Role: "assistant", Content: "hi"}}
	for _, tc := range []struct {
		name  string
		needs int
		calls int
	}{
		{"thinking fits in the headroom", 8192, 1},
		{"thinking needs the retry", 12000, 2},
	} {
		m := &thinkingModel{needs: tc.needs}
		s := &llmSummarizer{client: m, brain: schema.Brain{Provider: "openai", Model: "kimi-k2.7-code"}, sessionID: "s1"}
		out, err := s.Summarize(context.Background(), dropped, 2048)
		if err != nil || out != "handoff summary" || len(m.asked) != tc.calls {
			t.Fatalf("%s: got %q err=%v asked=%v", tc.name, out, err, m.asked)
		}
	}
}

type inlineThinkingModel struct {
	replies []*llm.ChatResponse
	calls   int
}

func (m *inlineThinkingModel) Chat(_ context.Context, _ *llm.ChatRequest) (*llm.ChatResponse, error) {
	r := m.replies[m.calls]
	m.calls++
	return r, nil
}

func TestSummarizer_ReasoningWrittenInsideTheTextNeverBecomesTheSummary(t *testing.T) {
	dropped := []sessionstore.Message{{Role: "user", Content: "hello"}}
	brain := schema.Brain{Provider: "ollama", Model: "qwq"}

	m := &inlineThinkingModel{replies: []*llm.ChatResponse{
		{Content: "<think>The user said hello, I should keep that.</think>\nThe user greeted the assistant.", FinishReason: "stop"},
	}}
	out, err := (&llmSummarizer{client: m, brain: brain, sessionID: "s1"}).Summarize(context.Background(), dropped, 2048)
	if err != nil || out != "The user greeted the assistant." {
		t.Fatalf("only the answer is kept: %q %v", out, err)
	}

	m = &inlineThinkingModel{replies: []*llm.ChatResponse{
		{Content: "<Think>still reasoning when the limit hit", FinishReason: "length"},
		{Content: "<think>done</think>Recap: greeting.", FinishReason: "stop"},
	}}
	out, err = (&llmSummarizer{client: m, brain: brain, sessionID: "s1"}).Summarize(context.Background(), dropped, 2048)
	if err != nil || out != "Recap: greeting." || m.calls != 2 {
		t.Fatalf("a reasoning cut off by the limit counts as no answer and is retried: %q %v calls=%d", out, err, m.calls)
	}
}

type sizeRecordingModel struct{ sizes []int }

func (m *sizeRecordingModel) Chat(_ context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	n := *req.MaxTokens
	for _, msg := range req.Messages {
		n += tokencount.NearestCount(msg.Content, req.Model)
	}
	m.sizes = append(m.sizes, n)
	return &llm.ChatResponse{Content: "recap of the part"}, nil
}

func TestSummarize_ATranscriptTooLongForTheModelIsSummarizedInPieces(t *testing.T) {
	var dropped []sessionstore.Message
	for i := 0; i < 12; i++ {
		dropped = append(dropped, sessionstore.Message{Role: "user", Content: strings.Repeat("lorem ipsum ", 3000)})
	}
	m := &sizeRecordingModel{}
	s := &llmSummarizer{client: m, brain: schema.Brain{Provider: "openai", Model: "small"}, sessionID: "s1", window: 32000}
	out, err := s.Summarize(context.Background(), dropped, 1024)
	if err != nil || out != "recap of the part" {
		t.Fatalf("summarize: %q %v", out, err)
	}
	if len(m.sizes) < 2 {
		t.Fatalf("a transcript of %d characters for a 32000-token model is cut in pieces, got %d call(s)", 12*36000, len(m.sizes))
	}
	for _, n := range m.sizes {
		if n > 32000 {
			t.Errorf("a summary call of %d tokens, its answer included, does not fit a 32000-token window", n)
		}
	}

	m = &sizeRecordingModel{}
	if _, err := (&llmSummarizer{client: m, brain: schema.Brain{Provider: "openai", Model: "unknown"}, sessionID: "s1"}).Summarize(context.Background(), dropped, 1024); err != nil || len(m.sizes) != 1 {
		t.Fatalf("with no known window the transcript goes in one call, got %d %v", len(m.sizes), err)
	}
}

type strictSummaryModel struct {
	limit int
	sizes []int
}

func (m *strictSummaryModel) Chat(_ context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	n := 0
	for _, msg := range req.Messages {
		n += len(msg.Content)
	}
	m.sizes = append(m.sizes, n)
	if n > m.limit {
		return nil, errors.New("prompt is too long")
	}
	return &llm.ChatResponse{Content: "recap of the part"}, nil
}

func TestSummarize_ASummaryTheModelRefusesIsWrittenInSmallerPieces(t *testing.T) {
	var dropped []sessionstore.Message
	for range 12 {
		dropped = append(dropped, sessionstore.Message{Role: "user", Content: strings.Repeat("lorem ipsum ", 3000)})
	}
	m := &strictSummaryModel{limit: 150_000}
	s := &llmSummarizer{client: m, brain: schema.Brain{Provider: "openai", Model: "m"}, sessionID: "s1"}
	out, err := s.Summarize(context.Background(), dropped, 2048)
	if err != nil || out != "recap of the part" {
		t.Fatalf("the summary must be written in pieces the model takes: %q %v, calls of %v characters", out, err, m.sizes)
	}
}

func TestSummarize_ATreeNodeLongerThanTheWindowIsReadInPieces(t *testing.T) {
	user := strings.Repeat("lorem ipsum ", 36000)
	brain := schema.Brain{Provider: "openai", Model: "small"}
	m := &sizeRecordingModel{}
	out, err := (&llmSummarizer{client: m, brain: brain, sessionID: "s1", window: 32000}).completeFitting(context.Background(), "summarize", user, 400)
	if err != nil || out != "recap of the part" || len(m.sizes) < 2 {
		t.Fatalf("a long span is read in pieces: %q %v, %d call(s)", out, err, len(m.sizes))
	}
	for _, n := range m.sizes {
		if n > 32000 {
			t.Errorf("a call of %d tokens, its answer included, does not fit a 32000-token window", n)
		}
	}

	m = &sizeRecordingModel{}
	if _, err := (&llmSummarizer{client: m, brain: brain, sessionID: "s1", window: 1_000_000}).completeFitting(context.Background(), "summarize", user, 400); err != nil || len(m.sizes) != 1 {
		t.Fatalf("a span that fits is read in one call, got %d %v", len(m.sizes), err)
	}

	strict := &strictSummaryModel{limit: 150_000}
	if _, err := (&llmSummarizer{client: strict, brain: brain, sessionID: "s1"}).completeFitting(context.Background(), "summarize", user, 400); err != nil {
		t.Fatalf("a span the model refuses is read in smaller pieces: %v, calls of %v characters", err, strict.sizes)
	}
}
