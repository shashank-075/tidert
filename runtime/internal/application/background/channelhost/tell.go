package channelhost

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

var (
	ErrNoLink          = errors.New("this sender is not linked")
	ErrSeveralSenders  = errors.New("this user has several senders on this channel")
	ErrFileRefused     = errors.New("this channel does not send this file")
	ErrTemplateRefused = errors.New("this channel has no template messages")
	ErrNoMessage       = errors.New("no such message on this channel")
)

type TellState string

const (
	TellQueued TellState = "queued"
	// TellWaiting means that the person was sent the template: the message follows when they write.
	TellWaiting TellState = "waiting"
	TellSent    TellState = "sent"
	TellFailed  TellState = "failed"
)

// Told is a message the app sent, and where it is.
type Told struct {
	ID     string
	Sender string
	State  TellState
	Reason string
}

func tellKey(id string, part int) string { return fmt.Sprintf("app:%s:%d", id, part) }

// Tell is a message of the app: a text, then files. Where the platform takes no free message, the template goes first and
// the rest waits for the person to write. A template alone is always sent.
type Tell struct {
	ID       string
	Text     string
	Files    []Attachment
	Template *channel.Template
}

// Tell sends a message to a linked person who may not be writing. The same id is sent once.
func (h *Host) Tell(ctx context.Context, link cq.Link, t Tell) error {
	_, plugin, ok := h.instance(link.Instance)
	if !ok {
		return channel.Temporary(0, "instance %s is not open here", link.Instance)
	}
	caps, err := plugin.Capabilities(ctx)
	if err != nil {
		return err
	}
	if t.Template != nil && !caps.Templates {
		return ErrTemplateRefused
	}
	chat := cmp.Or(link.Chat, link.Sender)
	var outs []outbound
	for _, m := range splitMessages(t.Text, caps.Text.MaxLength) {
		outs = append(outs, outbound{Message: m})
	}
	told := t.Text
	for _, f := range t.Files {
		if caps.Files == nil || (caps.Files.MaxBytes > 0 && f.Size > caps.Files.MaxBytes) {
			return ErrFileRefused
		}
		outs = append(outs, outbound{Message: channel.Message{Type: channel.MessageFile}, File: &heldFile{Attachment: f, User: link.UserID}})
		told = strings.TrimLeft(told+"\n[File] "+f.Name, "\n")
	}
	if len(outs) == 0 && t.Template != nil {
		outs = append(outs, outbound{Message: channel.Message{Type: channel.MessageTemplate, Template: t.Template}})
		told = "[Template " + t.Template.Name + "] " + strings.Join(t.Template.Params, ", ")
	}
	items := make([]cq.NewItem, len(outs))
	for i, out := range outs {
		out.Target, out.ID, out.Template = channel.Target{ChatID: chat}, t.ID, t.Template
		if i == 0 {
			out.Parts = len(outs)
		}
		payload, err := json.Marshal(out)
		if err != nil {
			return err
		}
		items[i] = cq.NewItem{Direction: cq.Outbound, Instance: link.Instance, Chat: chat, Sender: link.Sender, Key: tellKey(t.ID, i), Payload: payload}
	}
	if _, err := h.people.Tell(ctx, link, told, h.set.ToldBytes, items...); err != nil {
		return err
	}
	h.nudge(cq.Outbound)
	return nil
}

// told reads where a message of the app is.
func (h *Host) told(ctx context.Context, instance, id string) (*Told, error) {
	first, err := h.queue.Outcomes(ctx, instance, []string{tellKey(id, 0)})
	if err != nil {
		return nil, err
	}
	if len(first) == 0 {
		return nil, ErrNoMessage
	}
	var out outbound
	if err := json.Unmarshal(first[0].Payload, &out); err != nil {
		return nil, err
	}
	all := first
	if out.Parts > 1 {
		keys := make([]string, out.Parts)
		for i := range keys {
			keys[i] = tellKey(id, i)
		}
		if all, err = h.queue.Outcomes(ctx, instance, keys); err != nil {
			return nil, err
		}
	}
	t := &Told{ID: id, Sender: first[0].Sender, State: TellSent}
	for _, o := range all {
		switch {
		case o.Failed:
			t.State, t.Reason = TellFailed, o.Reason
			return t, nil
		case o.Held:
			t.State = TellWaiting
			t.Reason = cmp.Or(t.Reason, o.Reason)
		case !o.Done && t.State != TellWaiting:
			t.State = TellQueued
		}
	}
	return t, nil
}

// withTold puts what was said since the agent last read the chat before the message, so it understands an answer to it.
func withTold(told []byte, text string) string {
	var entries []json.RawMessage
	if json.Unmarshal(told, &entries) != nil || len(entries) == 0 {
		return text
	}
	var lines []string
	talked := false
	for _, raw := range entries {
		var e cq.ToldEntry
		if err := json.Unmarshal(raw, &e.Text); err != nil && json.Unmarshal(raw, &e) != nil {
			continue
		}
		talked = talked || e.By != ""
		lines = append(lines, saidBy(e))
	}
	if !talked {
		var texts []string
		_ = json.Unmarshal(told, &texts)
		return "[Sent to the person by the app since their last message]\n" + strings.Join(texts, "\n") + "\n[Their message]\n" + text
	}
	return "[Said since you last read this chat, while a human answered]\n" + strings.Join(lines, "\n") + "\n[Their message]\n" + text
}

// saidBy quotes the words: on one line, a person cannot pass theirs off as those of the business.
func saidBy(e cq.ToldEntry) string {
	who := "The app"
	switch e.By {
	case cq.ToldByPerson:
		who = "The person"
	case cq.ToldByHuman:
		who = "The human who answered"
	}
	return who + ": " + strconv.Quote(e.Text)
}

// linkOf finds a sender, or the only sender of a user, on an instance of the project.
func (m *Manager) linkOf(ctx context.Context, project, instance, sender, userID string) (*cq.Link, error) {
	if err := m.owned(ctx, project, instance); err != nil {
		return nil, err
	}
	if sender != "" {
		sender, err := m.host.senderID(ctx, instance, sender)
		if err != nil {
			return nil, err
		}
		link, err := m.people.links.Link(ctx, instance, sender)
		if err == nil && link == nil {
			err = ErrNoLink
		}
		return link, err
	}
	links, err := m.people.links.ListLinks(ctx, instance, userID, "", 2)
	switch {
	case err != nil:
		return nil, err
	case len(links) > 1:
		return nil, ErrSeveralSenders
	case len(links) == 0:
		return nil, ErrNoLink
	}
	return &links[0], nil
}

// Tell sends a text to a sender, or to the only sender of a user.
func (m *Manager) Tell(ctx context.Context, project, instance, sender, userID string, t Tell) (*Told, error) {
	link, err := m.linkOf(ctx, project, instance, sender, userID)
	if err != nil {
		return nil, err
	}
	if err := m.host.Tell(ctx, *link, t); err != nil {
		return nil, err
	}
	return m.host.told(ctx, instance, t.ID)
}

func (m *Manager) Told(ctx context.Context, project, instance, id string) (*Told, error) {
	if err := m.owned(ctx, project, instance); err != nil {
		return nil, err
	}
	return m.host.told(ctx, instance, id)
}
