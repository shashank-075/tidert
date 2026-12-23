package channelhost

import (
	"context"
	"encoding/json"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// Batch makes one turn of the messages a person sends in quick succession.
type Batch struct {
	// Idle is how long to wait for another message after the last one. 0 turns batching off.
	Idle time.Duration
	// Max bounds the wait after the first one. 0 means no bound.
	Max time.Duration
}

// gather waits for the messages that follow it, and merges them into it. The merge is stored before the turn starts: a
// turn sent again after a crash holds the same messages.
func (h *Host) gather(ctx context.Context, spec InstanceSpec, it cq.Item, ev channel.Event) (channel.Event, error) {
	b := spec.Batch
	// A second attempt may already have started its turn with what the item holds.
	if b.Idle <= 0 || it.Attempts > 1 || !spec.canGather(ev, ev) {
		return ev, nil
	}
	for {
		next, err := h.queue.Following(ctx, it)
		if err != nil {
			return ev, channel.Temporary(0, "the next messages could not be read")
		}
		merged, last, taken := ev, it.At, 0
		closed := false
		for _, n := range next {
			var follower channel.Event
			if json.Unmarshal(n.Payload, &follower) != nil || !spec.canGather(ev, follower) {
				closed = true // a button or a command: what precedes it must be answered first
				break
			}
			merged.Parts = append(merged.Parts[:len(merged.Parts):len(merged.Parts)], follower.Parts...)
			last, taken = n.At, taken+1
		}
		due := last.Add(b.Idle)
		if limit := it.At.Add(b.Max); b.Max > 0 && limit.Before(due) {
			due = limit
		}
		if wait := time.Until(due); wait > 0 && !closed {
			select {
			case <-ctx.Done():
				return ev, ctx.Err()
			case <-time.After(wait):
			}
			continue
		}
		// Stored even when nothing followed: a message stopped during the wait must not start its turn.
		payload, err := json.Marshal(merged)
		if err != nil {
			return ev, err
		}
		if err := h.queue.Absorb(ctx, it, next[:taken], payload); err != nil {
			return ev, channel.Temporary(0, "the messages could not be put together")
		}
		return merged, nil
	}
}

func (s InstanceSpec) canGather(first, ev channel.Event) bool {
	return ev.Type == channel.EventMessage && ev.Sender.ID == first.Sender.ID && !s.isStop(ev)
}
