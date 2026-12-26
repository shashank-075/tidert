package channelhost

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

type UsersMode string

const (
	// UsersLinked answers the senders who gave a link code. It is the default.
	UsersLinked UsersMode = "linked"
	// UsersAllowlist answers the listed senders.
	UsersAllowlist UsersMode = "allowlist"
	// UsersOpen answers everybody, each as a user of their own.
	UsersOpen UsersMode = "open"
)

// Users says who an instance answers, and what the others read.
type Users struct {
	Mode  UsersMode
	Allow []string

	UnknownText string
	LinkedText  string
	BadCodeText string

	Resolver Resolver
}

func (u Users) withDefaults() Users {
	if u.Mode == "" {
		u.Mode = UsersLinked
	}
	if u.UnknownText == "" {
		u.UnknownText = "I don't know this account yet. Send me the link code shown in the app."
	}
	if u.LinkedText == "" {
		u.LinkedText = "Your account is linked. You can write to me here."
	}
	if u.BadCodeText == "" {
		u.BadCodeText = "This code is wrong or has expired. Create a new one in the app."
	}
	return u
}

// Directory recognises senders from the links stored for each instance.
type Directory struct {
	links cq.Links
}

func NewDirectory(links cq.Links) *Directory { return &Directory{links: links} }

const codeLength = 10

var codeEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewCode creates a code that links whoever sends it to a user, once, before it expires. Only its hash is stored.
func (d *Directory) NewCode(ctx context.Context, instance, userID string, about []byte, lasts time.Duration) (string, error) {
	raw := make([]byte, codeLength)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	code := codeEncoding.EncodeToString(raw)[:codeLength]
	return code, d.links.SaveCode(ctx, instance, hashCode(code), userID, about, time.Now().Add(lasts))
}

func hashCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// codeIn reads the code of "/start <code>", sent as a command or as plain text, or of a message that is only a code.
func codeIn(ev channel.Event) (code string, asked bool) {
	if ev.Type == eventAsked {
		return "", false
	}
	text := messageText(ev)
	if ev.Type == channel.EventCommand && ev.Command != nil {
		if ev.Command.Name != "start" && ev.Command.Name != "/start" {
			return "", false
		}
		text, asked = ev.Command.Args, true
	} else if first, rest, _ := strings.Cut(strings.TrimSpace(text), " "); strings.EqualFold(first, "/start") {
		text, asked = rest, true
	}
	code = strings.ToUpper(strings.TrimSpace(text))
	if len(code) != codeLength {
		return "", asked
	}
	if _, err := codeEncoding.DecodeString(code + "AAAAAA"); err != nil {
		return "", asked
	}
	return code, asked
}

func (d *Directory) Identify(ctx context.Context, spec InstanceSpec, ev channel.Event, link *cq.Link) (Verdict, error) {
	link = spec.known(link)
	users := spec.Users.withDefaults()
	code, asked := codeIn(ev)
	if code != "" && (asked || link == nil) {
		linked, err := d.links.Redeem(ctx, spec.ID, hashCode(code), ev.Sender.ID)
		switch {
		case err != nil:
			return Verdict{}, channel.Temporary(0, "the code could not be read")
		// A linked sender's code is spent when this message is handled a second time after a crash.
		case linked != nil || link != nil:
			return Verdict{Replies: []string{users.LinkedText}, Linked: linked != nil}, nil
		case users.Mode == UsersLinked:
			return Verdict{Replies: []string{users.BadCodeText}}, nil
		}
	}
	if link == nil {
		if users.Mode == UsersLinked || (users.Mode == UsersAllowlist && !slices.Contains(users.Allow, ev.Sender.ID)) {
			return Verdict{Replies: []string{users.UnknownText}}, nil
		}
		link = &cq.Link{Instance: spec.ID, Sender: ev.Sender.ID, UserID: guestID(spec.ID, ev.Sender.ID)}
		if err := d.links.SaveLink(ctx, *link); err != nil {
			return Verdict{}, channel.Temporary(0, "the link could not be stored")
		}
	} else if users.Mode == UsersAllowlist && !slices.Contains(users.Allow, ev.Sender.ID) {
		return Verdict{Replies: []string{users.UnknownText}}, nil
	}
	if asked {
		return Verdict{Replies: []string{users.LinkedText}}, nil
	}
	person := Person{UserID: link.UserID, Conversation: link.Conversation}
	if link.UserID == guestID(spec.ID, ev.Sender.ID) {
		person.BilledTo = spec.Owner
	}
	if len(link.Context) > 0 {
		if err := json.Unmarshal(link.Context, &person.Context); err != nil {
			return Verdict{}, errors.New("the context of the link is not a JSON object")
		}
	}
	return Verdict{Person: &person}, nil
}

// guestID names a sender without spelling their phone number or handle in the runtime's user ids.
func guestID(instance, sender string) string {
	sum := sha256.Sum256([]byte(instance + "\x00" + sender))
	return "channel-" + hex.EncodeToString(sum[:16])
}

func (d *Directory) KeepConversation(ctx context.Context, spec InstanceSpec, sender, chat string, person Person) error {
	return d.links.SetConversation(ctx, cq.Link{Instance: spec.ID, Sender: sender, UserID: person.UserID, Conversation: person.Conversation, Chat: chat})
}

func (d *Directory) Tell(ctx context.Context, link cq.Link, text string, limit int, items ...cq.NewItem) (bool, error) {
	return d.links.Tell(ctx, link, text, limit, items...)
}

func (d *Directory) ClearTold(ctx context.Context, instance, sender string, read []byte) error {
	return d.links.ClearTold(ctx, instance, sender, read)
}

func (d *Directory) KeepLink(ctx context.Context, link cq.Link) error {
	return d.links.SaveLink(ctx, link)
}

func (d *Directory) KeepAsk(ctx context.Context, instance, sender string, ask []byte) error {
	return d.links.SetAsk(ctx, instance, sender, ask)
}
