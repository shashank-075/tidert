// Command echo is the smallest complete channel: it reads messages posted as JSON and posts answers to api_base.
package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"log"
	"net/http"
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
		Inbound: []channel.PartType{channel.PartText},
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
	}
	if json.Unmarshal(req.Body, &in) != nil || in.ID == "" || in.From == "" {
		return channel.WebhookResponse{Status: http.StatusBadRequest}, nil
	}
	return channel.WebhookResponse{Status: http.StatusOK, Events: []channel.Event{{
		ID:     in.ID,
		Type:   channel.EventMessage,
		At:     time.Now().UTC(),
		Sender: channel.Party{ID: in.From},
		Chat:   channel.Chat{ID: in.From, Kind: channel.ChatPrivate},
		Parts:  []channel.Part{{Type: channel.PartText, Text: in.Text}},
	}}}, nil
}

func (e *echo) Send(ctx context.Context, p channel.SendParams) (channel.SendResult, error) {
	a, err := e.account(p.Instance)
	if err != nil {
		return channel.SendResult{}, err
	}
	if p.Message.Type != channel.MessageText {
		return channel.SendResult{}, channel.Errorf(channel.CodeUnsupported, "this channel sends text only")
	}
	body, err := json.Marshal(map[string]string{"to": p.Target.ChatID, "text": p.Message.Text})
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
	var out struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return channel.SendResult{MessageID: out.ID}, nil
}

func main() {
	if err := channel.Serve(context.Background(), &echo{accounts: map[string]account{}}); err != nil {
		log.Fatal(err)
	}
}
