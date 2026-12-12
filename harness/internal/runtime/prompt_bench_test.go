package runtime

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/adapter"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

func benchSnapshot(n int) sessionstore.SessionSnapshot {
	body := strings.Repeat("a line of a long running conversation about orders and invoices ", 8)
	msgs := make([]sessionstore.Message, n)
	for i := range msgs {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		text := fmt.Sprintf("%d %s", i, body)
		msgs[i] = sessionstore.Message{Seq: uint64(i + 1), Role: role, Content: text,
			Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: text}}}
	}
	return sessionstore.SessionSnapshot{SessionID: "bench", AppID: "bench-app", Messages: msgs}
}

type benchCounter struct{}

func (benchCounter) CountTexts(_ context.Context, _, _, _ string, texts []string) ([]int, error) {
	out := make([]int, len(texts))
	for i, t := range texts {
		out[i] = len(t) / 4
	}
	return out, nil
}

func benchEngine() *Engine {
	return &Engine{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		ModelWindowLookup: func(string) int { return 10_000_000 },
		PromptCounter:     benchCounter{},
	}
}

func BenchmarkPrompt_BuildOnly(b *testing.B) {
	for _, n := range []int{2_000, 10_000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) { benchBuild(b, n) })
	}
}

func BenchmarkPrompt_PrepareWithExactCount(b *testing.B) {
	for _, n := range []int{2_000, 10_000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) { benchPrepare(b, n) })
	}
}

func benchBuild(b *testing.B, n int) {
	e := benchEngine()
	snap := benchSnapshot(n)
	conv := adapter.NewConverter(adapter.Options{})
	brain := schema.Brain{Provider: "openai", Model: "bench-model"}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		_ = e.buildLLMMessages(context.Background(), conv, snap, "system prompt", "bench", brain, 0)
	}
}

func benchPrepare(b *testing.B, n int) {
	e := benchEngine()
	snap := benchSnapshot(n)
	conv := adapter.NewConverter(adapter.Options{})
	agent := &schema.Agent{ID: "main", Brain: schema.Brain{Provider: "openai", Model: "bench-model"}}
	in := TurnInput{AppID: "bench-app", SessionID: "bench"}
	var memo toolsPiece
	tools := []llm.ToolSpec{{Name: "search", Description: "search the web", Parameters: map[string]any{"type": "object"}}}
	keep, pressure := 8, 0
	pi := promptInput{conv: conv, systemPrompt: "system prompt", tools: tools, toolsMemo: &memo, keep: &keep, pressure: &pressure}
	if _, err := e.preparePrompt(context.Background(), in, agent, &snap, pi); err != nil {
		b.Fatal(err)
	}
	l := e.ledger("bench", "bench-model")
	m := l.measure(nil, e.viewMessages(snap, agent.Brain, 0))
	_ = e.countPieces(context.Background(), "bench", "openai", "bench-model", l, m.missing)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := e.preparePrompt(context.Background(), in, agent, &snap, pi); err != nil {
			b.Fatal(err)
		}
	}
}
