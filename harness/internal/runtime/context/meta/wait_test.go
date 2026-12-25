package meta

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

// fakeWaiter lets a test push events to the wait subscription.
type fakeWaiter struct {
	mu sync.Mutex
	cb func(sessionstore.Event)
}

func (f *fakeWaiter) Subscribe(_ string, cb func(sessionstore.Event)) (func(), error) {
	f.mu.Lock()
	f.cb = cb
	f.mu.Unlock()
	return func() {}, nil
}
func (f *fakeWaiter) fire(ev sessionstore.Event) {
	f.mu.Lock()
	cb := f.cb
	f.mu.Unlock()
	if cb != nil {
		cb(ev)
	}
}

func TestWakesWait_Filter(t *testing.T) {
	cases := []struct {
		ev   sessionstore.Event
		want bool
	}{
		{sessionstore.Event{Type: sessionstore.EventAgentResult, Agent: &sessionstore.AgentPayload{RunID: "r1", Status: "completed"}}, true},
		{sessionstore.Event{Type: sessionstore.EventBackgroundTask, Background: &sessionstore.BackgroundTaskPayload{State: "completed"}}, true},
		{sessionstore.Event{Type: sessionstore.EventBackgroundTask, Background: &sessionstore.BackgroundTaskPayload{State: "errored"}}, true},
		{sessionstore.Event{Type: sessionstore.EventBackgroundTask, Background: &sessionstore.BackgroundTaskPayload{State: "running"}}, false}, // noise
		{sessionstore.Event{Type: sessionstore.EventUserMessage}, true},
		{sessionstore.Event{Type: sessionstore.EventAgentProgress}, false}, // noise
		{sessionstore.Event{Type: sessionstore.EventToolResult}, false},    // noise
	}
	for _, c := range cases {
		if got := wakesWait(c.ev); got != c.want {
			t.Errorf("wakesWait(%s state=%v) = %v, want %v", c.ev.Type,
				func() string {
					if c.ev.Background != nil {
						return c.ev.Background.State
					}
					return ""
				}(), got, c.want)
		}
	}
}

func TestHandleWait_WakesOnSubAgentResult(t *testing.T) {
	fw := &fakeWaiter{}
	m := &MetaDispatcher{SessionEvents: fw}
	// SessionID needs a session in the call.
	call := runtime.ToolInvocation{SessionID: "s1", Args: map[string]any{"timeout_seconds": 5}}

	done := make(chan runtime.ToolOutcome, 1)
	go func() { done <- m.handleWait(context.Background(), call) }()

	// Give the goroutine a moment to subscribe, then fire a terminal event.
	time.Sleep(30 * time.Millisecond)
	fw.fire(sessionstore.Event{Type: sessionstore.EventAgentResult, Agent: &sessionstore.AgentPayload{RunID: "r1", Status: "completed"}})

	select {
	case out := <-done:
		var data map[string]any
		_ = json.Unmarshal([]byte(out.Parts[0].Text), &data)
		if data["woke"] != "event" || data["event"] != "agent_result" {
			t.Fatalf("expected wake on agent_result, got %v", data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("wait did not return after a sub-agent result (should have woken early)")
	}
}

func TestHandleWait_TimesOut(t *testing.T) {
	fw := &fakeWaiter{}
	m := &MetaDispatcher{SessionEvents: fw}
	call := runtime.ToolInvocation{SessionID: "s1", Args: map[string]any{"timeout_seconds": 1}}
	start := time.Now()
	out := m.handleWait(context.Background(), call)
	if time.Since(start) < 900*time.Millisecond {
		t.Fatal("wait returned too early without an event")
	}
	var data map[string]any
	_ = json.Unmarshal([]byte(out.Parts[0].Text), &data)
	if data["woke"] != "timeout" {
		t.Fatalf("expected timeout, got %v", data)
	}
}
