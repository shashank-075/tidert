// Command whatsapp is the WhatsApp channel, through the Meta Cloud API.
package main

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"strings"
	"sync"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

const (
	defaultAPIBase = "https://graph.facebook.com"
	defaultVersion = "v27.0"
	maxFileBytes   = 100 << 20
)

type plugin struct {
	mu       sync.RWMutex
	accounts map[string]*account
	// numbers finds an account of a provider that has many, by the number Meta names.
	numbers map[number]*account
}

type number struct{ provider, phoneID string }

// account is one business phone number.
type account struct {
	id string
	// provider is empty for the only number of a provider.
	provider string
	// shared takes the webhook of all the numbers of the provider and has none itself.
	shared      bool
	phoneID     string
	token       string
	appSecret   string
	verifyToken string
	listButton  string
	// api is the address of the Graph API, its version included.
	api     string
	version string
	// anyHost lets media come from any address: only when api_base is not Meta's.
	anyHost bool
	host    channel.Host
	people  people
}

func (p *plugin) Info() channel.Info {
	return channel.Info{Name: "whatsapp", Version: "1.0.0", Capabilities: channel.Capabilities{
		Text:          channel.TextCapability{MaxLength: 4096},
		Inbound:       []channel.PartType{channel.PartText, channel.PartAudio, channel.PartImage, channel.PartFile},
		Files:         &channel.FileCapability{MaxBytes: maxFileBytes},
		Choices:       &channel.ChoiceCapability{Max: maxRows},
		Typing:        true,
		TypingSeconds: 25,
		Templates:     true,
		// WhatsApp takes free messages for a day after the person's last one.
		ReplyWindowSeconds: 24 * 60 * 60,
		SenderID:           channel.SenderPhone,
	}}
}

func (p *plugin) Open(ctx context.Context, in channel.Instance, host channel.Host) error {
	setting := func(name string) string {
		v, ok := in.Config[name]
		if !ok || v == nil {
			return ""
		}
		return strings.TrimSpace(fmt.Sprint(v))
	}
	a := &account{
		id: in.ID, provider: in.Provider, shared: in.Shared, phoneID: setting("phone_number_id"), host: host,
		token: in.Secrets["access_token"], appSecret: in.Secrets["app_secret"], verifyToken: in.Secrets["verify_token"],
		listButton: cut(cmp.Or(setting("list_button"), "Choose"), maxButtonTitle),
	}
	switch {
	case a.shared && (a.appSecret == "" || a.verifyToken == ""):
		return channel.Errorf(channel.CodeConfig, "app_secret and verify_token are required")
	case a.shared:
	case a.phoneID == "" || strings.Trim(a.phoneID, "0123456789") != "":
		return channel.Errorf(channel.CodeConfig, "phone_number_id must be the number's id in Meta's API setup page: digits only, and not the phone number")
	case a.token == "" || a.appSecret == "" || a.verifyToken == "":
		return channel.Errorf(channel.CodeConfig, "access_token, app_secret and verify_token are required")
	}
	base := strings.TrimRight(cmp.Or(setting("api_base"), defaultAPIBase), "/")
	if !strings.HasPrefix(base, "https://") && !strings.HasPrefix(base, "http://") {
		return channel.Errorf(channel.CodeConfig, "api_base must be an http(s) address")
	}
	a.anyHost = base != defaultAPIBase
	a.version = cmp.Or(setting("api_version"), defaultVersion)
	if !versionForm.MatchString(a.version) {
		return channel.Errorf(channel.CodeConfig, "api_version must be a version of Meta's Graph API, such as %s", defaultVersion)
	}
	a.api = base + "/" + a.version
	if in.New {
		if err := a.owned(ctx); err != nil {
			return err
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	at := number{a.provider, a.phoneID}
	if other := p.numbers[at]; a.provider != "" && other != nil && other.id != a.id {
		return channel.Errorf(channel.CodeConfig, "this number is already connected")
	}
	p.forget(in.ID)
	p.accounts[in.ID] = a
	if a.provider != "" {
		if p.numbers == nil {
			p.numbers = map[number]*account{}
		}
		p.numbers[at] = a
	}
	return nil
}

// forget drops an account. p.mu is held.
func (p *plugin) forget(id string) {
	if a, ok := p.accounts[id]; ok {
		if at := (number{a.provider, a.phoneID}); p.numbers[at] == a {
			delete(p.numbers, at)
		}
		delete(p.accounts, id)
	}
}

// at returns the account that serves a number: this one, or one of those that share its webhook. nil when there is none.
func (p *plugin) at(a *account, phoneID string) *account {
	if !a.shared {
		if phoneID == a.phoneID {
			return a
		}
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.numbers[number{a.id, phoneID}]
}

func (p *plugin) Close(_ context.Context, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.forget(id)
	return nil
}

func (p *plugin) account(id string) (*account, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	a, ok := p.accounts[id]
	if !ok {
		return nil, channel.Errorf(channel.CodeInvalidParams, "no instance %q", id)
	}
	return a, nil
}

func main() {
	if err := channel.Serve(context.Background(), &plugin{accounts: map[string]*account{}}); err != nil {
		log.Fatal(err)
	}
}
