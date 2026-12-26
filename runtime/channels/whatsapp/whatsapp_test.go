package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/channel"
	"github.com/tidert/tidert/runtime/pkg/channel/channeltest"
)

func TestConformance(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if out, err := exec.Command("go", "build", "-o", filepath.Join(dir, "whatsapp"), ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, name := range []string{channel.ManifestFile, channeltest.CasesFile} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	channeltest.Run(t, dir)
}

type state struct {
	mu     sync.Mutex
	values map[string]json.RawMessage
	reads  int
	down   bool
	given  []string
}

func (s *state) Events(_ context.Context, instance string, events []channel.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ev := range events {
		s.given = append(s.given, instance+":"+ev.ID)
	}
	return nil
}

func (s *state) State(_ context.Context, _, key string) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.down {
		return nil, errors.New("down")
	}
	return s.values[key], nil
}

func (s *state) SetState(_ context.Context, _, key string, value json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values[key] = value
	return nil
}

func open(t *testing.T, api string, host channel.Host) *plugin {
	t.Helper()
	p := &plugin{accounts: map[string]*account{}}
	err := p.Open(t.Context(), channel.Instance{ID: "one", Config: map[string]any{"phone_number_id": 1001, "api_base": api},
		Secrets: map[string]string{"access_token": "tok", "app_secret": "sec", "verify_token": "ver"}}, host)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func post(t *testing.T, p *plugin, value string) (channel.WebhookResponse, error) {
	t.Helper()
	body := []byte(`{"entry":[{"changes":[{"value":{"metadata":{"phone_number_id":"1001"},` + value + `}}]}]}`)
	mac := hmac.New(sha256.New, []byte("sec"))
	mac.Write(body)
	return p.Webhook(t.Context(), channel.WebhookRequest{Instance: "one", Method: http.MethodPost, Body: body,
		Headers: map[string][]string{"X-Hub-Signature-256": {"sha256=" + hex.EncodeToString(mac.Sum(nil))}}})
}

func one(t *testing.T, p *plugin, value string) channel.Event {
	t.Helper()
	got, err := post(t, p, value)
	if err != nil || got.Status != http.StatusOK || len(got.Events) != 1 {
		t.Fatalf("%s\ngave %+v, %v", value, got, err)
	}
	return got.Events[0]
}

func TestEveryKindOfMessageIsRead(t *testing.T) {
	t.Parallel()
	p := open(t, "http://unused", &state{values: map[string]json.RawMessage{}})
	for body, want := range map[string]string{
		`"type":"text","text":{"body":"hi"}`:                                                                      "message|text:hi",
		`"type":"image","image":{"id":"m1","mime_type":"image/jpeg","caption":"look"}`:                            "message|text:look|image:m1:image.jpg",
		`"type":"audio","audio":{"id":"m2","mime_type":"audio/ogg; codecs=opus","voice":true}`:                    "message|audio:m2:voice.ogg",
		`"type":"document","document":{"id":"m3","mime_type":"application/pdf","filename":"rider.pdf"}`:           "message|file:m3:rider.pdf",
		`"type":"video","video":{"id":"m4","mime_type":"video/mp4"}`:                                              "message|file:m4:video.mp4",
		`"type":"sticker","sticker":{"id":"m5","mime_type":"image/webp"}`:                                         "message|image:m5:sticker.webp",
		`"type":"interactive","interactive":{"type":"button_reply","button_reply":{"id":"b.1","title":"Yes"}}`:    "choice=b.1|text:Yes",
		`"type":"interactive","interactive":{"type":"list_reply","list_reply":{"id":"b.2","title":"No"}}`:         "choice=b.2|text:No",
		`"type":"button","button":{"text":"Confirm","payload":"x"}`:                                               "message|text:Confirm",
		`"type":"location","location":{"latitude":48.85,"longitude":2.35,"name":"Club"}`:                          "message|text:[The person sent a location: Club, 48.85, 2.35]",
		`"type":"contacts","contacts":[{"name":{"formatted_name":"Ana"},"phones":[{"phone":"+44 7700 900123"}]}]`: "message|text:[The person sent a contact: Ana, +44 7700 900123]",
		`"type":"unsupported","errors":[{"code":131051}]`:                                                         "message|text:[The person sent a message of a kind that cannot be read here: unsupported]",
	} {
		ev := one(t, p, `"contacts":[{"wa_id":"336","profile":{"name":"Sam"}}],"messages":[{"id":"w","from":"336","timestamp":"1798000000",`+body+`}]`)
		got := string(ev.Type)
		if ev.Choice != "" {
			got += "=" + ev.Choice
		}
		for _, part := range ev.Parts {
			got += "|" + string(part.Type) + ":" + part.Text + part.Ref
			if part.Name != "" {
				got += ":" + part.Name
			}
		}
		if got != want {
			t.Errorf("%s\n got %s\nwant %s", body, got, want)
		}
		if ev.Sender != (channel.Party{ID: "336", Name: "Sam"}) || ev.Chat.ID != "336" || ev.At.Unix() != 1798000000 {
			t.Errorf("who and when: %+v", ev)
		}
	}
	for _, silent := range []string{
		`"messages":[{"id":"w","from":"336","type":"reaction","reaction":{"emoji":"👍"}}]`,
		`"messages":[{"id":"w","from":"336","type":"system","system":{"type":"user_changed_number"}}]`,
		`"statuses":[{"id":"w","status":"delivered","recipient_id":"336"}]`,
	} {
		if got, err := post(t, p, silent); err != nil || got.Status != http.StatusOK || len(got.Events) != 0 {
			t.Errorf("%s gave %+v, %v", silent, got, err)
		}
	}
	ev := one(t, p, `"statuses":[{"id":"w9","status":"failed","recipient_user_id":"FR.9","errors":[{"code":131047,"title":"Re-engagement message"}]}]`)
	if ev.Type != channel.EventStatus || ev.Sender.ID != "FR.9" || ev.Status.MessageID != "w9" || !strings.Contains(ev.Status.Error, "131047") {
		t.Errorf("a failed message gave %+v, %+v", ev, ev.Status)
	}
}

func TestWhatTheOwnerWritesInTheirPhone(t *testing.T) {
	t.Parallel()
	p := open(t, "http://unused", &state{values: map[string]json.RawMessage{}})
	ev := one(t, p, `"message_echoes":[{"id":"w1","from":"44700","to":"336","to_user_id":"FR.1","timestamp":"1798000000","type":"text","text":{"body":"I will call you"}}]`)
	if ev.Type != channel.EventHuman || ev.ID != "w1" || ev.Sender.ID != "336" || ev.Chat.ID != "336" || ev.Parts[0].Text != "I will call you" || ev.At.Unix() != 1798000000 {
		t.Errorf("an echo gave %+v", ev)
	}
	// The number is hidden from now on: it is the same chat.
	if ev := one(t, p, `"message_echoes":[{"id":"w2","from":"44700","to_user_id":"FR.1","type":"text","text":{"body":"Done"}}]`); ev.Chat.ID != "336" {
		t.Errorf("an echo without the number is in the chat %q", ev.Chat.ID)
	}
	for _, silent := range []string{
		`"message_echoes":[{"id":"w3","to":"336","type":"reaction","reaction":{"emoji":"👍"}}]`,
		`"message_echoes":[{"id":"w4","to":"336","type":"edit","edit":{}}]`,
		`"message_echoes":[{"id":"w5","to":"336","type":"revoke","revoke":{}}]`,
	} {
		if got, err := post(t, p, silent); err != nil || got.Status != http.StatusOK || len(got.Events) != 0 {
			t.Errorf("%s gave %+v, %v", silent, got, err)
		}
	}
}

func TestAMessageOfAnotherNumberIsLeftOut(t *testing.T) {
	t.Parallel()
	p := open(t, "http://unused", &state{values: map[string]json.RawMessage{}})
	p.accounts["one"].phoneID = "2002"
	if got, err := post(t, p, `"messages":[{"id":"w","from":"336","type":"text"}]`); err != nil || len(got.Events) != 0 {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestAPersonKeepsTheirIDWhenWhatsAppHidesTheirNumber(t *testing.T) {
	t.Parallel()
	host := &state{values: map[string]json.RawMessage{}}
	who := func(p *plugin, from string) string {
		return one(t, p, `"messages":[{"id":"w",`+from+`"type":"text","text":{"body":"hi"}}]`).Sender.ID
	}
	first := open(t, "http://unused", host)
	if got := who(first, `"from":"336","from_user_id":"FR.1",`); got != "336" {
		t.Fatalf("with a number: %q", got)
	}
	// Another process, after a restart.
	second := open(t, "http://unused", host)
	for range 3 {
		if got := who(second, `"from_user_id":"FR.1",`); got != "336" {
			t.Fatalf("once the number is hidden: %q", got)
		}
	}
	if host.reads != 2 {
		t.Errorf("the state was read %d times: once for each process is enough", host.reads)
	}
	if got := who(second, `"from_user_id":"FR.2",`); got != "FR.2" {
		t.Errorf("a number never seen: %q", got)
	}
	if got := who(second, `"from":"337","from_user_id":"FR.2",`); got != "FR.2" {
		t.Errorf("a number seen later: %q", got)
	}
	host.down = true
	if _, err := post(t, open(t, "http://unused", host), `"messages":[{"id":"w","from_user_id":"FR.1","type":"text"}]`); !channel.IsRetryable(err) {
		t.Errorf("a person who may be known must not be taken for a stranger: %v", err)
	}
}

type call struct {
	path string
	body map[string]any
	raw  string
}

type meta struct {
	*httptest.Server
	mu     sync.Mutex
	calls  []call
	answer func(w http.ResponseWriter, r *http.Request) bool
}

func newMeta(t *testing.T) *meta {
	m := &meta{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		c := call{path: r.Method + " " + r.URL.RequestURI(), raw: string(raw)}
		_ = json.Unmarshal(raw, &c.body)
		m.mu.Lock()
		m.calls = append(m.calls, c)
		m.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if m.answer != nil && m.answer(w, r) {
			return
		}
		_, _ = io.WriteString(w, `{"id":"media-1","messages":[{"id":"wamid.x"}]}`)
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *meta) last() call { return m.calls[len(m.calls)-1] }

func send(t *testing.T, p *plugin, to string, m channel.Message) error {
	t.Helper()
	_, err := p.Send(t.Context(), channel.SendParams{Instance: "one", Target: channel.Target{ChatID: to}, Message: m})
	return err
}

func TestSending(t *testing.T) {
	t.Parallel()
	m := newMeta(t)
	p := open(t, m.URL, nil)
	if err := send(t, p, "336", channel.Message{Type: channel.MessageText, Text: "**hi**"}); err != nil {
		t.Fatal(err)
	}
	c := m.last()
	if c.path != "POST /v27.0/1001/messages" || c.body["to"] != "336" || c.body["recipient"] != nil || c.body["text"].(map[string]any)["body"] != "*hi*" {
		t.Errorf("text: %+v", c)
	}
	if err := send(t, p, "FR.1", channel.Message{Type: channel.MessageText, Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	if c := m.last(); c.body["recipient"] != "FR.1" || c.body["to"] != nil {
		t.Errorf("to a person without a number: %+v", c.body)
	}

	if err := send(t, p, "336", channel.Message{Type: channel.MessageTemplate, Template: &channel.Template{Name: "reminder", Language: "fr", Params: []string{"Lyon", "20:00"}}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(m.last().body["template"]); string(got) != `{"components":[{"parameters":[{"text":"Lyon","type":"text"},{"text":"20:00","type":"text"}],"type":"body"}],"language":{"code":"fr"},"name":"reminder"}` {
		t.Errorf("template: %s", got)
	}
	if err := send(t, p, "336", channel.Message{Type: channel.MessageTemplate, Template: &channel.Template{Name: "reminder"}}); err == nil || channel.IsRetryable(err) {
		t.Errorf("a template with no language: %v", err)
	}

	kind := func(text string, labels ...string) (string, string) {
		choices := make([]channel.Choice, len(labels))
		for i, l := range labels {
			choices[i] = channel.Choice{ID: fmt.Sprint(i), Label: l}
		}
		if err := send(t, p, "336", channel.Message{Type: channel.MessageChoices, Text: text, Choices: choices}); err != nil {
			t.Fatal(err)
		}
		in := m.last().body["interactive"].(map[string]any)
		action, _ := json.Marshal(in["action"])
		return in["type"].(string), string(action)
	}
	if k, action := kind("Send it?", "Yes", "No"); k != "button" || !strings.Contains(action, `{"reply":{"id":"0","title":"Yes"},"type":"reply"}`) {
		t.Errorf("two short choices: %s %s", k, action)
	}
	long := "The big hall, with seats for all"
	for name, k := range map[string]func() (string, string){
		"four choices":   func() (string, string) { return kind("Which?", "a", "b", "c", "d") },
		"a long label":   func() (string, string) { return kind("Which?", long, "b") },
		"a long message": func() (string, string) { return kind(strings.Repeat("x", 1025), "a", "b") },
	} {
		if got, _ := k(); got != "list" {
			t.Errorf("%s: %s", name, got)
		}
	}
	if _, action := kind("Which?", long, "b"); !strings.Contains(action, `"title":"The big hall, with seat…"`) || !strings.Contains(action, `"description":"`+long+`"`) {
		t.Errorf("a long label must stay readable: %s", action)
	}
}

func TestSendingAFile(t *testing.T) {
	t.Parallel()
	m := newMeta(t)
	p := open(t, m.URL, nil)
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	for mime, want := range map[string]map[string]any{
		"application/pdf": {"document": map[string]any{"id": "media-1", "filename": "a \"b\".x", "caption": "see"}},
		"image/png":       {"image": map[string]any{"id": "media-1", "caption": "see"}},
		"audio/ogg":       {"document": map[string]any{"id": "media-1", "filename": "a \"b\".x", "caption": "see"}},
		"audio/mpeg":      {"audio": map[string]any{"id": "media-1"}},
	} {
		if err := send(t, p, "336", channel.Message{Type: channel.MessageFile, File: &channel.OutboundFile{Path: path, Name: "a \"b\".x", MIME: mime, Caption: "see"}}); err != nil {
			t.Fatal(err)
		}
		up := m.calls[len(m.calls)-2]
		if up.path != "POST /v27.0/1001/media" || !strings.Contains(up.raw, "\r\n\r\ncontent\r\n") || !strings.Contains(up.raw, "Content-Type: "+mime) {
			t.Errorf("upload: %+v", up)
		}
		for k, v := range want {
			if !reflect.DeepEqual(m.last().body[k], v) {
				t.Errorf("%s: %v, want %v", mime, m.last().body, want)
			}
		}
	}
}

func TestRefusalsSayWhetherToTryAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status int
		body   string
		again  bool
	}{
		"the person's limit":   {400, `{"error":{"code":131056,"message":"pair rate limit"}}`, true},
		"the token expired":    {401, `{"error":{"code":190,"message":"expired"}}`, true},
		"Meta is down":         {503, `oops`, true},
		"24 hours have passed": {400, `{"error":{"code":131047,"message":"Re-engagement message"}}`, false},
		"a wrong parameter":    {400, `{"error":{"code":131009,"error_data":{"details":"bad value"}}}`, false},
	} {
		m := newMeta(t)
		m.answer = func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
			return true
		}
		err := send(t, open(t, m.URL, nil), "336", channel.Message{Type: channel.MessageText, Text: "x"})
		if err == nil || channel.IsRetryable(err) != tc.again {
			t.Errorf("%s: %v, retryable %v", name, err, channel.IsRetryable(err))
		}
	}
	p := open(t, "http://127.0.0.1:1", nil)
	if err := send(t, p, "336", channel.Message{Type: channel.MessageText, Text: "x"}); !channel.IsRetryable(err) || strings.Contains(err.Error(), "1001") {
		t.Errorf("no answer at all: %v", err)
	}
}

func TestReceivedFilesAndTyping(t *testing.T) {
	t.Parallel()
	m := newMeta(t)
	m.answer = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/v27.0/m1":
			_, _ = fmt.Fprintf(w, `{"url":"%s/blob","mime_type":"image/jpeg","file_size":"5"}`, m.URL)
		case "/blob":
			_, _ = io.WriteString(w, "bytes")
		default:
			return false
		}
		return true
	}
	p := open(t, m.URL, nil)
	path := filepath.Join(t.TempDir(), "in")
	got, err := p.FetchMedia(t.Context(), channel.MediaFetchParams{Instance: "one", Ref: "m1", Path: path, MaxBytes: 5})
	if raw, _ := os.ReadFile(path); err != nil || string(raw) != "bytes" || got != (channel.Media{MIME: "image/jpeg", Size: 5}) {
		t.Errorf("%+v, %v, %q", got, err, raw)
	}
	if _, err := p.FetchMedia(t.Context(), channel.MediaFetchParams{Instance: "one", Ref: "m1", Path: path, MaxBytes: 4}); err == nil || channel.IsRetryable(err) {
		t.Errorf("a file that is too large: %v", err)
	}
	p.accounts["one"].anyHost = false
	before := len(m.calls)
	if _, err := p.FetchMedia(t.Context(), channel.MediaFetchParams{Instance: "one", Ref: "m1", Path: path}); err == nil || len(m.calls) != before+1 {
		t.Errorf("the token must not go to a host that is not Meta's: %v", err)
	}
	if err := p.Typing(t.Context(), channel.TypingParams{Instance: "one", Target: channel.Target{ChatID: "336", ReplyTo: "wamid.1"}}); err != nil {
		t.Fatal(err)
	}
	if b := m.last().body; b["message_id"] != "wamid.1" || b["status"] != "read" {
		t.Errorf("typing: %v", b)
	}
}

func TestRender(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"**bold** and *it* or _it_ ~~no~~":      "*bold* and _it_ or _it_ ~no~",
		"# Title\n* a\n* *b* *c*":               "*Title*\n- a\n- _b_ _c_",
		"## The **big** one ##":                 "*The big one*",
		"[site](https://a.b/c_d) 2*3*4 x_y_z":   "site (https://a.b/c_d) 2*3*4 x_y_z",
		"[https://a.b](https://a.b)":            "https://a.b",
		"`**raw**`\n```go\na **b**\n```\n**c**": "`**raw**`\n```\na **b**\n```\n*c*",
		`1\. a\*b`:                              "1. a*b",
		"***both***":                            "_*both*_",
		"| Company | Total |\n|---|---|\n| Hertz | 141 € |\n| **Sixt** | 189 € |":                                          "*Company | Total*\nHertz | 141 €\n*Sixt* | 189 €",
		"Hi\n\n<blockquote expandable>\n- **one**\n- two\n</blockquote>\n\n---\n<footer>Prices of 26/12</footer>\n\nMore?": "Hi\n\n> - *one*\n> - two\n\n_Prices of 26/12_\n\nMore?",
		"cut here\n<blockquote expandable>\nfirst half":                                                                    "cut here\nfirst half",
		"`<footer>` stays": "`<footer>` stays",
	} {
		if got := render(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
		if len(render(in)) > len(in) {
			t.Errorf("%q became longer", in)
		}
	}
}

func BenchmarkRender(b *testing.B) {
	text := strings.Repeat("**Hertz** has the *lowest* price, see [the page](https://a.b/c).\n- one\n- two\n\n", 12) +
		"| Company | Total |\n|---|---|\n| Hertz | 141 € |\n\n<blockquote expandable>\n- a detail\n</blockquote>\n\n---\n<footer>A note</footer>"
	b.ReportAllocs()
	for b.Loop() {
		render(text)
	}
}

func TestManyNumbersShareOneWebhook(t *testing.T) {
	t.Parallel()
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/v27.0/")
		if r.Header.Get("Authorization") != "Bearer token-of-"+id {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"code":10,"message":"no permission"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"`+id+`"}`)
	}))
	defer meta.Close()
	host := &state{values: map[string]json.RawMessage{}}
	p := &plugin{accounts: map[string]*account{}}
	connect := func(name, phone, token string) error {
		return p.Open(t.Context(), channel.Instance{ID: "app.wa/" + name, Provider: "app.wa", New: true,
			Config:  map[string]any{"phone_number_id": phone, "api_base": meta.URL},
			Secrets: map[string]string{"access_token": token, "app_secret": "sec", "verify_token": "ver"}}, host)
	}
	for name, phone := range map[string]string{"ana": "1", "ben": "2"} {
		if err := connect(name, phone, "token-of-"+phone); err != nil {
			t.Fatal(err)
		}
	}
	if err := connect("thief", "3", "token-of-1"); err == nil || channel.IsRetryable(err) {
		t.Fatalf("a number was connected with the token of another: %v", err)
	}
	if err := connect("copy", "1", "token-of-1"); err == nil || !strings.Contains(err.Error(), "already connected") {
		t.Fatalf("a number was connected twice: %v", err)
	}
	if err := p.Open(t.Context(), channel.Instance{ID: "app.wa", Shared: true, Config: map[string]any{"api_base": meta.URL},
		Secrets: map[string]string{"app_secret": "sec", "verify_token": "ver"}}, host); err != nil {
		t.Fatal(err)
	}
	hook := func(secret string) channel.WebhookResponse {
		t.Helper()
		var changes []string
		for i, phone := range []string{"1", "2", "9"} {
			changes = append(changes, fmt.Sprintf(`{"changes":[{"value":{"metadata":{"phone_number_id":%q},"messages":[{"id":"m%d","from":"336","type":"text","text":{"body":"hi"}}]}}]}`, phone, i))
		}
		body := []byte(`{"entry":[` + strings.Join(changes, ",") + `]}`)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		got, err := p.Webhook(t.Context(), channel.WebhookRequest{Instance: "app.wa", Method: http.MethodPost, Body: body,
			Headers: map[string][]string{"X-Hub-Signature-256": {"sha256=" + hex.EncodeToString(mac.Sum(nil))}}})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := hook("forged"); got.Status != http.StatusUnauthorized || len(host.given) != 0 {
		t.Fatalf("a forged post: %+v, %v", got, host.given)
	}
	// The number 9 is nobody's: the others are served all the same.
	if got := hook("sec"); got.Status != http.StatusOK || !reflect.DeepEqual(host.given, []string{"app.wa/ana:m0", "app.wa/ben:m1"}) {
		t.Fatalf("got %+v, given %v", got, host.given)
	}
	host.given = nil
	if err := p.Close(t.Context(), "app.wa/ana"); err != nil {
		t.Fatal(err)
	}
	if hook("sec"); !reflect.DeepEqual(host.given, []string{"app.wa/ben:m1"}) {
		t.Fatalf("after one left: %v", host.given)
	}
}

func TestTheVersionOfMetasAPI(t *testing.T) {
	t.Parallel()
	var asked string
	answered := "v98.0"
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.Path
		w.Header().Set("facebook-api-version", answered)
		_, _ = io.WriteString(w, `{"messages":[{"id":"m"}]}`)
	}))
	defer meta.Close()
	with := func(version string) (*plugin, error) {
		p := &plugin{accounts: map[string]*account{}}
		return p, p.Open(t.Context(), channel.Instance{ID: "one", Config: map[string]any{"phone_number_id": 1001, "api_base": meta.URL, "api_version": version},
			Secrets: map[string]string{"access_token": "tok", "app_secret": "sec", "verify_token": "ver"}}, nil)
	}
	for _, wrong := range []string{"27", "27.0", "v27", "latest", "v27.0/../v1.0"} {
		if _, err := with(wrong); err == nil || channel.IsRetryable(err) || !strings.Contains(err.Error(), "api_version") {
			t.Errorf("api_version %q: %v", wrong, err)
		}
	}
	p, err := with("v97.0")
	if err != nil {
		t.Fatal(err)
	}
	told := func() bool { _, ok := versionsTold.Load("v97.0 v98.0"); return ok }
	answered = "v97.0"
	if err := send(t, p, "336", channel.Message{Type: channel.MessageText, Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	if asked != "/v97.0/1001/messages" || told() {
		t.Fatalf("asked %s, told %v", asked, told())
	}
	// The message is delivered all the same: only the log says that the version is no longer the one asked for.
	answered = "v98.0"
	if err := send(t, p, "336", channel.Message{Type: channel.MessageText, Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	if !told() {
		t.Error("nothing said that Meta used another version")
	}
}
