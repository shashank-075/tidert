package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

type update struct {
	ID       int64     `json:"update_id"`
	Message  *message  `json:"message"`
	Callback *callback `json:"callback_query"`
}

type user struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

type message struct {
	ID   int64 `json:"message_id"`
	Date int64 `json:"date"`
	From *user `json:"from"`
	Chat struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
	ThreadID int64 `json:"message_thread_id"`
	// InTopic is false when ThreadID only names the message replied to.
	InTopic bool `json:"is_topic_message"`

	Text     string          `json:"text"`
	Entities json.RawMessage `json:"entities"`
	Caption  string          `json:"caption"`
	Rich     json.RawMessage `json:"rich_message"`

	Photo     []file `json:"photo"`
	Voice     *file  `json:"voice"`
	Audio     *file  `json:"audio"`
	Video     *file  `json:"video"`
	VideoNote *file  `json:"video_note"`
	Animation *file  `json:"animation"`
	Document  *file  `json:"document"`
	Sticker   *struct {
		file
		Emoji    string `json:"emoji"`
		Animated bool   `json:"is_animated"`
		Video    bool   `json:"is_video"`
	} `json:"sticker"`

	Location *struct {
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
	} `json:"location"`
	Venue *struct {
		Title   string `json:"title"`
		Address string `json:"address"`
	} `json:"venue"`
	Contact *struct {
		Phone     string `json:"phone_number"`
		FirstName string `json:"first_name"`
		LastName  string `json:"last_name"`
	} `json:"contact"`
	Dice *struct {
		Emoji string `json:"emoji"`
		Value int    `json:"value"`
	} `json:"dice"`
	Poll *struct {
		Question string `json:"question"`
		Options  []struct {
			Text string `json:"text"`
		} `json:"options"`
	} `json:"poll"`
	Story     json.RawMessage `json:"story"`
	PaidMedia json.RawMessage `json:"paid_media"`
	Checklist json.RawMessage `json:"checklist"`

	Markup struct {
		Rows [][]struct {
			Text string `json:"text"`
			Data string `json:"callback_data"`
		} `json:"inline_keyboard"`
	} `json:"reply_markup"`
}

type file struct {
	ID     string `json:"file_id"`
	Name   string `json:"file_name"`
	MIME   string `json:"mime_type"`
	Size   int64  `json:"file_size"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type callback struct {
	ID      string   `json:"id"`
	From    user     `json:"from"`
	Message *message `json:"message"`
	Data    string   `json:"data"`
}

func (p *plugin) Webhook(_ context.Context, req channel.WebhookRequest) (channel.WebhookResponse, error) {
	b, err := p.bot(req.Instance)
	if err != nil {
		return channel.WebhookResponse{}, err
	}
	if req.Method != http.MethodPost {
		return channel.WebhookResponse{Status: http.StatusMethodNotAllowed}, nil
	}
	given := http.Header(req.Headers).Get("X-Telegram-Bot-Api-Secret-Token")
	if subtle.ConstantTimeCompare([]byte(given), []byte(b.secret)) != 1 {
		return channel.WebhookResponse{Status: http.StatusUnauthorized}, nil
	}
	var u update
	if err := json.Unmarshal(req.Body, &u); err != nil {
		return channel.WebhookResponse{Status: http.StatusBadRequest}, nil
	}
	out := channel.WebhookResponse{Status: http.StatusOK}
	if ev, ok := u.event(); ok {
		out.Events = []channel.Event{ev}
	}
	if u.Callback != nil {
		// The answer to the post is itself a call: the button stops waiting with no request more.
		out.Headers = map[string]string{"Content-Type": "application/json"}
		out.Body, _ = json.Marshal(map[string]string{"method": "answerCallbackQuery", "callback_query_id": u.Callback.ID})
		b.settle(u.Callback)
	}
	return out, nil
}

// poll reads the updates until ctx ends. Telegram forgets those below the offset, which moves once they are stored: after
// a restart it gives the others again.
func (b *bot) poll(ctx context.Context) {
	var offset int64
	for failures := 0; ctx.Err() == nil; {
		next, err := b.pull(ctx, offset)
		if err == nil {
			offset, failures = next, 0
			continue
		}
		if ctx.Err() != nil {
			return
		}
		failures++
		wait := min(time.Second<<min(failures-1, 6), time.Minute)
		var e *channel.Error
		if errors.As(err, &e) {
			wait = max(wait, e.RetryAfter)
		}
		log.Printf("instance %s: no messages read, next try in %s: %v", b.id, wait, err)
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

func (b *bot) pull(ctx context.Context, offset int64) (int64, error) {
	var raw []json.RawMessage
	ask := map[string]any{"timeout": pollSeconds, "allowed_updates": updateKinds}
	if offset > 0 {
		ask["offset"] = offset
	}
	if err := b.call(ctx, "getUpdates", ask, &raw); err != nil {
		return 0, err
	}
	var events []channel.Event
	var pressed []*callback
	for _, one := range raw {
		var at struct {
			ID int64 `json:"update_id"`
		}
		if err := json.Unmarshal(one, &at); err != nil {
			return 0, channel.Temporary(0, "Telegram gave an update without its id")
		}
		offset = max(offset, at.ID+1)
		var u update
		if err := json.Unmarshal(one, &u); err != nil {
			log.Printf("instance %s: update %d was left out: it cannot be read", b.id, at.ID)
			continue
		}
		if ev, ok := u.event(); ok {
			events = append(events, ev)
		}
		if u.Callback != nil {
			pressed = append(pressed, u.Callback)
		}
	}
	if len(events) > 0 {
		if err := b.host.Events(ctx, b.id, events); err != nil {
			return 0, err
		}
	}
	for _, c := range pressed {
		safego.Go("telegram.pressed", func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = b.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": c.ID}, nil)
		})
		b.settle(c)
	}
	return offset, nil
}

// settle writes the choice in the message and removes its buttons. It is only for the eye: nobody waits for it.
func (b *bot) settle(c *callback) {
	m, label := c.Message, c.label()
	if m == nil || m.Text == "" || label == "" {
		return
	}
	safego.Go("telegram.settle", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		body := map[string]any{"chat_id": m.Chat.ID, "message_id": m.ID, "text": m.Text + "\n\n✓ " + label, "link_preview_options": noPreview}
		if len(m.Entities) > 0 {
			body["entities"] = m.Entities
		}
		if err := b.call(ctx, "editMessageText", body, nil); err != nil {
			_ = b.call(ctx, "editMessageReplyMarkup", map[string]any{"chat_id": m.Chat.ID, "message_id": m.ID}, nil)
		}
	})
}

// label is the text of the button pressed.
func (c *callback) label() string {
	if c.Message == nil {
		return ""
	}
	for _, row := range c.Message.Markup.Rows {
		for _, button := range row {
			if button.Data == c.Data {
				return button.Text
			}
		}
	}
	return ""
}

// event is false for what calls for no answer.
func (u update) event() (channel.Event, bool) {
	switch {
	case u.Callback != nil && u.Callback.Message != nil && u.Callback.Data != "":
		c := u.Callback
		chat, ok := c.Message.chat()
		ev := channel.Event{ID: "press:" + c.ID, Type: channel.EventChoice, At: time.Now().UTC(), Sender: c.From.party(), Chat: chat, Choice: c.Data}
		if label := c.label(); label != "" {
			ev.Parts = []channel.Part{{Type: channel.PartText, Text: label}}
		}
		return ev, ok
	case u.Message != nil && u.Message.From != nil:
		m := u.Message
		chat, ok := m.chat()
		ev := channel.Event{Type: channel.EventMessage, Parts: m.parts(), Sender: m.From.party(), Chat: chat, At: time.Unix(m.Date, 0).UTC()}
		// Not the update's id: Telegram starts again from any number after a quiet week.
		ev.ID = strconv.FormatInt(m.Chat.ID, 10) + ":" + strconv.FormatInt(m.ID, 10)
		if ev.Command = command(m.Text); ev.Command != nil {
			ev.Type = channel.EventCommand
		}
		return ev, ok && len(ev.Parts) > 0
	}
	return channel.Event{}, false
}

func (u user) party() channel.Party {
	return channel.Party{ID: strconv.FormatInt(u.ID, 10), Name: strings.TrimSpace(u.FirstName + " " + u.LastName)}
}

// chat names the topic too, so that the answer goes where the person wrote.
func (m *message) chat() (channel.Chat, bool) {
	out := channel.Chat{ID: strconv.FormatInt(m.Chat.ID, 10), Kind: channel.ChatGroup}
	if m.InTopic && m.ThreadID != 0 {
		out.ID += topicMark + strconv.FormatInt(m.ThreadID, 10)
	}
	if m.Chat.Type == "private" {
		out.Kind = channel.ChatPrivate
	}
	return out, m.Chat.Type != "channel"
}

// command reads "/name@bot args".
func command(text string) *channel.Command {
	if !strings.HasPrefix(text, "/") {
		return nil
	}
	name, args := text[1:], ""
	if at := strings.IndexAny(name, " \n"); at >= 0 {
		name, args = name[:at], strings.TrimSpace(name[at:])
	}
	name, _, _ = strings.Cut(name, "@")
	if name == "" || strings.Trim(strings.ToLower(name), "abcdefghijklmnopqrstuvwxyz0123456789_") != "" {
		return nil
	}
	return &channel.Command{Name: name, Args: args}
}

func (m *message) parts() []channel.Part {
	text := func(s string) []channel.Part { return []channel.Part{{Type: channel.PartText, Text: s}} }
	attached := func(f file, kind channel.PartType, name, mime string) []channel.Part {
		var out []channel.Part
		if m.Caption != "" {
			out = text(m.Caption)
		}
		return append(out, channel.Part{Type: kind, Ref: f.ID, MIME: cmp.Or(f.MIME, mime), Name: cmp.Or(f.Name, name), Size: f.Size})
	}
	switch {
	case m.Text != "":
		return text(m.Text)
	case len(m.Rich) > 0:
		return text(cmp.Or(richText(m.Rich), "[The person sent a formatted message that cannot be read here]"))
	case len(m.Photo) > 0:
		best := m.Photo[0]
		for _, size := range m.Photo {
			if size.Width*size.Height > best.Width*best.Height {
				best = size
			}
		}
		return attached(best, channel.PartImage, "photo.jpg", "image/jpeg")
	case m.Voice != nil:
		return attached(*m.Voice, channel.PartAudio, "voice.ogg", "audio/ogg")
	case m.Audio != nil:
		return attached(*m.Audio, channel.PartAudio, "audio.mp3", "audio/mpeg")
	case m.Video != nil:
		return attached(*m.Video, channel.PartFile, "video.mp4", "video/mp4")
	case m.VideoNote != nil:
		return attached(*m.VideoNote, channel.PartFile, "video.mp4", "video/mp4")
	case m.Animation != nil:
		return attached(*m.Animation, channel.PartFile, "animation.mp4", "video/mp4")
	case m.Document != nil:
		if strings.HasPrefix(m.Document.MIME, "image/") {
			return attached(*m.Document, channel.PartImage, "image", "")
		}
		return attached(*m.Document, channel.PartFile, "document", "application/octet-stream")
	case m.Sticker != nil:
		if m.Sticker.Animated || m.Sticker.Video {
			return text(joined(" ", "[The person sent a sticker:", cmp.Or(m.Sticker.Emoji, "animated")) + "]")
		}
		return attached(m.Sticker.file, channel.PartImage, "sticker.webp", "image/webp")
	case m.Location != nil:
		where := fmt.Sprintf("%g, %g", m.Location.Latitude, m.Location.Longitude)
		if m.Venue != nil {
			where = joined(", ", m.Venue.Title, m.Venue.Address, where)
		}
		return text("[The person sent a location: " + where + "]")
	case m.Contact != nil:
		return text("[The person sent a contact: " + joined(", ", joined(" ", m.Contact.FirstName, m.Contact.LastName), m.Contact.Phone) + "]")
	case m.Dice != nil:
		return text(fmt.Sprintf("[The person sent %s: %d]", m.Dice.Emoji, m.Dice.Value))
	case m.Poll != nil:
		words := make([]string, len(m.Poll.Options))
		for i, o := range m.Poll.Options {
			words[i] = o.Text
		}
		return text("[The person sent a poll: " + m.Poll.Question + " " + strings.Join(words, "; ") + "]")
	case len(m.Story) > 0, len(m.PaidMedia) > 0, len(m.Checklist) > 0:
		return text("[The person sent a message of a kind that cannot be read here]")
	}
	// What is left is said by Telegram itself, such as a pinned message.
	return nil
}

// richText keeps the words of a formatted message: every string under a "text", one line for each block.
func richText(raw json.RawMessage) string {
	var in struct {
		Blocks []json.RawMessage `json:"blocks"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return ""
	}
	var lines []string
	for _, block := range in.Blocks {
		if line := strings.TrimSpace(wordsOf(block, false)); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// wordsOf reads the fields in the order of the message, which a map would lose.
func wordsOf(raw json.RawMessage, inText bool) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var out strings.Builder
	switch raw[0] {
	case '"':
		var s string
		if inText && json.Unmarshal(raw, &s) == nil {
			return s
		}
	case '[':
		_, _ = dec.Token()
		for dec.More() {
			var item json.RawMessage
			if dec.Decode(&item) != nil {
				break
			}
			words := wordsOf(item, inText)
			if !inText && words != "" && out.Len() > 0 {
				out.WriteString("\n")
			}
			out.WriteString(words)
		}
	case '{':
		_, _ = dec.Token()
		for dec.More() {
			key, err := dec.Token()
			var item json.RawMessage
			if err != nil || dec.Decode(&item) != nil {
				break
			}
			words := wordsOf(item, key == "text")
			if words != "" && out.Len() > 0 {
				out.WriteString("\n")
			}
			out.WriteString(words)
		}
	}
	return out.String()
}

func joined(sep string, words ...string) string {
	var kept []string
	for _, w := range words {
		if w != "" {
			kept = append(kept, w)
		}
	}
	return strings.Join(kept, sep)
}
