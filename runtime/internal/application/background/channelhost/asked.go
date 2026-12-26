package channelhost

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// eventAsked is a turn the app's server asks for, stored in the chat like a message so that it waits its place there.
// It is the host's own: a plugin cannot give one.
const eventAsked channel.EventType = "turn"

var ErrAskOpen = errors.New("the person has a question or an approval to answer first")

const maxTurnContext = 16 << 10

var ErrContextTooLarge = errors.New("the context of the link and of this turn together exceed 16 KB of JSON")

// AskedTurn has the agent work for a linked person who is not writing.
type AskedTurn struct {
	ID   string
	Text string
	// Context is added to what the app says of the person, for this turn.
	Context map[string]any
	// New runs the turn in a conversation of its own instead of the person's.
	New bool
	// Template is sent when the platform takes no free message: the answer then waits for the person to write.
	Template *channel.Template
}

type askedEvent struct {
	placedEvent
	New      bool              `json:"new,omitempty"`
	About    map[string]any    `json:"about,omitempty"`
	Template *channel.Template `json:"template,omitempty"`
}

// Ask stores a turn behind the messages of the chat. The same id runs once.
func (h *Host) Ask(ctx context.Context, link cq.Link, t AskedTurn) error {
	_, plugin, ok := h.instance(link.Instance)
	if !ok {
		return channel.Temporary(0, "instance %s is not open here", link.Instance)
	}
	if link.PausedUntil.After(time.Now()) {
		return ErrPaused
	}
	caps, err := plugin.Capabilities(ctx)
	if err != nil {
		return err
	}
	if t.Template != nil && !caps.Templates {
		return ErrTemplateRefused
	}
	if len(t.Context) > 0 {
		p := Person{}
		if len(link.Context) > 0 {
			_ = json.Unmarshal(link.Context, &p.Context)
		}
		(&askedEvent{About: t.Context}).joins(&p)
		if raw, _ := json.Marshal(p.Context); len(raw) > maxTurnContext {
			return ErrContextTooLarge
		}
	}
	if open := openAskOf(&link); open != nil {
		// An ask stays open after its turn gave up waiting, for as long as the person takes. It holds nothing back then.
		if open.Conversation != "" {
			link.Conversation = open.Conversation
		}
		waits, err := h.waits(ctx, link)
		if err != nil {
			return err
		}
		if waits {
			return ErrAskOpen
		}
	}
	chat := cmp.Or(link.Chat, link.Sender)
	payload, err := json.Marshal(askedEvent{New: t.New, About: t.Context, Template: t.Template, placedEvent: placedEvent{Event: channel.Event{
		ID: t.ID, Type: eventAsked, At: time.Now().UTC(), Sender: channel.Party{ID: link.Sender}, Chat: channel.Chat{ID: chat, Kind: channel.ChatPrivate},
		Parts: []channel.Part{{Type: channel.PartText, Text: t.Text}},
	}}})
	if err != nil {
		return err
	}
	if _, err := h.queue.Add(ctx, cq.NewItem{Direction: cq.Inbound, Instance: link.Instance, Chat: chat, Sender: link.Sender, Key: "asked:" + t.ID, Payload: payload}); err != nil {
		return channel.Temporary(0, "the turn could not be stored")
	}
	h.nudge(cq.Inbound)
	return nil
}

// waits says whether a turn of the person's conversation is stopped until they answer.
func (h *Host) waits(ctx context.Context, link cq.Link) (bool, error) {
	person := Person{UserID: link.UserID, Conversation: link.Conversation, App: link.App, Sender: link.Sender}
	var err error
	if person.Token, err = h.Renew(ctx, link.Instance, person); err != nil {
		return false, err
	}
	return h.runtime.Waits(ctx, link.Instance, person)
}

// askedOf reads the turn an item holds, or nil when the item is what a person did.
func askedOf(it cq.Item) *askedEvent {
	var a askedEvent
	if it.Direction != cq.Inbound || json.Unmarshal(it.Payload, &a) != nil || a.Type != eventAsked {
		return nil
	}
	return &a
}

func (a *askedEvent) joins(p *Person) {
	if len(a.About) == 0 {
		return
	}
	about := maps.Clone(p.Context)
	if about == nil {
		about = map[string]any{}
	}
	maps.Copy(about, a.About)
	p.Context = about
}

// marks makes the answer of an asked turn a message of the app: it waits for the person where the platform takes no free one.
func (a *askedEvent) marks(items []cq.NewItem) []cq.NewItem {
	first := true
	for i := range items {
		var out outbound
		if items[i].Direction != cq.Outbound || json.Unmarshal(items[i].Payload, &out) != nil {
			continue
		}
		out.ID, out.Template = a.ID, a.Template
		if first {
			out.Parts, first = len(items), false
		}
		if payload, err := json.Marshal(out); err == nil {
			items[i].Payload = payload
		}
	}
	return items
}

// Ask has the agent work for a sender, or for the only sender of a user.
func (m *Manager) Ask(ctx context.Context, project, instance, sender, userID string, t AskedTurn) (string, error) {
	link, err := m.linkOf(ctx, project, instance, sender, userID)
	if err != nil {
		return "", err
	}
	return link.Sender, m.host.Ask(ctx, *link, t)
}
