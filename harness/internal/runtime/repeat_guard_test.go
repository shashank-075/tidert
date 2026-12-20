package runtime

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime/turn"
	"github.com/tidert/tidert/runtime/pkg/harness/hooks"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

type countingDispatcher struct {
	calls  atomic.Int32
	answer func(n int32) string
}

func (c *countingDispatcher) Dispatch(_ context.Context, _ ToolInvocation) ToolOutcome {
	n := c.calls.Add(1)
	return ToolOutcome{Status: "completed", Parts: []sessionstore.MessagePart{{Type: "text", Text: c.answer(n)}}}
}

func repeatTurn(t *testing.T, d ToolDispatcher) (*Engine, *turn.Turn) {
	t.Helper()
	sink := &capturingSink{}
	e := &Engine{Sessions: sink, Hooks: staticHookSource{eng: hooks.New(nil, hooks.ActionDeps{Sink: sink})}, Dispatcher: d}
	tr, err := turn.New(turn.Options{SessionID: "s1", AppID: "a1", Pool: turn.NewPool(turn.PoolConfig{}), Sink: sink, IDGen: func() string { return "turn-1" }})
	if err != nil {
		t.Fatal(err)
	}
	return e, tr
}

func callOnce(e *Engine, tr *turn.Turn, tc llm.ChatToolCall) ToolOutcome {
	in := TurnInput{AppID: "a1", SessionID: "s1", UserID: "u1"}
	return e.dispatchToolsParallel(context.Background(), tr, in, nil, &schema.Agent{ID: "main"}, []llm.ChatToolCall{tc}, hooks.Payload{}, nil)[0]
}

func TestRepeatGuard_TheSameQueryWithTheSameAnswerStopsAfterThreeTimes(t *testing.T) {
	d := &countingDispatcher{answer: func(int32) string { return "no row" }}
	e, tr := repeatTurn(t, d)
	tc := llm.ChatToolCall{ID: "c", Name: "tasks.record_query", Arguments: map[string]any{"board": "Customer requests", "where": map[string]any{"E-mail ref": "gmail:"}}}
	for i := 0; i < 3; i++ {
		if o := callOnce(e, tr, tc); o.Status != "completed" {
			t.Fatalf("call %d must run: %+v", i+1, o)
		}
	}
	o := callOnce(e, tr, tc)
	if o.Status != "errored" || !strings.Contains(o.Error, "3 times") {
		t.Fatalf("the 4th identical call must be refused with a plain reason, got %+v", o)
	}
	if n := d.calls.Load(); n != 3 {
		t.Fatalf("the tool ran %d times, want 3", n)
	}
}

func TestRepeatGuard_ARepeatedCallWhoseAnswerChangesKeepsRunning(t *testing.T) {
	d := &countingDispatcher{answer: func(n int32) string { return "tests failing: " + string(rune('0'+n)) }}
	e, tr := repeatTurn(t, d)
	tc := llm.ChatToolCall{ID: "c", Name: "bash.run", Arguments: map[string]any{"command": "npm test"}}
	for i := 0; i < 6; i++ {
		if o := callOnce(e, tr, tc); o.Status != "completed" {
			t.Fatalf("a command whose output changes is legitimate to rerun, call %d: %+v", i+1, o)
		}
	}
}

func TestRepeatGuard_PollingToolsAreNeverStopped(t *testing.T) {
	d := &countingDispatcher{answer: func(int32) string { return "still running" }}
	e, tr := repeatTurn(t, d)
	tc := llm.ChatToolCall{ID: "c", Name: "context_builder.check_agent", Arguments: map[string]any{"id": "x"}}
	for i := 0; i < 6; i++ {
		if o := callOnce(e, tr, tc); o.Status != "completed" {
			t.Fatalf("polling must stay allowed, call %d: %+v", i+1, o)
		}
	}
}
