package channelhost

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// ErrPaused refuses a turn in a chat that a human has taken over.
var ErrPaused = errors.New("a human answers this person: the agent is paused")

// Forever is the end of a pause that only Resume ends.
var Forever = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// known is the link of a sender, or nil for the placeholder that a human's first message left where a stranger is not
// answered: it holds a pause and gives no right.
func (s InstanceSpec) known(link *cq.Link) *cq.Link {
	mode := cmp.Or(s.Users.Mode, UsersLinked)
	if link != nil && (mode == UsersLinked || mode == UsersResolver) && link.UserID == guestID(s.ID, link.Sender) {
		return nil
	}
	return link
}

// humanWrote leaves the chat to the human who has just written in it, and keeps their words for the agent.
func (h *Host) humanWrote(ctx context.Context, spec InstanceSpec, it cq.Item, ev channel.Event) ([]cq.NewItem, error) {
	if ev.Chat.Kind == channel.ChatGroup {
		return nil, nil
	}
	var said []cq.ToldEntry
	if text := wordsOf(ev); text != "" {
		said = append(said, cq.ToldEntry{By: cq.ToldByHuman, ID: strconv.FormatUint(it.ID, 10), Text: text})
	}
	at := ev.At
	if at.IsZero() || at.After(it.At) {
		at = it.At
	}
	until := at.Add(spec.HumanPause)
	if spec.HumanPause <= 0 || !until.After(time.Now()) {
		if len(said) == 0 {
			return nil, nil
		}
		if err := h.queue.Note(ctx, spec.ID, ev.Sender.ID, h.set.ToldBytes, said...); err != nil {
			return nil, channel.Temporary(0, "the words of the human could not be kept")
		}
		return nil, nil
	}
	_, produced, err := h.takeOver(ctx, spec, cq.Takeover{
		Instance: spec.ID, Sender: ev.Sender.ID, Chat: ev.Chat.ID, Before: it.ID, Guest: guestID(spec.ID, ev.Sender.ID), Until: until,
	}, it.Attempts > 1, said...)
	return produced, err
}

// takeOver silences the agent for a person and stops the turn at work. again: a former try may have died before the stop.
func (h *Host) takeOver(ctx context.Context, spec InstanceSpec, t cq.Takeover, again bool, said ...cq.ToldEntry) (*cq.Link, []cq.NewItem, error) {
	t.Limit = h.set.ToldBytes
	t.Told = func(dropped []cq.Item) []cq.ToldEntry {
		var all []cq.ToldEntry
		for _, it := range dropped {
			all = append(all, saidIn(it)...)
		}
		return append(all, said...)
	}
	link, dropped, err := h.queue.TakeOver(ctx, t)
	if err != nil {
		return nil, nil, channel.Temporary(0, "the pause could not be stored")
	}
	if link == nil {
		return nil, nil, ErrNoLink
	}
	var produced []cq.NewItem
	gone := map[uint64]bool{}
	for _, it := range dropped {
		gone[it.ID] = true
		if askedOf(it) != nil {
			produced = append(produced, h.turnFailed(spec, it, ErrPaused)...)
		}
	}
	h.atWork.Range(func(key, v any) bool {
		if gone[key.(claimKey).id] {
			v.(*work).stop()
		}
		return true
	})
	if known := spec.known(link); known != nil && (again || len(dropped) > 0) {
		person := Person{UserID: known.UserID, Conversation: known.Conversation, App: cmp.Or(known.App, spec.App), Sender: known.Sender}
		if person.Token, err = h.Renew(ctx, spec.ID, person); err != nil {
			return nil, nil, err
		}
		if err := h.cancel(ctx, spec.ID, person, openAskOf(known), dropped); err != nil {
			return nil, nil, err
		}
	}
	return link, produced, nil
}

// keepForLater keeps a message that a human answers, for the agent to read when it answers again.
func (h *Host) keepForLater(ctx context.Context, it cq.Item, ev channel.Event) error {
	if ev.Type == eventAsked {
		return ErrPaused
	}
	said := saidIn(it)
	if len(said) == 0 {
		return nil
	}
	if err := h.queue.Note(ctx, it.Instance, it.Sender, h.set.ToldBytes, said...); err != nil {
		return channel.Temporary(0, "the message could not be kept for the agent")
	}
	return nil
}

// saidIn is what the person wrote in an item.
func saidIn(it cq.Item) []cq.ToldEntry {
	var ev channel.Event
	if json.Unmarshal(it.Payload, &ev) != nil || ev.Type == eventAsked {
		return nil
	}
	text := wordsOf(ev)
	if text == "" {
		return nil
	}
	return []cq.ToldEntry{{By: cq.ToldByPerson, ID: strconv.FormatUint(it.ID, 10), Text: text}}
}

// wordsOf is the text of an event, with the names of its files.
func wordsOf(ev channel.Event) string {
	words := []string{messageText(ev)}
	for _, p := range ev.Parts {
		switch p.Type {
		case channel.PartText:
		case channel.PartAudio:
			words = append(words, "[Voice message]")
		default:
			words = append(words, strings.TrimSpace("[File] "+p.Name))
		}
	}
	return strings.Join(slices.DeleteFunc(words, func(w string) bool { return w == "" }), "\n")
}

// Pause silences the agent for a sender until a time, and stops what it is doing for them.
func (m *Manager) Pause(ctx context.Context, project, instance, sender string, until time.Time) (*cq.Link, error) {
	link, err := m.linkOf(ctx, project, instance, sender, "")
	if err != nil {
		return nil, err
	}
	spec, _, ok := m.host.instance(instance)
	if !ok {
		return nil, channel.Temporary(0, "instance %s is not open here", instance)
	}
	paused, produced, err := m.host.takeOver(ctx, spec, cq.Takeover{Instance: instance, Sender: link.Sender, Chat: cmp.Or(link.Chat, link.Sender), Until: until}, true)
	if err != nil {
		return nil, err
	}
	if len(produced) > 0 {
		if _, err := m.host.queue.Add(ctx, produced...); err != nil {
			return nil, err
		}
		m.host.nudge(cq.Event)
	}
	return paused, nil
}

// Resume lets the agent answer a sender again.
func (m *Manager) Resume(ctx context.Context, project, instance, sender string) (*cq.Link, error) {
	link, err := m.linkOf(ctx, project, instance, sender, "")
	if err != nil {
		return nil, err
	}
	return m.people.links.Resume(ctx, instance, link.Sender)
}
