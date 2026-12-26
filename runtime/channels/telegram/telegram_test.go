package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/pkg/channel"
	"github.com/tidert/tidert/runtime/pkg/channel/channeltest"
)

const token = "1001:secret-key"

func TestConformance(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if out, err := exec.Command("go", "build", "-o", filepath.Join(dir, "telegram"), ".").CombinedOutput(); err != nil {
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

type request struct {
	method string
	body   map[string]any
	raw    string
}

// telegram plays the Bot API: answer gives the status and the body for a call, or 0 for a plain success.
type telegram struct {
	*httptest.Server
	mu     sync.Mutex
	calls  []request
	answer func(request) (int, string)
}

func fakeTelegram(t *testing.T, answer func(request) (int, string)) *telegram {
	t.Helper()
	f := &telegram{answer: answer}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		in := request{method: strings.TrimPrefix(r.URL.Path, "/bot"+token+"/"), raw: string(raw)}
		_ = json.Unmarshal(raw, &in.body)
		f.mu.Lock()
		f.calls = append(f.calls, in)
		f.mu.Unlock()
		status, out := 0, ""
		if f.answer != nil {
			status, out = f.answer(in)
		}
		if status == 0 {
			status, out = http.StatusOK, `{"ok":true,"result":{"message_id":7}}`
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, out)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *telegram) seen(method string) []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []request
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

type host struct {
	mu     sync.Mutex
	events []channel.Event
	down   int
}

func (h *host) Events(_ context.Context, _ string, events []channel.Event) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down > 0 {
		h.down--
		return errors.New("down")
	}
	h.events = append(h.events, events...)
	return nil
}
func (h *host) State(context.Context, string, string) (json.RawMessage, error)  { return nil, nil }
func (h *host) SetState(context.Context, string, string, json.RawMessage) error { return nil }

func openOn(t *testing.T, api, webhook, mode string, h channel.Host) (*plugin, error) {
	t.Helper()
	p := &plugin{bots: map[string]*bot{}}
	err := p.Open(t.Context(), channel.Instance{ID: "one", WebhookURL: webhook, Config: map[string]any{"api_base": api, "mode": mode}, Secrets: map[string]string{"token": token}}, h)
	t.Cleanup(func() { _ = p.Close(context.Background(), "one") })
	return p, err
}

func open(t *testing.T, f *telegram) *plugin {
	t.Helper()
	p, err := openOn(t, f.URL, "https://agents.example.com/channels/one", "auto", &host{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func post(t *testing.T, p *plugin, body string) channel.WebhookResponse {
	t.Helper()
	got, err := p.Webhook(t.Context(), channel.WebhookRequest{Instance: "one", Method: http.MethodPost, Body: []byte(body),
		Headers: map[string][]string{"X-Telegram-Bot-Api-Secret-Token": {p.bots["one"].secret}}})
	if err != nil || got.Status != http.StatusOK {
		t.Fatalf("%s\ngave %+v, %v", body, got, err)
	}
	return got
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never happened: %s", what)
}

func TestManyBotsAreServedEachWithItsOwnToken(t *testing.T) {
	t.Parallel()
	f, h := fakeTelegram(t, nil), &host{}
	p := &plugin{bots: map[string]*bot{}}
	connect := func(id, token string) {
		t.Helper()
		in := channel.Instance{ID: "app.tg/" + id, Provider: "app.tg", WebhookURL: "https://agents.example.com/channels/app.tg/accounts/" + id,
			Config: map[string]any{"api_base": f.URL}, Secrets: map[string]string{"token": token}}
		if err := p.Open(t.Context(), in, h); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Close(context.Background(), in.ID) })
	}
	connect("ana", "1:ana")
	connect("ben", "2:ben")
	status := func(id, secret string) int {
		t.Helper()
		got, err := p.Webhook(t.Context(), channel.WebhookRequest{Instance: "app.tg/" + id, Method: http.MethodPost, Body: []byte(`{"update_id":1}`),
			Headers: map[string][]string{"X-Telegram-Bot-Api-Secret-Token": {secret}}})
		if err != nil {
			t.Fatal(err)
		}
		return got.Status
	}
	ana, ben := p.bots["app.tg/ana"].secret, p.bots["app.tg/ben"].secret
	if ana == ben || status("ana", ana) != http.StatusOK || status("ben", ben) != http.StatusOK {
		t.Fatal("a bot does not take its own messages")
	}
	if got := status("ana", ben); got == http.StatusOK {
		t.Fatalf("a bot takes what another's secret signs: %d", got)
	}
	if len(f.seen("/bot1:ana/setWebhook")) != 1 || len(f.seen("/bot2:ben/setWebhook")) != 1 {
		t.Fatalf("each bot tells Telegram its own address with its own token: %+v", f.calls)
	}
	if err := p.Close(t.Context(), "app.tg/ana"); err != nil {
		t.Fatal(err)
	}
	if status("ben", ben) != http.StatusOK {
		t.Fatal("a bot stopped when another was removed")
	}
}

func TestEveryKindOfMessageIsRead(t *testing.T) {
	t.Parallel()
	p := open(t, fakeTelegram(t, nil))
	for body, want := range map[string]string{
		`"text":"hi"`:                  "message|text:hi",
		`"text":"/start@my_bot AB12"`:  "command start=AB12|text:/start@my_bot AB12",
		`"text":"/stop"`:               "command stop=|text:/stop",
		`"text":"/etc/hosts is empty"`: "message|text:/etc/hosts is empty",
		`"caption":"look","photo":[{"file_id":"s","width":90,"height":90},{"file_id":"b","width":900,"height":900,"file_size":5},{"file_id":"m","width":300,"height":300}]`: "message|text:look|image:b:photo.jpg:image/jpeg",
		`"voice":{"file_id":"v","mime_type":"audio/ogg"}`:                                             "message|audio:v:voice.ogg:audio/ogg",
		`"audio":{"file_id":"a","file_name":"demo.mp3","mime_type":"audio/mpeg"}`:                     "message|audio:a:demo.mp3:audio/mpeg",
		`"video":{"file_id":"f"}`:                                                                     "message|file:f:video.mp4:video/mp4",
		`"video_note":{"file_id":"n"}`:                                                                "message|file:n:video.mp4:video/mp4",
		`"animation":{"file_id":"g"},"document":{"file_id":"other"}`:                                  "message|file:g:animation.mp4:video/mp4",
		`"document":{"file_id":"d","file_name":"rider.pdf","mime_type":"application/pdf"}`:            "message|file:d:rider.pdf:application/pdf",
		`"document":{"file_id":"d","file_name":"plan.png","mime_type":"image/png"}`:                   "message|image:d:plan.png:image/png",
		`"sticker":{"file_id":"k","emoji":"👍"}`:                                                       "message|image:k:sticker.webp:image/webp",
		`"sticker":{"file_id":"k","emoji":"👍","is_animated":true}`:                                    "message|text:[The person sent a sticker: 👍]",
		`"location":{"latitude":48.85,"longitude":2.35}`:                                              "message|text:[The person sent a location: 48.85, 2.35]",
		`"venue":{"title":"Club","address":"1 rue X"},"location":{"latitude":48.85,"longitude":2.35}`: "message|text:[The person sent a location: Club, 1 rue X, 48.85, 2.35]",
		`"contact":{"phone_number":"+447700900123","first_name":"Ana"}`:                               "message|text:[The person sent a contact: Ana, +447700900123]",
		`"poll":{"question":"When?","options":[{"text":"Mon"},{"text":"Tue"}]}`:                       "message|text:[The person sent a poll: When? Mon; Tue]",
		`"dice":{"emoji":"🎲","value":4}`:                                                              "message|text:[The person sent 🎲: 4]",
		`"story":{"id":1}`:                                                                            "message|text:[The person sent a message of a kind that cannot be read here]",
		`"rich_message":{"blocks":[{"type":"heading","text":["Set ",{"type":"bold","text":"list"}]},{"type":"list","items":[{"blocks":[{"type":"paragraph","text":"One"}]},{"blocks":[{"type":"paragraph","text":"Two"}]}]}]}`: "message|text:Set list\nOne\nTwo",
	} {
		got := post(t, p, `{"update_id":1,"message":{"message_id":5,"date":1798000000,"from":{"id":42,"first_name":"Sam","last_name":"Lee"},"chat":{"id":42,"type":"private"},`+body+`}}`)
		if len(got.Events) != 1 {
			t.Errorf("%s gave %d events", body, len(got.Events))
			continue
		}
		ev := got.Events[0]
		words := string(ev.Type)
		if ev.Command != nil {
			words += " " + ev.Command.Name + "=" + ev.Command.Args
		}
		for _, part := range ev.Parts {
			words += "|" + string(part.Type) + ":" + part.Text + part.Ref
			if part.Name != "" {
				words += ":" + part.Name + ":" + part.MIME
			}
		}
		if words != want {
			t.Errorf("%s\n got %s\nwant %s", body, words, want)
		}
		if ev.ID != "42:5" || ev.Sender != (channel.Party{ID: "42", Name: "Sam Lee"}) || ev.Chat != (channel.Chat{ID: "42", Kind: channel.ChatPrivate}) || ev.At.Unix() != 1798000000 {
			t.Errorf("who and when: %+v", ev)
		}
	}
	for _, silent := range []string{
		`{"update_id":1}`,
		`{"update_id":1,"message":{"message_id":5,"from":{"id":42},"chat":{"id":42,"type":"private"},"pinned_message":{"message_id":4}}}`,
	} {
		if got := post(t, p, silent); len(got.Events) != 0 {
			t.Errorf("%s gave %+v", silent, got.Events)
		}
	}
	bad, err := p.Webhook(t.Context(), channel.WebhookRequest{Instance: "one", Method: http.MethodPost, Body: []byte("{"),
		Headers: map[string][]string{"X-Telegram-Bot-Api-Secret-Token": {p.bots["one"].secret}}})
	if err != nil || bad.Status != http.StatusBadRequest {
		t.Errorf("what is not JSON gave %+v, %v", bad, err)
	}
	group := post(t, p, `{"update_id":1,"message":{"message_id":5,"message_thread_id":9,"is_topic_message":true,"from":{"id":42},"chat":{"id":-100,"type":"supergroup"},"text":"hi"}}`).Events[0]
	if group.Chat != (channel.Chat{ID: "-100/9", Kind: channel.ChatGroup}) || group.Sender.ID != "42" {
		t.Errorf("a topic of a group: %+v", group)
	}
	// Outside a topic, the thread is only the message replied to.
	if ev := post(t, p, `{"update_id":1,"message":{"message_id":5,"message_thread_id":9,"from":{"id":42},"chat":{"id":-100,"type":"supergroup"},"text":"hi"}}`).Events[0]; ev.Chat.ID != "-100" {
		t.Errorf("a reply in a group: %+v", ev)
	}
}

const press = `{"update_id":1,"callback_query":{"id":"q1","from":{"id":42,"first_name":"Sam"},"data":"b.1","message":{"message_id":5,"chat":{"id":42,"type":"private"},"text":"Send it?","entities":[{"type":"bold","offset":0,"length":4}],"reply_markup":{"inline_keyboard":[[{"text":"No","callback_data":"b.0"}],[{"text":"Yes","callback_data":"b.1"}]]}}}}`

func TestAButtonIsAChoiceAndStopsWaiting(t *testing.T) {
	t.Parallel()
	f := fakeTelegram(t, nil)
	p := open(t, f)
	got := post(t, p, press)
	if len(got.Events) != 1 || got.Events[0].Type != channel.EventChoice || got.Events[0].Choice != "b.1" || got.Events[0].Parts[0].Text != "Yes" || got.Events[0].Chat.ID != "42" {
		t.Fatalf("%+v", got.Events)
	}
	if string(got.Body) != `{"callback_query_id":"q1","method":"answerCallbackQuery"}` || got.Headers["Content-Type"] != "application/json" {
		t.Errorf("answer to Telegram: %s %v", got.Body, got.Headers)
	}
	eventually(t, "the message says what was chosen", func() bool { return len(f.seen("editMessageText")) == 1 })
	body := f.seen("editMessageText")[0].body
	if body["text"] != "Send it?\n\n✓ Yes" || body["entities"] == nil || body["reply_markup"] != nil {
		t.Errorf("%v", body)
	}
}

func TestMessagesAreSentAsTelegramReadsThem(t *testing.T) {
	t.Parallel()
	f := fakeTelegram(t, func(r request) (int, string) {
		if text, _ := r.body["text"].(string); r.body["parse_mode"] != nil && strings.Contains(text, "odd") {
			return http.StatusBadRequest, `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities: unclosed tag"}`
		}
		return 0, ""
	})
	p := open(t, f)
	send := func(chat string, m channel.Message) map[string]any {
		t.Helper()
		out, err := p.Send(t.Context(), channel.SendParams{Instance: "one", Target: channel.Target{ChatID: chat}, Message: m})
		if err != nil || out.MessageID != "7" {
			t.Fatalf("%+v: %+v, %v", m, out, err)
		}
		all := f.seen("sendMessage")
		return all[len(all)-1].body
	}
	if b := send("42/9", channel.Message{Type: channel.MessageText, Text: "**Hi** <you>"}); b["chat_id"] != "42" || b["message_thread_id"] != 9.0 || b["text"] != "<b>Hi</b> &lt;you&gt;" || b["parse_mode"] != "HTML" {
		t.Errorf("%v", b)
	}
	if b := send("42", channel.Message{Type: channel.MessageText, Text: "an **odd** one"}); b["text"] != "an **odd** one" || b["parse_mode"] != nil {
		t.Errorf("a style Telegram refuses: %v", b)
	}
	b := send("42", channel.Message{Type: channel.MessageChoices, Text: "Send it?", Choices: []channel.Choice{{ID: "b.0", Label: "No"}, {ID: "b.1", Label: "Yes"}}})
	if got, _ := json.Marshal(b["reply_markup"]); string(got) != `{"inline_keyboard":[[{"callback_data":"b.0","text":"No"}],[{"callback_data":"b.1","text":"Yes"}]]}` {
		t.Errorf("%s", got)
	}
	if _, err := p.Send(t.Context(), channel.SendParams{Instance: "one", Target: channel.Target{ChatID: "42"}, Message: channel.Message{Type: channel.MessageTemplate}}); err == nil || channel.IsRetryable(err) {
		t.Errorf("a template: %v", err)
	}
	if err := p.Typing(t.Context(), channel.TypingParams{Instance: "one", Target: channel.Target{ChatID: "42"}}); err != nil || f.seen("sendChatAction")[0].body["action"] != "typing" {
		t.Errorf("typing: %v", err)
	}
}

func TestAFileGoesAsWhatItIs(t *testing.T) {
	t.Parallel()
	f := fakeTelegram(t, func(r request) (int, string) {
		if r.method == "sendPhoto" && strings.Contains(r.raw, "wide.png") {
			return http.StatusBadRequest, `{"ok":false,"error_code":400,"description":"Bad Request: PHOTO_INVALID_DIMENSIONS"}`
		}
		return 0, ""
	})
	p := open(t, f)
	path := filepath.Join(t.TempDir(), "content")
	if err := os.WriteFile(path, []byte("the bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, mime, method, field string }{
		{"rider.pdf", "application/pdf", "sendDocument", "document"},
		{"stage.jpg", "image/jpeg", "sendPhoto", "photo"},
		{"wide.png", "image/png", "sendDocument", "document"},
		{"hello.ogg", "audio/ogg; codecs=opus", "sendVoice", "voice"},
		{"demo.mp3", "audio/mpeg", "sendAudio", "audio"},
		{"été.mp4", "video/mp4", "sendVideo", "video"},
	} {
		if _, err := p.Send(t.Context(), channel.SendParams{Instance: "one", Target: channel.Target{ChatID: "42"},
			Message: channel.Message{Type: channel.MessageFile, File: &channel.OutboundFile{Path: path, Name: c.name, MIME: c.mime, Caption: "**here**"}}}); err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		all := f.seen(c.method)
		if raw := all[len(all)-1].raw; !strings.Contains(raw, `name="`+c.field+`"`) || !strings.Contains(raw, c.name) || !strings.Contains(raw, "the bytes") || !strings.Contains(raw, "<b>here</b>") {
			t.Errorf("%s by %s: %s", c.name, c.method, raw)
		}
	}
}

func TestAFileIsFetched(t *testing.T) {
	t.Parallel()
	f := fakeTelegram(t, func(r request) (int, string) {
		switch {
		case r.method == "getFile" && r.body["file_id"] == "big":
			return http.StatusBadRequest, `{"ok":false,"error_code":400,"description":"Bad Request: file is too big"}`
		case r.method == "getFile":
			return http.StatusOK, `{"ok":true,"result":{"file_path":"voice/file 1.oga"}}`
		case r.method == "/file/bot"+token+"/voice/file 1.oga":
			return http.StatusOK, "0123456789"
		}
		return 0, ""
	})
	p := open(t, f)
	path := filepath.Join(t.TempDir(), "in")
	if got, err := p.FetchMedia(t.Context(), channel.MediaFetchParams{Instance: "one", Ref: "v", Path: path}); err != nil || got.Size != 10 {
		t.Fatalf("%+v, %v", got, err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != "0123456789" {
		t.Errorf("%s", raw)
	}
	for _, in := range []channel.MediaFetchParams{{Ref: "v", MaxBytes: 5}, {Ref: "big"}} {
		in.Instance, in.Path = "one", path
		var e *channel.Error
		if _, err := p.FetchMedia(t.Context(), in); !errors.As(err, &e) || e.Code != channel.CodeTooLarge {
			t.Errorf("%+v: %v", in, err)
		}
	}
}

func TestRefusalsSayWhatToDo(t *testing.T) {
	t.Parallel()
	status, body := 0, ""
	f := fakeTelegram(t, func(r request) (int, string) {
		if r.method != "sendMessage" {
			return 0, ""
		}
		return status, body
	})
	p := open(t, f)
	for _, c := range []struct {
		status int
		body   string
		retry  bool
		after  time.Duration
		words  string
	}{
		{429, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 12","parameters":{"retry_after":12}}`, true, 12 * time.Second, "Too Many Requests"},
		{403, `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`, false, 0, "blocked by the user"},
		{401, `{"ok":false,"error_code":401,"description":"Unauthorized"}`, true, time.Minute, "token is refused"},
		{502, `<html>`, true, 0, "502"},
	} {
		status, body = c.status, c.body
		_, err := p.Send(t.Context(), channel.SendParams{Instance: "one", Target: channel.Target{ChatID: "42"}, Message: channel.Message{Type: channel.MessageText, Text: "x"}})
		var e *channel.Error
		if !errors.As(err, &e) || e.Retryable != c.retry || e.RetryAfter != c.after || !strings.Contains(e.Message, c.words) {
			t.Errorf("%d: %+v", c.status, err)
		}
	}
	f.Close()
	if _, err := p.Send(t.Context(), channel.SendParams{Instance: "one", Target: channel.Target{ChatID: "42"}, Message: channel.Message{Type: channel.MessageText, Text: "x"}}); !channel.IsRetryable(err) || strings.Contains(err.Error(), "secret-key") {
		t.Errorf("Telegram is down: %v", err)
	}
}

func TestTheModeFollowsTheAddress(t *testing.T) {
	t.Parallel()
	const elsewhere = `{"ok":true,"result":{"url":"https://other.example.com/hook"}}`
	for _, c := range []struct{ name, webhook, mode, info, words, calls string }{
		{"a public address", "https://a.example.com/channels/one", "auto", "", "", "setWebhook"},
		{"no address", "", "auto", `{"ok":true,"result":{"url":""}}`, "", "getWebhookInfo getUpdates"},
		{"a bot that serves elsewhere is left alone", "http://localhost/channels/one", "auto", elsewhere, "already sends its messages to a webhook", "getWebhookInfo"},
		{"unless polling is asked for", "", "polling", elsewhere, "", "getWebhookInfo deleteWebhook getUpdates"},
		{"a webhook with no address", "", "webhook", "", "public_url", ""},
		{"another word", "", "socket", "", "mode must be", ""},
		{"a token Telegram does not know", "https://a.example.com", "auto", "401", "token is refused", "setWebhook"},
	} {
		f := fakeTelegram(t, func(r request) (int, string) {
			switch {
			case c.info == "401":
				return 401, `{"ok":false,"error_code":401,"description":"Unauthorized"}`
			case r.method == "getWebhookInfo":
				return 200, c.info
			case r.method == "getUpdates":
				time.Sleep(20 * time.Millisecond)
				return 200, `{"ok":true,"result":[]}`
			}
			return 200, `{"ok":true,"result":true}`
		})
		p, err := openOn(t, f.URL, c.webhook, c.mode, &host{})
		var e *channel.Error
		if (c.words == "") != (err == nil) || (err != nil && (!errors.As(err, &e) || e.Code != channel.CodeConfig || !strings.Contains(e.Message, c.words))) {
			t.Errorf("%s: %v", c.name, err)
		}
		if strings.Contains(c.calls, "getUpdates") {
			eventually(t, c.name+": it polls", func() bool { return len(f.seen("getUpdates")) > 0 })
		}
		_ = p.Close(context.Background(), "one")
		var calls []string
		f.mu.Lock()
		for _, r := range f.calls {
			if !slices.Contains(calls, r.method) {
				calls = append(calls, r.method)
			}
		}
		f.mu.Unlock()
		if got := strings.Join(calls, " "); got != c.calls {
			t.Errorf("%s: called %q, want %q", c.name, got, c.calls)
		}
	}
}

func TestPollingMovesOnlyOnceTheMessagesAreStored(t *testing.T) {
	t.Parallel()
	var offsets []any
	f := fakeTelegram(t, func(r request) (int, string) {
		switch r.method {
		case "getWebhookInfo":
			return 200, `{"ok":true,"result":{"url":""}}`
		case "getUpdates":
			offsets = append(offsets, r.body["offset"])
			if r.body["offset"] == nil {
				return 200, `{"ok":true,"result":[{"update_id":8,"message":{"message_id":5,"date":1,"from":{"id":42},"chat":{"id":42,"type":"private"},"text":"hi"}},{"update_id":9,"message":"unreadable"},` + strings.Replace(press, `"update_id":1`, `"update_id":10`, 1) + `]}`
			}
			time.Sleep(20 * time.Millisecond)
			return 200, `{"ok":true,"result":[]}`
		}
		return 0, ""
	})
	h := &host{down: 1}
	p, err := openOn(t, f.URL, "", "auto", h)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "it polls on", func() bool { return len(f.seen("getUpdates")) > 3 && len(f.seen("answerCallbackQuery")) == 1 })
	_ = p.Close(context.Background(), "one")
	f.Close()
	if got := fmt.Sprint(offsets[:3]); got != "[<nil> <nil> 11]" {
		t.Errorf("offsets: %s", got)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.events) != 2 || h.events[0].ID != "42:5" || h.events[1].ID != "press:q1" {
		t.Errorf("%+v", h.events)
	}
}

func TestMarkdownIsWrittenForTelegram(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"# Set list\n* **One**\n- *two* and _three_":   "<b>Set list</b>\n• <b>One</b>\n• <i>two</i> and <i>three</i>",
		"a_b_c 2*3*4 ~~no~~":                           "a_b_c 2*3*4 <s>no</s>",
		"`a*b*` & <b>":                                 "<code>a*b*</code> &amp; &lt;b&gt;",
		"```go\nif a < b {}\n```":                      "<pre><code class=\"language-go\">if a &lt; b {}</code></pre>",
		"[the *rider*](https://x.y/a_b?c=1&d=\\_)":     "<a href=\"https://x.y/a_b?c=1&amp;d=_\">the <i>rider</i></a>",
		"[me](mailto:a@b.c) [x](javascript:alert)":     "me (a@b.c) x (javascript:alert)",
		"> said\n> twice\nafter":                       "<blockquote>said\ntwice</blockquote>\nafter",
		"\\*not\\* bold":                               "*not* bold",
		"| City | Fee |\n|---|---:|\n| **Lyon** | 1 |": "<pre>City  Fee\n─────────\nLyon  1</pre>",
		"| Company | Price per day | Estimated total |\n|---|---|---|\n| Hertz | from 47 € | 141 € |\n| **Sixt** | from 63 € | |": "<b>Hertz</b>\n• Price per day: from 47 €\n• Estimated total: 141 €\n\n<b>Sixt</b>\n• Price per day: from 63 €",
		"Hi\n\n<blockquote expandable>\n- **one**\n> two\n</blockquote>\n\n---\n<footer>Prices of 26/12</footer>\n\nMore?":        "Hi\n\n<blockquote expandable>• <b>one</b>\ntwo</blockquote>\n\n<i>Prices of 26/12</i>\n\nMore?",
		"<blockquote>a</blockquote>\nb":                 "<blockquote>a</blockquote>\nb",
		"cut here\n<blockquote expandable>\nfirst half": "cut here\nfirst half",
		"second half\n</blockquote>\nend":               "second half\nend",
		"`<footer>` and <b>":                            "<code>&lt;footer&gt;</code> and &lt;b&gt;",
	} {
		if got := render(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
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
