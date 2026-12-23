// Command telegram is the Telegram channel, through the Bot API.
package main

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"strings"
	"sync"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

const (
	defaultAPIBase = "https://api.telegram.org"
	maxFileBytes   = 50 << 20
	maxDownload    = 20 << 20
	// maxButtons keeps a message readable. Beyond it the runtime asks in words.
	maxButtons = 20
)

const (
	modeAuto    = "auto"
	modeWebhook = "webhook"
	modePolling = "polling"
)

// updateKinds are the updates read. Telegram sends no other.
var updateKinds = []string{"message", "callback_query"}

type plugin struct {
	mu   sync.RWMutex
	bots map[string]*bot
}

// bot is one Telegram bot.
type bot struct {
	id    string
	token string
	base  string
	// secret comes back with every post of Telegram.
	secret string
	host   channel.Host
	// stop ends the polling, if there is one.
	stop context.CancelFunc
}

func (p *plugin) Info() channel.Info {
	return channel.Info{Name: "telegram", Version: "1.0.0", Capabilities: channel.Capabilities{
		Text:          channel.TextCapability{MaxLength: 4096},
		Inbound:       []channel.PartType{channel.PartText, channel.PartAudio, channel.PartImage, channel.PartFile},
		Files:         &channel.FileCapability{MaxBytes: maxFileBytes},
		Choices:       &channel.ChoiceCapability{Max: maxButtons},
		Typing:        true,
		TypingSeconds: 5,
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
	b := &bot{id: in.ID, token: strings.TrimSpace(in.Secrets["token"]), host: host, stop: func() {}}
	if number, key, ok := strings.Cut(b.token, ":"); !ok || number == "" || key == "" || strings.ContainsAny(b.token, "/?# \n") {
		return channel.Errorf(channel.CodeConfig, "token must be the token @BotFather gives, such as 123456:ABC-DEF")
	}
	b.base = strings.TrimRight(cmp.Or(setting("api_base"), defaultAPIBase), "/")
	if !strings.HasPrefix(b.base, "https://") && !strings.HasPrefix(b.base, "http://") {
		return channel.Errorf(channel.CodeConfig, "api_base must be an http(s) address")
	}
	mac := hmac.New(sha256.New, []byte(b.token))
	mac.Write([]byte("webhook of " + in.ID))
	b.secret = hex.EncodeToString(mac.Sum(nil))

	// Two pollers of one bot refuse each other.
	p.forget(in.ID)
	asked := cmp.Or(setting("mode"), modeAuto)
	mode := asked
	if mode == modeAuto {
		if mode = modePolling; strings.HasPrefix(in.WebhookURL, "https://") {
			mode = modeWebhook
		}
	}
	var err error
	switch mode {
	case modeWebhook:
		if in.WebhookURL == "" {
			return channel.Errorf(channel.CodeConfig, "mode webhook needs the public address of the runtime: set background.public_url")
		}
		err = b.call(ctx, "setWebhook", map[string]any{"url": in.WebhookURL, "secret_token": b.secret, "allowed_updates": updateKinds}, nil)
	case modePolling:
		err = b.leaveWebhook(ctx, asked == modePolling)
	default:
		return channel.Errorf(channel.CodeConfig, "mode must be auto, webhook or polling")
	}
	if err != nil {
		return opening(err)
	}
	if mode == modePolling {
		var polling context.Context
		polling, b.stop = context.WithCancel(context.Background())
		safego.Go("telegram.poll", func() { b.poll(polling) })
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bots[in.ID] = b
	return nil
}

// leaveWebhook makes polling possible. The bot may be serving elsewhere, so its webhook is removed only when polling was
// asked for by name.
func (b *bot) leaveWebhook(ctx context.Context, asked bool) error {
	var now struct {
		URL string `json:"url"`
	}
	if err := b.call(ctx, "getWebhookInfo", nil, &now); err != nil || now.URL == "" {
		return err
	}
	if !asked {
		return channel.Errorf(channel.CodeConfig, "this bot already sends its messages to a webhook, maybe that of another server: use another bot, or set mode to polling to remove the webhook")
	}
	return b.call(ctx, "deleteWebhook", nil, nil)
}

func (p *plugin) forget(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if b, ok := p.bots[id]; ok {
		b.stop()
		delete(p.bots, id)
	}
}

// Close leaves the webhook: another instance of the runtime may be serving the bot, and Telegram keeps the messages
// for the next one.
func (p *plugin) Close(_ context.Context, id string) error {
	p.forget(id)
	return nil
}

func (p *plugin) bot(id string) (*bot, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	b, ok := p.bots[id]
	if !ok {
		return nil, channel.Errorf(channel.CodeInvalidParams, "no instance %q", id)
	}
	return b, nil
}

func main() {
	if err := channel.Serve(context.Background(), &plugin{bots: map[string]*bot{}}); err != nil {
		log.Fatal(err)
	}
}
