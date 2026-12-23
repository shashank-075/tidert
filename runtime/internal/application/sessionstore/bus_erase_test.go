package sessionstore

import (
	"context"
	"errors"
	"testing"
)

func TestBus_AnErasedSessionRefusesEveryWriteUntilItIsStartedAgain(t *testing.T) {
	bus := newFirstMsgBus(t)
	ctx := context.Background()
	sid := "erase-1"
	ev := func(typ EventType) Event {
		return Event{Type: typ, SessionID: sid, AppID: "app", UserID: "u", Message: &MessagePayload{Role: "user", Content: "hi"}}
	}
	if _, err := bus.AppendDurable(ctx, ev(EventSessionStarted)); err != nil {
		t.Fatal(err)
	}
	bus.Erase(sid)
	bus.Drop(sid)

	writes := map[string]func() error{
		"Append":             func() error { _, err := bus.Append(ctx, ev(EventUserMessage)); return err },
		"AppendBlocking":     func() error { _, err := bus.AppendBlocking(ctx, ev(EventUserMessage)); return err },
		"AppendDurable":      func() error { _, err := bus.AppendDurable(ctx, ev(EventUserMessage)); return err },
		"AppendDurableBatch": func() error { _, err := bus.AppendDurableBatch(ctx, []Event{ev(EventUserMessage)}); return err },
	}
	for name, write := range writes {
		if err := write(); !errors.Is(err, ErrSessionErased) {
			t.Fatalf("%s wrote to an erased session: %v", name, err)
		}
	}
	if _, ok := bus.LoadedState(sid); ok {
		t.Fatal("a refused write brought the session back in memory")
	}

	if _, err := bus.AppendDurable(ctx, ev(EventSessionStarted)); err != nil {
		t.Fatalf("a new conversation with the same id could not start: %v", err)
	}
	if _, err := bus.AppendDurable(ctx, ev(EventUserMessage)); err != nil {
		t.Fatalf("the started-again session refuses writes: %v", err)
	}

	bus.Erase("erase-2")
	bus.Unerase("erase-2")
	if _, err := bus.Append(ctx, Event{Type: EventUserMessage, SessionID: "erase-2", Message: &MessagePayload{Role: "user", Content: "x"}}); err != nil {
		t.Fatalf("an erase that did not go through still blocks writes: %v", err)
	}
}

func TestBus_AReadDuringTheEraseDoesNotBringTheSessionBack(t *testing.T) {
	bus := newFirstMsgBus(t)
	ctx := context.Background()
	sid := "erase-3"
	start := Event{Type: EventSessionStarted, SessionID: sid, AppID: "app", UserID: "u"}
	if _, err := bus.AppendDurable(ctx, start); err != nil {
		t.Fatal(err)
	}
	bus.Erase(sid)
	bus.Drop(sid)

	// The files are still on disk: they are removed after the memory.
	state, err := bus.State(sid)
	if err != nil {
		t.Fatal(err)
	}
	if state.FirstSeq != 0 {
		t.Fatalf("an erased session was read back: first seq %d", state.FirstSeq)
	}
	if _, ok := bus.LoadedState(sid); ok {
		t.Fatal("the read kept the erased session in memory")
	}

	if _, err := bus.AppendDurable(ctx, start); err != nil {
		t.Fatal(err)
	}
	if state, err = bus.State(sid); err != nil || state.FirstSeq == 0 {
		t.Fatalf("the session started again is not readable: %v", err)
	}
}
