package runtime_test

import (
	"context"
	"sync"
	"testing"

	runtimepkg "github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/turn"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
)

func TestRun_ContextIsSettledOnceAtTheEndOfTheTurn(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	record := func(kind string) func(string) {
		return func(string) {
			mu.Lock()
			calls = append(calls, kind)
			mu.Unlock()
		}
	}
	disp := &runtimepkg.StaticToolDispatcher{Outcomes: map[string]runtimepkg.ToolOutcome{
		"t": {Status: "completed", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: "ok"}}},
	}}
	e := &runtimepkg.Engine{
		Apps:     &stubApps{app: benchApp()},
		Sessions: newProjectingSessions("s-settle"),
		LLM: &stubLLM{responses: []*llm.ChatResponse{
			{ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "t"}}},
			{ToolCalls: []llm.ChatToolCall{{ID: "c2", Name: "t"}}},
			{Content: "done"},
		}},
		Dispatcher:    disp,
		Pool:          turn.NewPool(turn.PoolConfig{}),
		IDGen:         benchIDGen(),
		Logger:        discardLogger(),
		ContextTouch:  record("touch"),
		ContextSettle: record("settle"),
	}
	if _, err := e.Run(context.Background(), runtimepkg.TurnInput{AppID: "app-1", SessionID: "s-settle", UserID: "u"}); err != nil {
		t.Fatalf("run: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	settles := 0
	for _, c := range calls {
		if c == "settle" {
			settles++
		}
	}
	if settles != 1 || calls[len(calls)-1] != "settle" {
		t.Fatalf("want one settle, after every step of the turn; got %v", calls)
	}
	if len(calls) < 4 {
		t.Fatalf("want the steps of the turn to touch the context in the background; got %v", calls)
	}
}
