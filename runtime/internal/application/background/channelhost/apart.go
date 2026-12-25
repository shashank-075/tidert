package channelhost

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// placedEvent is an event handled apart: in a conversation that is not the person's own. The place is stored before the
// turn starts, so that a retry goes to the same one.
type placedEvent struct {
	channel.Event
	Conversation string `json:"conversation,omitempty"`
}

// placeOf returns the conversation an item was placed in, or "" when it is the person's own.
func placeOf(it cq.Item) string {
	var p placedEvent
	if it.Direction != cq.Inbound || json.Unmarshal(it.Payload, &p) != nil {
		return ""
	}
	return p.Conversation
}

func (h *Host) place(ctx context.Context, it cq.Item, event any) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if err := h.queue.Absorb(ctx, it, nil, payload); err != nil {
		return channel.Temporary(0, "the conversation of the turn could not be kept")
	}
	return nil
}

// askApart runs a turn of the app in a new conversation. The person's own does not grow with it, and is not read for it.
func (h *Host) askApart(ctx context.Context, it cq.Item, asked *askedEvent, turn Turn) (Answer, error) {
	if asked.Conversation == "" {
		var err error
		if asked.Conversation, err = h.runtime.Open(ctx, turn.Instance, turn.App, turn.Person); err != nil {
			return Answer{}, err
		}
		if err := h.place(ctx, it, asked); err != nil {
			return Answer{}, err
		}
	}
	turn.Person.Conversation = asked.Conversation
	return h.runtime.Run(ctx, turn)
}

// answerApart handles what a person writes while the conversation of the turn, which is not theirs, waits for them. It
// returns errNoDecision when the message is for their own conversation.
func (h *Host) answerApart(ctx context.Context, it cq.Item, ev channel.Event, open *openAsk, turn Turn) (Answer, error) {
	if placeOf(it) == "" {
		reply, err := h.decide(ctx, ev, open, turn)
		if errors.Is(err, ErrNoConversation) {
			return Answer{}, errNoDecision
		}
		if !errors.Is(err, errNoDecision) {
			return reply, err
		}
		// These words are about what they were just asked, which only that conversation knows.
		waits, err := h.runtime.Waits(ctx, turn.Instance, turn.Person)
		if err != nil {
			return Answer{}, err
		}
		if !waits {
			return Answer{}, errNoDecision
		}
		if err := h.place(ctx, it, placedEvent{Event: ev, Conversation: turn.Person.Conversation}); err != nil {
			return Answer{}, err
		}
	}
	return h.runtime.Run(ctx, turn)
}

// tellApart stores the answer of a turn that ran apart, with what the person's own conversation must know of it: they
// may answer it there.
func (h *Host) tellApart(ctx context.Context, link cq.Link, wrote string, reply Answer, out []cq.NewItem) error {
	if len(out) == 0 {
		return nil
	}
	var told []string
	if wrote != "" {
		told = append(told, "[They wrote] "+wrote)
	}
	if reply.Text != "" {
		told = append(told, reply.Text)
	}
	for _, f := range reply.Files {
		told = append(told, "[File] "+f.Name)
	}
	if len(reply.Asks) > 0 {
		told = append(told, reply.Asks[0].Text)
	}
	if _, err := h.people.Tell(ctx, link, strings.Join(told, "\n"), h.set.ToldBytes, out...); err != nil {
		return channel.Temporary(0, "the answer could not be stored")
	}
	return nil
}
