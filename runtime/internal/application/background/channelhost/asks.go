package channelhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// Ask is what a turn waits for: the approval of an action, or the answer to a question.
type Ask struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	// Question is true when any text answers it. An action is approved by one of the options only.
	Question bool     `json:"question,omitempty"`
	Multiple bool     `json:"multiple,omitempty"`
	Options  []Option `json:"options,omitempty"`
	// Ended says that the turn that asked is over: an answer starts another one.
	Ended bool `json:"-"`
}

type Option struct {
	Label    string   `json:"label"`
	Decision Decision `json:"decision"`
}

// Decision approves or refuses an action, or answers a question.
type Decision struct {
	Approve bool   `json:"approve,omitempty"`
	Answer  string `json:"answer,omitempty"`
}

// openAsk is the ask a chat was shown. There is one at a time: a typed "1" can then mean one thing only.
type openAsk struct {
	Ask     Ask  `json:"ask"`
	Buttons bool `json:"buttons,omitempty"`
	// Conversation is where the ask comes from, when it is not the person's own.
	Conversation string `json:"conversation,omitempty"`
	// Under is the ask of the person's own conversation that this one covers. It is shown again once this one is closed.
	Under *openAsk `json:"under,omitempty"`
}

func (a Ask) buttonID(i int) string {
	sum := sha256.Sum256([]byte(a.ID))
	return hex.EncodeToString(sum[:6]) + "." + strconv.Itoa(i)
}

// pressed is the decision of a button, or nil when it belongs to an older ask.
func (o openAsk) pressed(id string) *Decision {
	for i, opt := range o.Ask.Options {
		if o.Ask.buttonID(i) == id {
			return &opt.Decision
		}
	}
	return nil
}

func (o openAsk) labelOf(id string) string {
	for i, opt := range o.Ask.Options {
		if o.Ask.buttonID(i) == id {
			return opt.Label
		}
	}
	return ""
}

// typed is the decision a text makes, or nil when it makes none. Words never approve an action: only an option that was
// shown without a button does, by its number or its exact label.
func (o openAsk) typed(text string) *Decision {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if !o.Buttons || o.Ask.Question {
		if d := o.option(text); d != nil {
			return d
		}
		if o.Ask.Multiple {
			if d := o.several(text); d != nil {
				return d
			}
		}
	}
	if o.Ask.Question {
		return &Decision{Approve: true, Answer: text}
	}
	return nil
}

func (o openAsk) option(text string) *Decision {
	for i, opt := range o.Ask.Options {
		if strings.EqualFold(text, opt.Label) || (!o.Buttons && text == strconv.Itoa(i+1)) {
			return &opt.Decision
		}
	}
	return nil
}

func (o openAsk) several(text string) *Decision {
	var answers []string
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ';' || r == ' ' }) {
		d := o.option(part)
		if d == nil {
			return nil
		}
		answers = append(answers, d.Answer)
	}
	if len(answers) == 0 {
		return nil
	}
	return &Decision{Approve: true, Answer: strings.Join(answers, ", ")}
}

func openAskOf(link *cq.Link) *openAsk {
	var open openAsk
	if link == nil || len(link.Ask) == 0 || json.Unmarshal(link.Ask, &open) != nil {
		return nil
	}
	return &open
}

// showAsk keeps the first ask of an answer as the open one, and returns the messages that show it. was is the ask the
// person already has in front of them. apart is the conversation that asks, when it is not the person's own.
func (h *Host) showAsk(ctx context.Context, it cq.Item, sender string, caps channel.Capabilities, was *openAsk, apart string, asks []Ask, texts Texts) ([]cq.NewItem, error) {
	keep := func(raw []byte) error {
		if err := h.people.KeepAsk(ctx, it.Instance, sender, raw); err != nil {
			return channel.Temporary(0, "the question could not be kept")
		}
		return nil
	}
	var under *openAsk
	if apart != "" && was != nil {
		if under = was; was.Conversation != "" {
			under = was.Under
		}
	}
	if len(asks) == 0 {
		switch {
		case was == nil:
			return nil, nil
		case under == nil:
			return nil, keep(nil)
		}
		asks, apart, under = []Ask{under.Ask}, "", nil
	}
	ask := asks[0]
	buttons := caps.Choices != nil && len(ask.Options) > 0 && !ask.Multiple && (caps.Choices.Max == 0 || len(ask.Options) <= caps.Choices.Max)
	raw, err := json.Marshal(openAsk{Ask: ask, Buttons: buttons, Conversation: apart, Under: under})
	if err != nil {
		return nil, err
	}
	if err := keep(raw); err != nil {
		return nil, err
	}
	if !buttons {
		return h.messages(it, "ask", splitMessages(ask.inWords(texts), caps.Text.MaxLength)...), nil
	}
	// The buttons go under the last part of a long text.
	parts := splitMessages(ask.Text, caps.Text.MaxLength)
	if len(parts) == 0 {
		parts = []channel.Message{{}}
	}
	last := &parts[len(parts)-1]
	last.Type = channel.MessageChoices
	for i, opt := range ask.Options {
		last.Choices = append(last.Choices, channel.Choice{ID: ask.buttonID(i), Label: opt.Label})
	}
	return h.messages(it, "ask", parts...), nil
}

func (ask Ask) inWords(texts Texts) string {
	if len(ask.Options) == 0 {
		return ask.Text
	}
	var b strings.Builder
	b.WriteString(ask.Text)
	b.WriteString("\n")
	for i, opt := range ask.Options {
		fmt.Fprintf(&b, "\n%d. %s", i+1, opt.Label)
	}
	b.WriteString("\n\n")
	if ask.Multiple {
		b.WriteString(texts.ReplySeveral)
	} else {
		b.WriteString(texts.ReplyNumber)
	}
	return b.String()
}

func splitMessages(text string, limit int) []channel.Message {
	var out []channel.Message
	for _, part := range splitText(text, limit) {
		out = append(out, channel.Message{Type: channel.MessageText, Text: part})
	}
	return out
}

func (h *Host) messages(it cq.Item, kind string, messages ...channel.Message) []cq.NewItem {
	chat := chatOf(it)
	var out []cq.NewItem
	for i, m := range messages {
		payload, err := json.Marshal(outbound{Target: channel.Target{ChatID: chat}, Message: m})
		if err != nil {
			continue
		}
		out = append(out, cq.NewItem{Direction: cq.Outbound, Instance: it.Instance, Chat: chat, Sender: it.Sender, Key: fmt.Sprintf("reply:%d:%s:%d", it.ID, kind, i), Payload: payload})
	}
	return out
}

// stopLane orders the stops of a chat apart from its messages: a stop must not wait for the turn it stops.
const stopLane = "\nstop"

// statusLane keeps what a platform says of a message apart from what people write.
const statusLane = "\nstatus"

// humanLane keeps what a human of the business writes apart: it must not wait for the turn it silences.
const humanLane = "\nhuman"

func (s InstanceSpec) laneOf(ev channel.Event) string {
	if ev.Type == channel.EventStatus {
		return ev.Chat.ID + statusLane
	}
	if ev.Type == channel.EventHuman {
		return ev.Chat.ID + humanLane
	}
	if s.isStop(ev) {
		return ev.Chat.ID + stopLane
	}
	return ev.Chat.ID
}

func chatOf(it cq.Item) string {
	return strings.TrimSuffix(strings.TrimSuffix(it.Chat, stopLane), humanLane)
}

// isStop reads "/stop", and a message that is only one of the app's stop words, whatever its case and closing punctuation.
func (s InstanceSpec) isStop(ev channel.Event) bool {
	if ev.Type == channel.EventCommand && ev.Command != nil {
		return strings.TrimPrefix(ev.Command.Name, "/") == "stop"
	}
	if ev.Type != channel.EventMessage {
		return false
	}
	text := strings.TrimSpace(messageText(ev))
	if strings.EqualFold(text, "/stop") {
		return true
	}
	text = strings.TrimRight(text, " .!")
	return text != "" && slices.ContainsFunc(s.StopWords, func(word string) bool { return strings.EqualFold(text, word) })
}

// apiAsk is a pending approval as the public API shows it.
type apiAsk struct {
	ID            string         `json:"id"`
	Kind          string         `json:"kind"`
	ResponseType  string         `json:"response_type"`
	Action        string         `json:"action"`
	Params        map[string]any `json:"params"`
	Card          string         `json:"card"`
	Question      string         `json:"question"`
	Content       string         `json:"content"`
	ApproveLabel  string         `json:"approve_label"`
	DenyLabel     string         `json:"deny_label"`
	Choices       []string       `json:"choices"`
	AllowMultiple bool           `json:"allow_multiple"`
	TurnEnded     bool           `json:"turn_ended"`
}

func (t Texts) ask(a apiAsk) (Ask, bool) {
	out := Ask{ID: a.ID, Text: strings.TrimSpace(a.Question + "\n\n" + a.Content), Ended: a.TurnEnded}
	approve, deny := t.Approve, t.Deny
	if a.ApproveLabel != "" {
		approve = a.ApproveLabel
	}
	if a.DenyLabel != "" {
		deny = a.DenyLabel
	}
	yesNo := []Option{{Label: approve, Decision: Decision{Approve: true}}, {Label: deny}}
	switch {
	case a.Kind == "mode_switch":
		return Ask{}, false
	case a.Kind != "question":
		out.Text = a.Card
		if out.Text == "" {
			out.Text = describe(a.Action, a.Params)
		}
		out.Text, out.Options = t.ApproveAction+"\n\n"+out.Text, yesNo
	case a.ResponseType == "approval" || a.ResponseType == "plan":
		out.Options = yesNo
	// A sign-in or a secret never goes through a chat.
	case a.ResponseType == "connect" || a.ResponseType == "secret":
		out.Text += "\n\n" + t.OpenApp
	default:
		out.Question, out.Multiple = true, a.AllowMultiple
		for _, c := range a.Choices {
			out.Options = append(out.Options, Option{Label: c, Decision: Decision{Approve: true, Answer: c}})
		}
	}
	return out, true
}

func describe(action string, params map[string]any) string {
	var b strings.Builder
	b.WriteString(action)
	names := make([]string, 0, len(params))
	for name := range params {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		value, ok := params[name].(string)
		if !ok {
			raw, _ := json.Marshal(params[name])
			value = string(raw)
		}
		fmt.Fprintf(&b, "\n%s: %s", name, value)
	}
	return b.String()
}
