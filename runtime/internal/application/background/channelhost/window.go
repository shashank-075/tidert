package channelhost

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// errHeld says that an item now waits for its person to write: there is nothing more to record.
var errHeld = errors.New("held until the person writes")

// heardAgain is how old the last message of a person must be to be recorded again.
const heardAgain = time.Minute

// closedFor says whether a platform with a reply window refuses a free message to a person, and since when they should
// have written. Without a link nothing is known of the person: the platform decides.
func closedFor(caps channel.Capabilities, link *cq.Link) (since time.Time, closed bool) {
	if caps.ReplyWindowSeconds <= 0 || link == nil {
		return time.Time{}, false
	}
	since = time.Now().UTC().Add(-time.Duration(caps.ReplyWindowSeconds) * time.Second)
	return since, link.Heard.Before(since)
}

// hold invites the person to write with the template of a message, and keeps the message until they do. One invitation is
// enough for all that waits: a person is not sent the template again within a window.
func (h *Host) hold(ctx context.Context, it *cq.Item, out outbound, since time.Time, send func(channel.Message, string) error) error {
	if out.Template == nil {
		return channel.Errorf(channel.CodeClosed, "the person has not written recently enough for a free message: send a template")
	}
	invited, err := h.queue.Invited(ctx, it.Instance, it.Sender, since)
	if err != nil {
		return channel.Temporary(0, "the messages that wait could not be read: %v", err)
	}
	if out.Parts > 0 && !invited {
		if err := send(channel.Message{Type: channel.MessageTemplate, Template: out.Template}, it.Key+":template"); err != nil {
			return err
		}
	}
	switch held, err := h.queue.Hold(ctx, *it, since); {
	case err != nil:
		return channel.Temporary(0, "the message could not be held: %v", err)
	case !held:
		return channel.Temporary(time.Millisecond, "the person has just written")
	}
	return errHeld
}

// heard records that a person wrote, on a channel where that opens a window, and frees what was held for them.
func (h *Host) heard(ctx context.Context, it cq.Item) {
	_, plugin, ok := h.instance(it.Instance)
	if !ok {
		return
	}
	caps, err := plugin.Capabilities(ctx)
	if err != nil || caps.ReplyWindowSeconds <= 0 {
		return
	}
	var ev channel.Event
	if json.Unmarshal(it.Payload, &ev) != nil || ev.Type == channel.EventStatus || ev.Type == channel.EventHuman || ev.Chat.Kind == channel.ChatGroup {
		return
	}
	at := ev.At
	if at.IsZero() || at.After(it.At) {
		at = it.At
	}
	if it.Link != nil && at.Sub(it.Link.Heard) < heardAgain {
		return
	}
	if err := h.queue.Heard(ctx, it.Instance, it.Sender, at); err != nil {
		h.set.Plugin.Log.Warn("channel: the time of a message was not recorded", "instance", it.Instance, "err", err.Error())
	}
}

// undelivered records that the platform took a message and could not deliver it.
func (h *Host) undelivered(ctx context.Context, it cq.Item, s *channel.Status) ([]cq.NewItem, error) {
	if s == nil || s.State != "failed" {
		return nil, nil
	}
	lost, err := h.queue.Undelivered(ctx, it.Instance, s.MessageID, s.Error)
	if err != nil {
		return nil, channel.Temporary(0, "the state of a message could not be stored: %v", err)
	}
	if lost == nil {
		// The platform may be faster than the record of the send. After that, the message is not one of ours.
		if it.Attempts < 3 {
			return nil, channel.Temporary(time.Second, "no message with this id yet")
		}
		return nil, nil
	}
	if lost.Held {
		h.set.Plugin.Log.Warn("channel: the platform did not deliver an invitation, and the message still waits", "instance", it.Instance, "item", lost.ID, "err", s.Error)
		return nil, nil
	}
	h.set.Plugin.Log.Warn("channel: the platform did not deliver a message", "instance", it.Instance, "item", lost.ID, "err", s.Error)
	return h.sent(*lost, errors.New(s.Error)), nil
}
