package channelhost

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// EventSink is the address of the app's server that hears what happens on an instance. Empty: nothing is told.
type EventSink struct {
	URL    string
	Secret string
}

type eventKind string

const (
	eventReceived eventKind = "message.received"
	eventSent     eventKind = "message.sent"
	eventFailed   eventKind = "message.failed"
	eventLinked   eventKind = "link.created"
)

// appEvent is what the app's server receives. ID is the same each time one event is sent again.
type appEvent struct {
	ID       string    `json:"id"`
	Type     eventKind `json:"type"`
	At       time.Time `json:"at"`
	Instance string    `json:"instance"`
	App      string    `json:"app"`
	Sender   string    `json:"sender"`
	User     string    `json:"user,omitempty"`
	Message  any       `json:"message,omitempty"`
	Error    string    `json:"error,omitempty"`
}

type sentMessage struct {
	Type channel.MessageType `json:"type"`
	Text string              `json:"text,omitempty"`
	File string              `json:"file,omitempty"`
	// Template is the name of a pre-approved message.
	Template string           `json:"template,omitempty"`
	Choices  []channel.Choice `json:"choices,omitempty"`
	// ID is the client_message_id of a message the app sent.
	ID string `json:"client_message_id,omitempty"`
}

func (h *Host) event(spec InstanceSpec, chat, sender, key string, e appEvent) []cq.NewItem {
	if spec.Events.URL == "" {
		return nil
	}
	e.Instance, e.App, e.Sender = spec.ID, spec.App, sender
	payload, err := json.Marshal(e)
	if err != nil {
		h.set.Plugin.Log.Warn("channel: event not written", "instance", spec.ID, "type", string(e.Type), "err", err.Error())
		return nil
	}
	return []cq.NewItem{{Direction: cq.Event, Instance: spec.ID, Chat: chat, Sender: sender, Key: string(e.Type) + ":" + key, Payload: payload}}
}

func (h *Host) received(spec InstanceSpec, ev channel.Event) []cq.NewItem {
	if ev.Type == channel.EventStatus {
		return nil
	}
	return h.event(spec, ev.Chat.ID, ev.Sender.ID, ev.ID, appEvent{Type: eventReceived, At: ev.At, Message: h.resolvedEvent(spec, ev)})
}

func (h *Host) linked(spec InstanceSpec, it cq.Item) []cq.NewItem {
	return h.event(spec, chatOf(it), it.Sender, fmt.Sprint(it.ID), appEvent{Type: eventLinked, At: time.Now().UTC()})
}

// sent tells what became of an outbound item.
func (h *Host) sent(it cq.Item, failure error) []cq.NewItem {
	spec, _, ok := h.instance(it.Instance)
	var out outbound
	if !ok || spec.Events.URL == "" || json.Unmarshal(it.Payload, &out) != nil {
		return nil
	}
	m := sentMessage{Type: out.Message.Type, Text: out.Message.Text, Choices: out.Message.Choices, ID: out.ID}
	if out.File != nil {
		m.File = out.File.Name
	}
	if out.Message.Template != nil {
		m.Template = out.Message.Template.Name
	}
	e := appEvent{Type: eventSent, At: time.Now().UTC(), Message: m}
	if failure != nil {
		e.Type, e.Error = eventFailed, failure.Error()
	}
	return h.event(spec, it.Chat, it.Sender, fmt.Sprint(it.ID), e)
}

// tellApp sends one event. The user is the one the sender is linked to now.
func (h *Host) tellApp(ctx context.Context, it cq.Item) error {
	spec, _, ok := h.instance(it.Instance)
	if !ok {
		return channel.Temporary(0, "instance %s is not open here", it.Instance)
	}
	var e appEvent
	if err := json.Unmarshal(it.Payload, &e); err != nil {
		return err
	}
	e.ID = fmt.Sprintf("channel-event-%d", it.ID)
	if it.Link != nil {
		e.User = it.Link.UserID
	}
	body, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = postSigned(ctx, "events server", spec.Events.URL, spec.Events.Secret, e.ID, 0, body)
	return err
}
