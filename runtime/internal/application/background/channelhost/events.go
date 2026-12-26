package channelhost

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// EventSink is the address of the app's server that hears what happens on an instance. Empty: nothing is told.
type EventSink struct {
	URL    string
	Secret string
	// Types are the events to send. Empty: every one but those of the turns.
	Types []string
}

func (s EventSink) wants(kind eventKind) bool {
	if s.URL == "" {
		return false
	}
	if len(s.Types) == 0 {
		return kind != eventTurnDone && kind != eventTurnFailed
	}
	return slices.Contains(s.Types, string(kind))
}

type eventKind string

const (
	eventReceived eventKind = "message.received"
	eventSent     eventKind = "message.sent"
	// eventHuman is a message that a human of the business wrote on the platform itself.
	eventHuman  eventKind = "message.human"
	eventFailed eventKind = "message.failed"
	eventLinked eventKind = "link.created"
	// The turn events carry the whole exchange, with the calls of the agent.
	eventTurnDone   eventKind = "turn.completed"
	eventTurnFailed eventKind = "turn.failed"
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
	Turn     *turnTold `json:"turn,omitempty"`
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
	if !spec.Events.wants(e.Type) {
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
	kind := eventReceived
	if ev.Type == channel.EventHuman {
		kind = eventHuman
	}
	return h.event(spec, ev.Chat.ID, ev.Sender.ID, ev.ID, appEvent{Type: kind, At: ev.At, Message: h.resolvedEvent(spec, ev)})
}

// turnTold is an exchange: what the person wrote as the agent read it, and what it answered.
type turnTold struct {
	Conversation string `json:"conversation,omitempty"`
	// ID is the client_message_id of a turn the app asked for.
	ID     string     `json:"client_message_id,omitempty"`
	Text   string     `json:"text"`
	Answer string     `json:"answer,omitempty"`
	Files  []string   `json:"files,omitempty"`
	Tools  []ToolCall `json:"tool_calls,omitempty"`
	// Waiting says that the turn stopped on something the person must decide.
	Waiting bool `json:"waiting_approval,omitempty"`
	// DurationMs runs from the arrival of the message.
	DurationMs int64 `json:"duration_ms"`
}

func (h *Host) turnEnded(spec InstanceSpec, it cq.Item, user, text string, a Answer) []cq.NewItem {
	if !spec.Events.wants(eventTurnDone) {
		return nil
	}
	told := &turnTold{Conversation: a.Conversation, Text: text, Answer: a.Text, Tools: a.Tools, Waiting: len(a.Asks) > 0, DurationMs: time.Since(it.At).Milliseconds()}
	if asked := askedOf(it); asked != nil {
		told.ID = asked.ID
	}
	for _, f := range a.Files {
		told.Files = append(told.Files, f.Name)
	}
	return h.event(spec, chatOf(it), it.Sender, fmt.Sprint(it.ID), appEvent{Type: eventTurnDone, At: time.Now().UTC(), User: user, Turn: told})
}

// turnFailed tells of a message that was given up. Its text is the one that arrived: a voice note has none.
func (h *Host) turnFailed(spec InstanceSpec, it cq.Item, failure error) []cq.NewItem {
	var ev channel.Event
	if !spec.Events.wants(eventTurnFailed) || json.Unmarshal(it.Payload, &ev) != nil {
		return nil
	}
	told := &turnTold{Text: messageText(ev), DurationMs: time.Since(it.At).Milliseconds()}
	if ev.Type == eventAsked {
		told.ID = ev.ID
	}
	return h.event(spec, chatOf(it), it.Sender, fmt.Sprint(it.ID), appEvent{Type: eventTurnFailed, At: time.Now().UTC(), Error: failure.Error(), Turn: told})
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
	if link := spec.known(it.Link); link != nil && e.User == "" {
		e.User = link.UserID
	}
	body, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = postSigned(ctx, "events server", spec.Events.URL, spec.Events.Secret, e.ID, 0, body)
	return err
}
