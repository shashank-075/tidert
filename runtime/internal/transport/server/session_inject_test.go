package server

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func TestInject_HasPendingDetection(t *testing.T) {
	cases := []struct {
		name  string
		queue []sessionstore.QueueEntry
		want  bool
	}{
		{"empty", nil, false},
		{"plain queued row (queue mode)", []sessionstore.QueueEntry{{ID: "a"}}, false},
		{"one inject row", []sessionstore.QueueEntry{{ID: "a", Inject: true}}, true},
		{"mixed", []sessionstore.QueueEntry{{ID: "a"}, {ID: "b", Inject: true}}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := hasPendingInject(c.queue); got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestInject_EnqueueThenDrain(t *testing.T) {
	d, done := newQueueTestDaemon(t)
	defer done()

	if err := d.enqueueInject("s1", "app", "u", "cid-1", "fais plutôt X", "", 0, nil, nil); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if q := queueOf(t, d, "s1"); len(q) != 1 || !q[0].Inject || q[0].Message != "fais plutôt X" {
		t.Fatalf("after enqueue: %+v, want one inject row", q)
	}
	state, _ := d.sessionStore.State("s1")
	state.RLock()
	nMsgs := len(state.Messages)
	state.RUnlock()
	if nMsgs != 0 {
		t.Fatalf("transcript has %d msgs before drain, want 0 (message waits in queue)", nMsgs)
	}

	if !d.drainMidTurnInject(context.Background(), "s1", "app") {
		t.Fatal("drain reported nothing injected")
	}
	if q := queueOf(t, d, "s1"); len(q) != 0 {
		t.Fatalf("after drain: %+v, want empty (row folded in)", q)
	}
	state.RLock()
	defer state.RUnlock()
	if len(state.Messages) != 2 ||
		state.Messages[0].Role != "user" || state.Messages[0].Content != "fais plutôt X" ||
		state.Messages[1].Role != "system" || state.Messages[1].Content != midTurnInjectDirective {
		t.Fatalf("transcript after drain = %+v, want user bubble + directive", state.Messages)
	}
	if d.drainMidTurnInject(context.Background(), "s1", "app") {
		t.Error("second drain injected again — not idempotent")
	}
}

func TestInject_PersistsUserThenDirective(t *testing.T) {
	d, done := newQueueTestDaemon(t)
	defer done()

	seq, err := d.injectMidTurn("s1", "app", "u", "cid-1", "arrête, fais plutôt X")
	if err != nil {
		t.Fatalf("injectMidTurn: %v", err)
	}
	if seq == 0 {
		t.Fatal("expected a durable seq for the user message")
	}
	state, _ := d.sessionStore.State("s1")
	state.RLock()
	defer state.RUnlock()
	if len(state.Messages) != 2 {
		t.Fatalf("got %d messages, want 2 (user + directive)", len(state.Messages))
	}
	if state.Messages[0].Role != "user" || state.Messages[0].Content != "arrête, fais plutôt X" {
		t.Errorf("msg[0] = %+v, want the user bubble", state.Messages[0])
	}
	if state.Messages[1].Role != "system" {
		t.Errorf("msg[1] role = %q, want system directive", state.Messages[1].Role)
	}
	if state.Messages[1].Content != midTurnInjectDirective {
		t.Errorf("directive content mismatch:\n%s", state.Messages[1].Content)
	}
}

func TestInject_AnotherAgentsMessageIsNotTheUsers(t *testing.T) {
	d, done := newQueueTestDaemon(t)
	defer done()

	author := &sessionstore.AgentAuthor{Type: "agent", Handle: "@agent-b", App: "agent-b", Kind: "agent_reply", Session: "s-b"}
	if _, err := d.injectMidTurnAuthored("s1", "app", "u", "cid-2", "[@agent-b replied]\n\n3 bags reserved", author); err != nil {
		t.Fatalf("inject: %v", err)
	}
	state, _ := d.sessionStore.State("s1")
	state.RLock()
	defer state.RUnlock()
	if len(state.Messages) != 2 {
		t.Fatalf("got %d messages, want the message and its note", len(state.Messages))
	}
	if a := state.Messages[0].Author; a == nil || a.App != "agent-b" || a.Session != "s-b" {
		t.Errorf("the message keeps who wrote it, got %+v", a)
	}
	note := state.Messages[1].Content
	if strings.Contains(note, "The user sent") || !strings.Contains(note, "@agent-b") || !strings.Contains(note, "not from the user") {
		t.Errorf("the note says the message came from the other agent, not the user:\n%s", note)
	}
}

func TestInject_LoopRefiresThenStops(t *testing.T) {
	var mu sync.Mutex
	var runs int
	r := newTestRunner(func(_ context.Context, _ harness.TurnInput) error {
		mu.Lock()
		runs++
		mu.Unlock()
		return nil
	})
	var calls int
	r.midTurnRefire = func(_ string) bool {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return calls == 1
	}

	r.SubmitUserTurn(harness.TurnInput{AppID: "a", SessionID: "s1", ClientMessageID: "c1"},
		func() (uint64, error) { return 1, nil })

	deadline := time.After(5 * time.Second)
	for {
		mu.Lock()
		n := runs
		mu.Unlock()
		if n >= 2 {
			break
		}
		select {
		case <-deadline:
			mu.Lock()
			t.Fatalf("runs=%d, want 2 (initial + one refire)", runs)
			mu.Unlock()
		case <-time.After(5 * time.Millisecond):
		}
	}
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if runs != 2 {
		t.Fatalf("runs=%d, want exactly 2 (refire once, then stop)", runs)
	}
}

func TestInject_NoRefireOnTurnError(t *testing.T) {
	var mu sync.Mutex
	var runs int
	r := newTestRunner(func(_ context.Context, _ harness.TurnInput) error {
		mu.Lock()
		runs++
		mu.Unlock()
		return errors.New("rate limited")
	})
	r.midTurnRefire = func(_ string) bool { return true }

	r.SubmitUserTurn(harness.TurnInput{AppID: "a", SessionID: "s1"},
		func() (uint64, error) { return 1, nil })
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if runs != 1 {
		t.Fatalf("runs=%d, want 1 (a failed turn must never refire)", runs)
	}
}

func TestInject_NilRefireIsInert(t *testing.T) {
	var runs int
	var mu sync.Mutex
	r := newTestRunner(func(_ context.Context, _ harness.TurnInput) error {
		mu.Lock()
		runs++
		mu.Unlock()
		return nil
	})
	r.SubmitUserTurn(harness.TurnInput{AppID: "a", SessionID: "s1"},
		func() (uint64, error) { return 1, nil })
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if runs != 1 {
		t.Fatalf("runs=%d, want 1 (nil refire must not re-run)", runs)
	}
}

func TestInject_PhotosSentWhileTheAgentWorksLandWithTheirMessage(t *testing.T) {
	d, done := newQueueTestDaemon(t)
	defer done()

	photo := sessionstore.BlobRef{Hash: "h1", Mime: "image/jpeg"}
	if err := d.enqueueInject("s1", "app", "u", "cid-1", "", "", 1, nil, []sessionstore.BlobRef{photo}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if !d.drainMidTurnInject(context.Background(), "s1", "app") {
		t.Fatal("drain reported nothing injected")
	}
	state, _ := d.sessionStore.State("s1")
	state.RLock()
	defer state.RUnlock()
	if len(state.Messages) == 0 || len(state.Messages[0].Attachments) != 1 || state.Messages[0].Attachments[0].Hash != "h1" {
		t.Fatalf("the photo reaches the conversation with its message: %+v", state.Messages)
	}
}

// A mail or a webhook that arrives while the agent works waits in the queue: it must come out as what it is, not as the
// user's words, or it could authorize a guarded call.
func TestInject_AWaitingMessageKeepsItsSpeaker(t *testing.T) {
	d, done := newQueueTestDaemon(t)
	defer done()
	for cid, speaker := range map[string]string{"mail": sessionstore.SpeakerTrigger, "mine": ""} {
		if err := d.enqueueInject("s1", "app", "u", cid, cid, speaker, 0, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if !d.drainMidTurnInject(context.Background(), "s1", "app") {
		t.Fatal("nothing drained")
	}
	state, _ := d.sessionStore.State("s1")
	state.RLock()
	defer state.RUnlock()
	got := map[string]string{}
	for i := range state.Messages {
		if state.Messages[i].Role == "user" {
			got[state.Messages[i].Content] = state.Messages[i].Speaker()
		}
	}
	if got["mail"] != sessionstore.SpeakerTrigger || got["mine"] != sessionstore.SpeakerUser {
		t.Fatalf("speakers = %v", got)
	}
}
