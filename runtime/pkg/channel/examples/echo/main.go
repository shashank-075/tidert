// Command echo is the smallest complete channel: it reads messages posted as JSON and posts answers to api_base.
package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

type account struct {
	apiBase string
	secret  string
}

type echo struct {
	mu       sync.RWMutex
	accounts map[string]account
}

func (e *echo) Info() channel.Info {
	return channel.Info{Name: "echo", Version: "1.0.0", Capabilities: channel.Capabilities{
		Text:    channel.TextCapability{MaxLength: 2000},
		Inbound: []channel.PartType{channel.PartText, channel.PartAudio, channel.PartImage, channel.PartFile},
		Files:   &channel.FileCapability{MaxBytes: 20 << 20},
		Choices: &channel.ChoiceCapability{Max: 3},
	}}
}

func (e *echo) Open(_ context.Context, in channel.Instance, _ channel.Host) error {
	base, _ := in.Config["api_base"].(string)
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		return channel.Errorf(channel.CodeConfig, "api_base must be an http(s) address")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.accounts[in.ID] = account{apiBase: strings.TrimRight(base, "/"), secret: in.Secrets["webhook_secret"]}
	return nil
}

func (e *echo) Close(_ context.Context, id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.accounts, id)
	return nil
}

func (e *echo) account(id string) (account, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	a, ok := e.accounts[id]
	if !ok {
		return account{}, channel.Errorf(channel.CodeInvalidParams, "no instance %q", id)
	}
	return a, nil
}

func (e *echo) Webhook(_ context.Context, req channel.WebhookRequest) (channel.WebhookResponse, error) {
	a, err := e.account(req.Instance)
	if err != nil {
		return channel.WebhookResponse{}, err
	}
	if subtle.ConstantTimeCompare([]byte(http.Header(req.Headers).Get("X-Echo-Secret")), []byte(a.secret)) != 1 {
		return channel.WebhookResponse{Status: http.StatusUnauthorized}, nil
	}
	var in struct {
		ID   string `json:"id"`
		From string `json:"from"`
		Text string `json:"text"`
		// Group is the id of the group the message comes from, if any.
		Group string `json:"group"`
		// Media is a file the platform serves at /media/{ref}.
		Media *channel.Part `json:"media"`
		// Choice is the id of a pressed button.
		Choice string `json:"choice"`
		// Human is true for what the owner of the account wrote to this person.
		Human bool `json:"human"`
	}
	if json.Unmarshal(req.Body, &in) != nil || in.ID == "" || in.From == "" {
		return channel.WebhookResponse{Status: http.StatusBadRequest}, nil
	}
	var parts []channel.Part
	if in.Text != "" {
		parts = append(parts, channel.Part{Type: channel.PartText, Text: in.Text})
	}
	if in.Media != nil {
		parts = append(parts, *in.Media)
	}
	chat := channel.Chat{ID: in.From, Kind: channel.ChatPrivate}
	if in.Group != "" {
		chat = channel.Chat{ID: in.Group, Kind: channel.ChatGroup}
	}
	kind := channel.EventMessage
	if in.Choice != "" {
		kind = channel.EventChoice
	}
	if in.Human {
		kind = channel.EventHuman
	}
	return channel.WebhookResponse{Status: http.StatusOK, Events: []channel.Event{{
		ID:     in.ID,
		Type:   kind,
		Choice: in.Choice,
		At:     time.Now().UTC(),
		Sender: channel.Party{ID: in.From},
		Chat:   chat,
		Parts:  parts,
	}}}, nil
}

func (e *echo) FetchMedia(ctx context.Context, p channel.MediaFetchParams) (channel.Media, error) {
	a, err := e.account(p.Instance)
	if err != nil {
		return channel.Media{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.apiBase+"/media/"+url.PathEscape(p.Ref), nil)
	if err != nil {
		return channel.Media{}, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return channel.Media{}, channel.Temporary(0, "the platform did not answer: %v", err)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500:
		return channel.Media{}, channel.Temporary(0, "the platform answered %d", res.StatusCode)
	case res.StatusCode != http.StatusOK:
		return channel.Media{}, channel.Errorf(channel.CodePlatform, "the platform has no such file (%d)", res.StatusCode)
	}
	f, err := os.Create(p.Path)
	if err != nil {
		return channel.Media{}, err
	}
	defer f.Close()
	from := io.Reader(res.Body)
	if p.MaxBytes > 0 {
		from = io.LimitReader(res.Body, p.MaxBytes+1)
	}
	size, err := io.Copy(f, from)
	if err != nil {
		return channel.Media{}, channel.Temporary(0, "the file was cut: %v", err)
	}
	if p.MaxBytes > 0 && size > p.MaxBytes {
		return channel.Media{}, channel.Errorf(channel.CodePlatform, "the file is larger than %d bytes", p.MaxBytes)
	}
	return channel.Media{MIME: res.Header.Get("Content-Type"), Size: size}, nil
}

func (e *echo) Send(ctx context.Context, p channel.SendParams) (channel.SendResult, error) {
	a, err := e.account(p.Instance)
	if err != nil {
		return channel.SendResult{}, err
	}
	out := map[string]any{"to": p.Target.ChatID}
	switch {
	case p.Message.Type == channel.MessageText:
		out["text"] = p.Message.Text
	case p.Message.Type == channel.MessageFile && p.Message.File != nil:
		content, err := os.ReadFile(p.Message.File.Path)
		if err != nil {
			return channel.SendResult{}, err
		}
		out["file"] = map[string]any{"name": p.Message.File.Name, "mime": p.Message.File.MIME, "content": content}
	case p.Message.Type == channel.MessageChoices:
		out["text"], out["choices"] = p.Message.Text, p.Message.Choices
	default:
		return channel.SendResult{}, channel.Errorf(channel.CodeUnsupported, "this channel does not send %q", p.Message.Type)
	}
	body, err := json.Marshal(out)
	if err != nil {
		return channel.SendResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.apiBase+"/messages", bytes.NewReader(body))
	if err != nil {
		return channel.SendResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", p.IdempotencyKey)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return channel.SendResult{}, channel.Temporary(0, "the platform did not answer: %v", err)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500:
		return channel.SendResult{}, channel.Temporary(0, "the platform answered %d", res.StatusCode)
	case res.StatusCode >= 300:
		return channel.SendResult{}, channel.Errorf(channel.CodePlatform, "the platform refused the message (%d)", res.StatusCode)
	}
	var sent struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(res.Body).Decode(&sent)
	return channel.SendResult{MessageID: sent.ID}, nil
}

func main() {
	if err := channel.Serve(context.Background(), &echo{accounts: map[string]account{}}); err != nil {
		log.Fatal(err)
	}
}
