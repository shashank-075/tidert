// Package channeltest is the conformance suite of the channel protocol: it starts a plugin against a fake
// platform and exercises what the plugin announces, from the cases in its conformance.yaml.
package channeltest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

const CasesFile = "conformance.yaml"

// Cases is what only the plugin's author knows. "{{platform}}" in a config value is the fake platform's address.
type Cases struct {
	Config map[string]any `yaml:"config"`
	// Reply is what the fake platform answers to the plugin's calls.
	Reply    string        `yaml:"reply"`
	Webhooks []WebhookCase `yaml:"webhooks"`
	Sends    []SendCase    `yaml:"sends"`
}

type WebhookCase struct {
	Name    string              `yaml:"name"`
	Method  string              `yaml:"method"`
	Query   map[string][]string `yaml:"query"`
	Headers map[string]string   `yaml:"headers"`
	Body    string              `yaml:"body"`
	Status  int                 `yaml:"status"`
	// Events is how many events the post carries.
	Events int `yaml:"events"`
}

type SendCase struct {
	Chat string `yaml:"chat"`
	Text string `yaml:"text"`
	// Path must be part of a request the fake platform receives.
	Path string `yaml:"path"`
}

type Result struct {
	Name string
	Err  error
}

// Run checks the built plugin in dir inside a test.
func Run(t *testing.T, dir string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	results, err := Check(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		t.Run(r.Name, func(t *testing.T) {
			if r.Err != nil {
				t.Error(r.Err)
			}
		})
	}
}

type platform struct {
	mu     sync.Mutex
	paths  []string
	status int
	reply  string
}

func (p *platform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.paths = append(p.paths, r.URL.Path)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(p.status)
	_, _ = io.WriteString(w, p.reply)
}

func (p *platform) set(status int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status, p.paths = status, nil
}

func (p *platform) received(path string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.ContainsFunc(p.paths, func(got string) bool { return strings.Contains(got, path) })
}

// host keeps what a plugin asks the runtime to keep, and takes its events.
type host struct {
	mu     sync.Mutex
	values map[string]json.RawMessage
}

func (h *host) answer(_ context.Context, method string, raw json.RawMessage) (any, error) {
	if method == channel.MethodEvents {
		return struct{}{}, nil
	}
	if method != channel.MethodStateGet && method != channel.MethodStateSet {
		return nil, channel.Errorf(channel.CodeMethodNotFound, "unknown method %q", method)
	}
	var in channel.StateParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, channel.Errorf(channel.CodeInvalidParams, "%v", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if method == channel.MethodStateGet {
		return channel.StateResult{Value: h.values[in.Instance+"\n"+in.Key]}, nil
	}
	if h.values == nil {
		h.values = map[string]json.RawMessage{}
	}
	h.values[in.Instance+"\n"+in.Key] = in.Value
	return struct{}{}, nil
}

// Check returns one result per thing verified; the error means the suite could not run at all.
func Check(ctx context.Context, dir string) ([]Result, error) {
	manifest, err := channel.LoadManifest(dir)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, CasesFile))
	if err != nil {
		return nil, err
	}
	var cases Cases
	if err := yaml.Unmarshal(raw, &cases); err != nil {
		return nil, fmt.Errorf("%s: %w", CasesFile, err)
	}

	fake := &platform{status: http.StatusOK, reply: cases.Reply}
	server := httptest.NewServer(fake)
	defer server.Close()
	values := map[string]any{}
	for k, v := range cases.Config {
		if s, ok := v.(string); ok {
			v = strings.ReplaceAll(s, "{{platform}}", server.URL)
		}
		values[k] = v
	}

	var results []Result
	add := func(name string, err error) { results = append(results, Result{Name: name, Err: err}) }

	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	proc, err := channel.Launch(ctx, manifest, new(host).answer, quiet)
	add("starts and agrees on a protocol version", err)
	if err != nil {
		return results, nil
	}
	defer proc.Kill()
	caps := proc.Info.Capabilities

	version := error(nil)
	if proc.Info.Version != manifest.Version {
		version = fmt.Errorf("the program says version %s, channel.yaml says %s", proc.Info.Version, manifest.Version)
	}
	add("reports the manifest's version", version)

	add("answers method-not-found to a method it does not know, and stays up",
		wantCode(proc.Call(ctx, "a.method.of.tomorrow", struct{}{}, nil), channel.CodeMethodNotFound))
	add("ignores a field it does not know",
		proc.Call(ctx, channel.MethodHealth, map[string]any{"instance": "none", "added_later": true}, nil))

	err = proc.Call(ctx, channel.MethodInstanceOpen, channel.Instance{ID: "empty"}, nil)
	if err == nil {
		err = errors.New("opened with no configuration")
	} else {
		err = wantCode(err, channel.CodeConfig)
	}
	add("refuses an instance with no configuration", err)

	config, secrets, err := manifest.SplitConfig(values)
	if err == nil {
		err = proc.Call(ctx, channel.MethodInstanceOpen, channel.Instance{ID: "test", Config: config, Secrets: secrets, WebhookURL: server.URL + "/channels/test"}, nil)
	}
	add("opens the instance of the cases", err)
	if err != nil {
		return results, nil
	}

	for _, c := range cases.Webhooks {
		headers := map[string][]string{}
		for k, v := range c.Headers {
			headers[http.CanonicalHeaderKey(k)] = []string{v}
		}
		method := c.Method
		if method == "" {
			method = http.MethodPost
		}
		var answer channel.WebhookResponse
		err := proc.Call(ctx, channel.MethodWebhook, channel.WebhookRequest{Instance: "test", Method: method, Query: c.Query, Headers: headers, Body: []byte(c.Body)}, &answer)
		if err == nil {
			err = checkWebhook(c, answer)
		}
		add("webhook: "+c.Name, err)
	}

	for i, c := range cases.Sends {
		params := channel.SendParams{Instance: "test", Target: channel.Target{ChatID: c.Chat}, Message: channel.Message{Type: channel.MessageText, Text: c.Text}, IdempotencyKey: fmt.Sprintf("conformance:%d", i)}
		fake.set(http.StatusOK)
		err := proc.Call(ctx, channel.MethodSend, params, nil)
		if err == nil && !fake.received(c.Path) {
			err = fmt.Errorf("the platform received no request on %q", c.Path)
		}
		add(fmt.Sprintf("send %d reaches the platform", i+1), err)

		fake.set(http.StatusServiceUnavailable)
		err = proc.Call(ctx, channel.MethodSend, params, nil)
		if !channel.IsRetryable(err) {
			err = fmt.Errorf("a platform answering 503 must give a retryable error, got %v", err)
		} else {
			err = nil
		}
		add(fmt.Sprintf("send %d is retryable when the platform is down", i+1), err)
		fake.set(http.StatusOK)
	}

	if caps.Typing {
		add("shows typing, as announced", proc.Call(ctx, channel.MethodTyping, channel.TypingParams{Instance: "test", Target: channel.Target{ChatID: "conformance"}}, nil))
	}
	if slices.ContainsFunc(caps.Inbound, func(t channel.PartType) bool { return t != channel.PartText }) {
		err := proc.Call(ctx, channel.MethodMediaFetch, channel.MediaFetchParams{Instance: "test", Ref: "missing", Path: filepath.Join(os.TempDir(), "channel-conformance-media")}, nil)
		var e *channel.Error
		if errors.As(err, &e) && e.Code == channel.CodeMethodNotFound {
			err = errors.New("announces media but has no media.fetch")
		} else {
			err = nil
		}
		add("fetches media, as announced", err)
	}

	add("closes the instance", proc.Call(ctx, channel.MethodInstanceClose, channel.InstanceRef{Instance: "test"}, nil))
	stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	proc.Stop(stopCtx)
	err = nil
	if stopCtx.Err() != nil {
		err = errors.New("still running 5 s after shutdown")
	}
	add("leaves on shutdown", err)
	return results, nil
}

func checkWebhook(c WebhookCase, answer channel.WebhookResponse) error {
	if answer.Status != c.Status {
		return fmt.Errorf("status %d, want %d", answer.Status, c.Status)
	}
	if len(answer.Events) != c.Events {
		return fmt.Errorf("%d events, want %d", len(answer.Events), c.Events)
	}
	for _, e := range answer.Events {
		if e.ID == "" || e.Type == "" || e.Sender.ID == "" || e.Chat.ID == "" {
			return fmt.Errorf("an event needs id, type, sender.id and chat.id: %+v", e)
		}
	}
	return nil
}

func wantCode(err error, code int) error {
	var e *channel.Error
	if errors.As(err, &e) && e.Code == code {
		return nil
	}
	return fmt.Errorf("want error code %d, got %v", code, err)
}
