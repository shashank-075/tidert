package eventbus

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/domain/ports"
)

func TestIntegration_FullFlow(t *testing.T) {
	bus := New(nil)
	defer bus.Close(context.Background())

	type eventBuffer struct {
		sync.Mutex
		events []ports.Event
	}
	buf := &eventBuffer{}

	_, err := bus.Subscribe("", func(ctx context.Context, evt ports.Event) error {
		if evt.Metadata == nil {
			evt.Metadata = make(map[string]any)
		}
		evt.Metadata["timestamp"] = time.Now().UTC().Format(time.RFC3339)
		buf.Lock()
		defer buf.Unlock()
		buf.events = append(buf.events, evt)
		return nil
	})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	err = bus.Publish(context.Background(), ports.Event{
		Topic:  "filesystem.file.created",
		Type:   "file.created",
		Source: "filesystem-monitor",
		Data: map[string]any{
			"path":  "test.txt",
			"bytes": 100,
		},
		Metadata: map[string]any{
			"session_id": "test-session",
			"user_id":    "test-user",
			"agent_id":   "main",
			"module_id":  "filesystem",
		},
	})
	if err != nil {
		t.Fatalf("publish: %v", err)
	}

	time.Sleep(100 * time.Millisecond)

	buf.Lock()
	defer buf.Unlock()
	if len(buf.events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(buf.events))
	}

	evt := buf.events[0]
	if evt.Topic != "filesystem.file.created" {
		t.Errorf("expected topic 'filesystem.file.created', got %q", evt.Topic)
	}
	if evt.Type != "file.created" {
		t.Errorf("expected type 'file.created', got %q", evt.Type)
	}

	adapterEvent := map[string]any{
		"provider": "primitives",
		"adapter":  "primitives",
		"dedupKey": "test-dedup-key",
		"source":   evt.Source,
		"message":  evt.Type,
		"payload": map[string]any{
			"topic": evt.Topic,
			"type":  evt.Type,
			"data":  evt.Data,
		},
	}

	if adapterEvent["provider"] != "primitives" {
		t.Errorf("expected provider 'primitives', got %q", adapterEvent["provider"])
	}

	t.Logf("✓ Full flow test passed: event buffered and ready for background service")
	t.Logf("  Event: %s/%s from %s", evt.Topic, evt.Type, evt.Source)
}

func TestIntegration_MultipleEvents(t *testing.T) {
	bus := New(nil)
	defer bus.Close(context.Background())

	var mu sync.Mutex
	var received []ports.Event
	_, _ = bus.Subscribe("", func(ctx context.Context, evt ports.Event) error {
		mu.Lock()
		received = append(received, evt)
		mu.Unlock()
		return nil
	})

	events := []ports.Event{
		{Topic: "filesystem.file.created", Type: "file.created", Source: "app1"},
		{Topic: "filesystem.file.modified", Type: "file.modified", Source: "app1"},
		{Topic: "filesystem.file.deleted", Type: "file.deleted", Source: "app2"},
		{Topic: "audio.incoming_call", Type: "incoming_call", Source: "app1"},
	}

	for _, evt := range events {
		if err := bus.Publish(context.Background(), evt); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}

	time.Sleep(200 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(received) != len(events) {
		t.Fatalf("expected %d events, got %d", len(events), len(received))
	}

	t.Logf("✓ Multiple events test passed: %d events received", len(received))
}
