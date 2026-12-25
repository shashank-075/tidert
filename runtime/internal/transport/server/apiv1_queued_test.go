package server

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func TestAPIv1_AQueuedMessageAwaitsItsOwnAnswer(t *testing.T) {
	_, bus, _, _, cleanup := setupBridge(t)
	defer cleanup()
	d := signingTestDaemon()
	d.sessionStore = bus
	d.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	record := func(ev sessionstore.Event) uint64 {
		t.Helper()
		ev.SessionID, ev.AppID, ev.UserID = "queued-1", "app", "anna"
		seq, err := d.sessionStore.AppendDurable(context.Background(), ev)
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	say := func(role, text, cid string) uint64 {
		typ := sessionstore.EventUserMessage
		if role == "assistant" {
			typ = sessionstore.EventAssistantMessage
		}
		return record(sessionstore.Event{Type: typ, Message: &sessionstore.MessagePayload{Role: role, Content: text, ClientMessageID: cid}})
	}
	say("user", "first", "c1")
	say("assistant", "answer to the first", "")
	record(sessionstore.Event{Type: sessionstore.EventMessageQueued, CorrelationID: "c2", Queue: &sessionstore.QueuePayload{ID: "q", CorrelationID: "c2", Message: "second", Status: "queued", Position: 1}})

	done := make(chan map[string]any, 1)
	go func() { done <- d.v1Await(httptest.NewRequest("POST", "/", nil), "queued-1", 0, "c2", 20) }()
	select {
	case out := <-done:
		t.Fatalf("answered before the queued message was: %v", out)
	case <-time.After(3500 * time.Millisecond):
	}
	record(sessionstore.Event{Type: sessionstore.EventMessageStarted, CorrelationID: "c2"})
	say("user", "second", "c2")
	say("assistant", "answer to the second", "")
	select {
	case out := <-done:
		if out["reply"] != "answer to the second" || out["status"] != "completed" || len(out["replies"].([]v1Message)) != 1 {
			t.Fatalf("the queued message's own answer is expected: %v", out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("never answered")
	}
}

func TestAPIv1_ACancelledQueuedMessageStopsTheWait(t *testing.T) {
	_, bus, _, _, cleanup := setupBridge(t)
	defer cleanup()
	d := signingTestDaemon()
	d.sessionStore = bus
	d.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: "first"}},
		{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant", Content: "answer to the first"}},
		{Type: sessionstore.EventMessageQueued, CorrelationID: "c2", Queue: &sessionstore.QueuePayload{ID: "q", CorrelationID: "c2", Message: "second", Status: "queued", Position: 1}},
		{Type: sessionstore.EventMessageCancelled, CorrelationID: "c2"},
	} {
		ev.SessionID, ev.AppID, ev.UserID = "queued-2", "app", "anna"
		if _, err := d.sessionStore.AppendDurable(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	out := d.v1Await(httptest.NewRequest("POST", "/", nil), "queued-2", 0, "c2", 20)
	if time.Since(start) > 8*time.Second || out["reply"] != nil {
		t.Fatalf("a cancelled message has no answer to wait for: %v after %v", out, time.Since(start))
	}
}

func TestAPIv1_AQueuedMessageNamesItsQueueEntry(t *testing.T) {
	_, bus, _, _, cleanup := setupBridge(t)
	defer cleanup()
	d := signingTestDaemon()
	d.sessionStore = bus
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventMessageQueued, CorrelationID: "c1", Queue: &sessionstore.QueuePayload{ID: "q1", CorrelationID: "c1", Message: "first", Status: "queued", Position: 1}},
		{Type: sessionstore.EventMessageQueued, CorrelationID: "c2", Queue: &sessionstore.QueuePayload{ID: "q2", CorrelationID: "c2", Message: "second", Status: "queued", Position: 2}},
	} {
		ev.SessionID, ev.AppID, ev.UserID = "queued-2", "app", "anna"
		if _, err := d.sessionStore.AppendDurable(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	entry, ok := d.v1QueueEntryOf("queued-2", "c2")
	if !ok || entry.ID != "q2" || entry.Position != 2 {
		t.Fatalf("the sender gets the id it cancels with and its place: %+v %v", entry, ok)
	}
	if _, ok := d.v1QueueEntryOf("queued-2", "c3"); ok {
		t.Fatal("a message that is not queued has no entry")
	}
}
