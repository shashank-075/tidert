package runtime

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime/turn"
	"github.com/tidert/tidert/runtime/pkg/harness/hooks"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

type capturingSink struct {
	SessionAccess
	mu     sync.Mutex
	events []sessionstore.Event
}

func (c *capturingSink) AppendDurable(_ context.Context, ev sessionstore.Event) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
	return uint64(len(c.events)), nil
}

func (c *capturingSink) Append(ctx context.Context, ev sessionstore.Event) (uint64, error) {
	return c.AppendDurable(ctx, ev)
}

type staticHookSource struct{ eng *hooks.Engine }

func (s staticHookSource) ForApp(string) *hooks.Engine           { return s.eng }
func (s staticHookSource) ForAgent(string, string) []schema.Hook { return nil }

// Reproduces the h01 hook-stress finding: a tool call rejected by a
// pre-dispatch guard (here: the active mode, standing in for any of
// beBlocks/gate.allowed/enforceGate - they all used to outcomes[i]+return
// before ever reaching a hook) must still be visible to a tool_end hook
// conditioned on tool_failed. Before the finishToolCall extraction, this
// path skipped fireHook(ToolEnd) entirely - a real turn confirmed a
// workdir-policy-rejected filesystem.write never fired h01's
// all_of(tool_name, tool_failed) hook despite the condition being true.
func TestDispatchToolsParallel_PreDispatchRejection_StillFiresToolEndHook(t *testing.T) {
	sink := &capturingSink{}
	hookEngine := hooks.New([]schema.Hook{{
		ID: "h01-write-then-notify",
		On: schema.HookEventToolEnd,
		Condition: schema.HookCondition{
			Type: schema.CondAllOf,
			Params: map[string]any{
				"conditions": []any{
					map[string]any{"type": "tool_name", "match": []any{"filesystem.write"}},
					map[string]any{"type": "tool_failed"},
				},
			},
		},
		Action: schema.HookAction{
			Type: schema.ActionNotify,
			Params: map[string]any{
				"title":   "Write failed",
				"message": "{{tool.name}}: {{tool.error}}",
				"level":   "error",
			},
		},
	}}, hooks.ActionDeps{Sink: sink})

	e := &Engine{
		Sessions: sink,
		Hooks:    staticHookSource{eng: hookEngine},
	}
	pool := turn.NewPool(turn.PoolConfig{})
	tr, err := turn.New(turn.Options{
		SessionID: "s1", AppID: "a1", Pool: pool, Sink: sink,
		IDGen: func() string { return "turn-1" },
	})
	if err != nil {
		t.Fatalf("turn.New: %v", err)
	}
	in := TurnInput{AppID: "a1", SessionID: "s1", UserID: "u1"}
	tc := llm.ChatToolCall{ID: "call-1", Name: "filesystem.write", Arguments: map[string]any{"path": "../outside.txt"}}
	agent := &schema.Agent{ID: "main"}

	gate := &modeGuard{label: "Ask", allowed: map[string]struct{}{}} // refused before it reaches the dispatcher
	outcomes := e.dispatchToolsParallel(context.Background(), tr, in, nil, agent,
		[]llm.ChatToolCall{tc}, hooks.Payload{}, gate)

	if len(outcomes) != 1 || outcomes[0].Status != "errored" {
		t.Fatalf("outcomes = %+v, want one errored outcome", outcomes)
	}
	t.Logf("outcome error: %q", outcomes[0].Error)

	// notify is an async hook action (fire-and-forget, see isSyncAction) -
	// it runs in a detached goroutine, so give it a moment to land.
	var fired *sessionstore.HookPayload
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sink.mu.Lock()
		for _, ev := range sink.events {
			if ev.Type == sessionstore.EventHookFired && ev.Hook != nil && ev.Hook.HookID == "h01-write-then-notify" {
				fired = ev.Hook
			}
		}
		sink.mu.Unlock()
		if fired != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if fired == nil {
		sink.mu.Lock()
		t.Fatalf("no hook_fired event for a pre-dispatch-rejected tool call - the hook engine never saw it (events: %+v)", sink.events)
		sink.mu.Unlock()
	}
	if fired.Error != "" {
		t.Errorf("hook fired with error: %q", fired.Error)
	}
}
