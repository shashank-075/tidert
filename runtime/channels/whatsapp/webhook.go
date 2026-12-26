package main

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

type payload struct {
	Entry []struct {
		Changes []struct {
			Value value `json:"value"`
		} `json:"changes"`
	} `json:"entry"`
}

type value struct {
	Metadata struct {
		PhoneNumberID string `json:"phone_number_id"`
	} `json:"metadata"`
	Contacts []struct {
		WaID    string `json:"wa_id"`
		UserID  string `json:"user_id"`
		Profile struct {
			Name string `json:"name"`
		} `json:"profile"`
	} `json:"contacts"`
	Messages []message `json:"messages"`
	Statuses []status  `json:"statuses"`
	// Echoes are what the owner of the number wrote in the WhatsApp Business app.
	Echoes []message `json:"message_echoes"`
}

type message struct {
	ID string `json:"id"`
	// From is the phone number. It is absent when the person has a username and WhatsApp hides the number.
	From string `json:"from"`
	// FromUserID is the id WhatsApp gives the person for this business.
	FromUserID string `json:"from_user_id"`
	// To and ToUserID are the person an echo was written to.
	To        string `json:"to"`
	ToUserID  string `json:"to_user_id"`
	GroupID   string `json:"group_id"`
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`

	Text struct {
		Body string `json:"body"`
	} `json:"text"`
	Image       *media `json:"image"`
	Audio       *media `json:"audio"`
	Video       *media `json:"video"`
	Document    *media `json:"document"`
	Sticker     *media `json:"sticker"`
	Interactive struct {
		ButtonReply *reply `json:"button_reply"`
		ListReply   *reply `json:"list_reply"`
	} `json:"interactive"`
	Button struct {
		Text string `json:"text"`
	} `json:"button"`
	Location *struct {
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
		Name      string  `json:"name"`
		Address   string  `json:"address"`
	} `json:"location"`
	Contacts []struct {
		Name struct {
			Formatted string `json:"formatted_name"`
		} `json:"name"`
		Phones []struct {
			Phone string `json:"phone"`
		} `json:"phones"`
		Emails []struct {
			Email string `json:"email"`
		} `json:"emails"`
	} `json:"contacts"`
}

type media struct {
	ID       string `json:"id"`
	MIME     string `json:"mime_type"`
	Filename string `json:"filename"`
	Caption  string `json:"caption"`
}

type reply struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type status struct {
	ID              string     `json:"id"`
	Status          string     `json:"status"`
	Timestamp       string     `json:"timestamp"`
	RecipientID     string     `json:"recipient_id"`
	RecipientUserID string     `json:"recipient_user_id"`
	Errors          []apiError `json:"errors"`
}

func (p *plugin) Webhook(ctx context.Context, req channel.WebhookRequest) (channel.WebhookResponse, error) {
	a, err := p.account(req.Instance)
	if err != nil {
		return channel.WebhookResponse{}, err
	}
	switch req.Method {
	case http.MethodGet:
		return a.verify(req.Query), nil
	case http.MethodPost:
	default:
		return channel.WebhookResponse{Status: http.StatusMethodNotAllowed}, nil
	}
	if !signed(a.appSecret, req.Body, http.Header(req.Headers).Get("X-Hub-Signature-256")) {
		return channel.WebhookResponse{Status: http.StatusUnauthorized}, nil
	}
	var in payload
	if err := json.Unmarshal(req.Body, &in); err != nil {
		return channel.WebhookResponse{Status: http.StatusBadRequest}, nil
	}
	out := channel.WebhookResponse{Status: http.StatusOK}
	for _, entry := range in.Entry {
		for _, change := range entry.Changes {
			v := change.Value
			if len(v.Messages) == 0 && len(v.Statuses) == 0 && len(v.Echoes) == 0 {
				continue
			}
			// Meta posts all the numbers of an app to one address.
			to := p.at(a, v.Metadata.PhoneNumberID)
			if to == nil {
				log.Printf("instance %s: a message for the number %q was left out: no account here serves it", a.id, v.Metadata.PhoneNumberID)
				continue
			}
			events, err := to.events(ctx, v)
			switch {
			case err != nil:
				return channel.WebhookResponse{}, err
			case to == a:
				out.Events = append(out.Events, events...)
			case len(events) > 0:
				// Meta is answered once they are stored. When one account fails it posts them all again, and those
				// already stored are not stored twice.
				if err := a.host.Events(ctx, to.id, events); err != nil {
					return channel.WebhookResponse{}, err
				}
			}
		}
	}
	return out, nil
}

// verify answers the request Meta makes when the webhook is set.
func (a *account) verify(query map[string][]string) channel.WebhookResponse {
	q := url.Values(query)
	if q.Get("hub.mode") != "subscribe" || subtle.ConstantTimeCompare([]byte(q.Get("hub.verify_token")), []byte(a.verifyToken)) != 1 {
		return channel.WebhookResponse{Status: http.StatusForbidden}
	}
	return channel.WebhookResponse{Status: http.StatusOK, Headers: map[string]string{"Content-Type": "text/plain"}, Body: []byte(q.Get("hub.challenge"))}
}

func signed(secret string, body []byte, header string) bool {
	given, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(given, mac.Sum(nil))
}

func (a *account) events(ctx context.Context, v value) ([]channel.Event, error) {
	var out []channel.Event
	for _, m := range v.Messages {
		ev, ok := read(m)
		if !ok || m.ID == "" {
			continue
		}
		sender, err := a.people.id(ctx, a, m.From, m.FromUserID)
		if err != nil {
			return nil, err
		}
		if sender == "" {
			continue
		}
		ev.ID, ev.At = m.ID, when(m.Timestamp)
		ev.Sender = channel.Party{ID: sender, Name: nameOf(v, m)}
		ev.Chat = channel.Chat{ID: sender, Kind: channel.ChatPrivate}
		if m.GroupID != "" {
			ev.Chat = channel.Chat{ID: m.GroupID, Kind: channel.ChatGroup}
		}
		out = append(out, ev)
	}
	for _, m := range v.Echoes {
		if m.ID == "" || m.Type == "edit" || m.Type == "revoke" {
			continue
		}
		ev, ok := read(m)
		if !ok {
			continue
		}
		for i := range ev.Parts {
			ev.Parts[i].Text = strings.Replace(ev.Parts[i].Text, "[The person sent ", "[The human sent ", 1)
		}
		person, err := a.people.id(ctx, a, m.To, m.ToUserID)
		if err != nil {
			return nil, err
		}
		if person == "" {
			continue
		}
		ev.ID, ev.At, ev.Type = m.ID, when(m.Timestamp), channel.EventHuman
		ev.Sender = channel.Party{ID: person}
		ev.Chat = channel.Chat{ID: person, Kind: channel.ChatPrivate}
		out = append(out, ev)
	}
	for _, s := range v.Statuses {
		to := cmp.Or(s.RecipientID, s.RecipientUserID)
		// The other states would store three rows for each message sent, and nothing reads them.
		if s.Status != "failed" || s.ID == "" || to == "" {
			continue
		}
		why := "WhatsApp did not deliver it"
		if len(s.Errors) > 0 {
			why = s.Errors[0].words()
		}
		out = append(out, channel.Event{
			ID: s.ID + ":failed", Type: channel.EventStatus, At: when(s.Timestamp),
			Sender: channel.Party{ID: to}, Chat: channel.Chat{ID: to, Kind: channel.ChatPrivate},
			Status: &channel.Status{MessageID: s.ID, State: s.Status, Error: why},
		})
	}
	return out, nil
}

func nameOf(v value, m message) string {
	for _, c := range v.Contacts {
		if (c.WaID != "" && c.WaID == m.From) || (c.UserID != "" && c.UserID == m.FromUserID) {
			return c.Profile.Name
		}
	}
	return ""
}

func when(seconds string) time.Time {
	n, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil {
		return time.Now().UTC()
	}
	return time.Unix(n, 0).UTC()
}

// read turns a message into an event. It is false for what calls for no answer.
func read(m message) (channel.Event, bool) {
	text := func(s string) (channel.Event, bool) {
		return channel.Event{Type: channel.EventMessage, Parts: []channel.Part{{Type: channel.PartText, Text: s}}}, true
	}
	file := func(f *media, kind channel.PartType, name string) (channel.Event, bool) {
		ev := channel.Event{Type: channel.EventMessage}
		if f.Caption != "" {
			ev.Parts = append(ev.Parts, channel.Part{Type: channel.PartText, Text: f.Caption})
		}
		ev.Parts = append(ev.Parts, channel.Part{Type: kind, Ref: f.ID, MIME: f.MIME, Name: cmp.Or(f.Filename, name+extension(f.MIME))})
		return ev, true
	}
	switch {
	case m.Type == "reaction", m.Type == "system":
		return channel.Event{}, false
	case m.Type == "text":
		return text(m.Text.Body)
	case m.Type == "button":
		return text(m.Button.Text)
	case m.Image != nil:
		return file(m.Image, channel.PartImage, "image")
	case m.Sticker != nil:
		return file(m.Sticker, channel.PartImage, "sticker")
	case m.Audio != nil:
		return file(m.Audio, channel.PartAudio, "voice")
	case m.Video != nil:
		return file(m.Video, channel.PartFile, "video")
	case m.Document != nil:
		return file(m.Document, channel.PartFile, "document")
	case m.Interactive.ButtonReply != nil:
		return chosen(*m.Interactive.ButtonReply), true
	case m.Interactive.ListReply != nil:
		return chosen(*m.Interactive.ListReply), true
	case m.Location != nil:
		l := m.Location
		words := joined(", ", l.Name, l.Address, fmt.Sprintf("%g, %g", l.Latitude, l.Longitude))
		return text("[The person sent a location: " + words + "]")
	case len(m.Contacts) > 0:
		var cards []string
		for _, c := range m.Contacts {
			card := []string{c.Name.Formatted}
			for _, p := range c.Phones {
				card = append(card, p.Phone)
			}
			for _, e := range c.Emails {
				card = append(card, e.Email)
			}
			cards = append(cards, joined(", ", card...))
		}
		return text("[The person sent a contact: " + strings.Join(cards, "; ") + "]")
	}
	return text("[The person sent a message of a kind that cannot be read here: " + m.Type + "]")
}

func chosen(r reply) channel.Event {
	return channel.Event{Type: channel.EventChoice, Choice: r.ID, Parts: []channel.Part{{Type: channel.PartText, Text: r.Title}}}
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

func extension(mime string) string {
	kind, _, _ := strings.Cut(mime, ";")
	return map[string]string{
		"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp",
		"audio/ogg": ".ogg", "audio/mpeg": ".mp3", "audio/mp4": ".m4a", "audio/aac": ".aac", "audio/amr": ".amr",
		"video/mp4": ".mp4", "video/3gpp": ".3gp", "application/pdf": ".pdf",
	}[strings.TrimSpace(kind)]
}
