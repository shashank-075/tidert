package runtime

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime/turn"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

type capturingSessions struct {
	mu     sync.Mutex
	events []sessionstore.Event
}

func (c *capturingSessions) State(string) (*sessionstore.SessionState, error) { return nil, nil }

func (c *capturingSessions) AppendDurable(_ context.Context, ev sessionstore.Event) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
	return uint64(len(c.events)), nil
}

func (c *capturingSessions) Append(_ context.Context, ev sessionstore.Event) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
	return uint64(len(c.events)), nil
}

func TestEmitToolCallStreamDeltas_NameThenGrowingTokens(t *testing.T) {
	cap := &capturingSessions{}
	e := &Engine{Sessions: cap}
	tr := &turn.Turn{ID: "corr"}
	in := TurnInput{SessionID: "s", AppID: "a", UserID: "u"}
	live := map[int]*liveToolCall{}

	e.emitToolCallStreamDeltas(context.Background(), tr, in, live, []llm.ChatToolCallDelta{
		{Index: 0, ID: "call_1", Name: "filesystem.write", ArgsChars: 8, Args: `{"path":`},
	}, 12, "gpt-4o")

	e.emitToolCallStreamDeltas(context.Background(), tr, in, live, []llm.ChatToolCallDelta{
		{Index: 0, ArgsChars: 400, Args: strings.Repeat("a word ", 60)},
	}, 120, "gpt-4o")

	cap.mu.Lock()
	defer cap.mu.Unlock()
	if len(cap.events) != 2 {
		t.Fatalf("expected 2 streaming events, got %d", len(cap.events))
	}
	first, last := cap.events[0].Tool, cap.events[1].Tool
	if first == nil || first.Status != "streaming" ||
		first.Name != "filesystem.write" || first.CallID != "call_1" {
		t.Fatalf("first streaming event wrong: %+v", first)
	}
	if last.CallID != "call_1" || last.Name != "filesystem.write" {
		t.Fatalf("id/name not carried onto later frame: %+v", last)
	}
	if last.LiveTokens <= first.LiveTokens {
		t.Fatalf("token counter did not grow: %d -> %d", first.LiveTokens, last.LiveTokens)
	}

	if cap.events[0].LiveOutputTokens != 12 || cap.events[1].LiveOutputTokens != 120 {
		t.Fatalf("LiveOutputTokens not carried: %d, %d (want 12, 120)",
			cap.events[0].LiveOutputTokens, cap.events[1].LiveOutputTokens)
	}
}

func TestEmitToolCallStreamDeltas_NoEmitUntilID(t *testing.T) {
	cap := &capturingSessions{}
	e := &Engine{Sessions: cap}
	live := map[int]*liveToolCall{}
	e.emitToolCallStreamDeltas(context.Background(), &turn.Turn{ID: "c"},
		TurnInput{SessionID: "s", AppID: "a"}, live,
		[]llm.ChatToolCallDelta{{Index: 0, ArgsChars: 50}}, 12, "gpt-4o")
	if len(cap.events) != 0 {
		t.Fatalf("must not emit before the call id is known, got %d", len(cap.events))
	}
}
