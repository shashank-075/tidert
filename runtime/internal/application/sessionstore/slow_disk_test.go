package sessionstore

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A disk slower than the caller's deadline once got a message refused and written all the same. The next message then
// took the same number, and a reload dropped it.
func TestAppendDurable_ASlowDiskNeitherRefusesNorLosesAMessage(t *testing.T) {
	appends := map[string]func(*Bus, context.Context, Event) error{
		"one event": func(b *Bus, ctx context.Context, ev Event) error {
			_, err := b.AppendDurable(ctx, ev)
			return err
		},
		"a batch": func(b *Bus, ctx context.Context, ev Event) error {
			_, err := b.AppendDurableBatch(ctx, []Event{ev})
			return err
		},
	}
	for name, appendOne := range appends {
		t.Run(name, func(t *testing.T) {
			bus, paths, cleanup := setupDurableBusT(t, func(c *DiskFlusherConfig) { c.NumShards = 1 })
			defer cleanup()

			resume := stallDisk(t, bus)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
			defer cancel()
			first := make(chan error, 1)
			go func() { first <- appendOne(bus, ctx, msgEvent("s", "first")) }()
			time.Sleep(100 * time.Millisecond)
			resume()

			if err := <-first; err != nil {
				t.Errorf("the disk was slow, the message is written, and the caller hears: %v", err)
			}
			if err := appendOne(bus, context.Background(), msgEvent("s", "second")); err != nil {
				t.Fatal(err)
			}
			loaded, err := Load(paths, "s", LoadOptions{Mode: JSONLStrict})
			if err != nil {
				t.Fatal(err)
			}
			got := tuples(loaded.State.Messages)
			if len(got) != 2 || got[0].Content != "first" || got[1].Content != "second" || got[0].Seq == got[1].Seq {
				t.Fatalf("after a reload the conversation holds %+v, want both messages, each with its number", got)
			}
		})
	}
}

// A message still behind another one's write can be given up: it is refused, and never written.
func TestAppendDurable_AMessageNotYetSentToTheDiskCanBeGivenUp(t *testing.T) {
	bus, paths, cleanup := setupDurableBusT(t, func(c *DiskFlusherConfig) { c.NumShards = 1 })
	defer cleanup()

	resume := stallDisk(t, bus)
	first := make(chan error, 1)
	go func() {
		_, err := bus.AppendDurable(context.Background(), msgEvent("s", "first"))
		first <- err
	}()
	time.Sleep(50 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := bus.AppendDurable(ctx, msgEvent("s", "given up")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a message given up before its write: %v", err)
	}
	resume()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if _, err := bus.AppendDurable(context.Background(), msgEvent("s", "second")); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(paths, "s", LoadOptions{Mode: JSONLStrict})
	if err != nil {
		t.Fatal(err)
	}
	if got := tuples(loaded.State.Messages); len(got) != 2 || got[0].Content != "first" || got[1].Content != "second" {
		t.Fatalf("the conversation holds %+v, want the two messages that were accepted", got)
	}
}

// stallDisk keeps the writer busy until resume is called.
func stallDisk(t *testing.T, bus *Bus) (resume func()) {
	t.Helper()
	busy := make(chan error)
	bus.cfg.Flusher.shards[0].queue <- &queuedEvent{ack: busy, barrier: true}
	return func() { <-busy }
}
