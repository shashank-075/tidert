//go:build e2e

package e2e

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	onePixel  = "\x89PNG\r\n\x1a\nthe picture"
	voiceNote = "OggS\x00\x02 OpusHead the voice"
)

// chatApp plays a platform. It keeps what the plugin sent, one line for each message.
type chatApp struct {
	srv *httptest.Server
	mu  sync.Mutex
	got []string
	// buttons are the ids of the last buttons, in order.
	buttons []string
	secret  string
}

func (a *chatApp) keep(line string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.got = append(a.got, line)
}

func (a *chatApp) has(parts ...string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, line := range a.got {
		all := true
		for _, p := range parts {
			all = all && strings.Contains(line, p)
		}
		if all {
			return true
		}
	}
	return false
}

func (a *chatApp) button(i int) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if i >= len(a.buttons) {
		return ""
	}
	return a.buttons[i]
}

func playTelegram(t *testing.T) *chatApp {
	a := &chatApp{}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		var in struct {
			ID     string `json:"file_id"`
			Secret string `json:"secret_token"`
			Text   string `json:"text"`
			Markup struct {
				Rows [][]struct {
					Data string `json:"callback_data"`
				} `json:"inline_keyboard"`
			} `json:"reply_markup"`
		}
		_ = json.Unmarshal(raw, &in)
		switch {
		case r.URL.Path == "/file/bot1:t/photo":
			_, _ = io.WriteString(w, onePixel)
			return
		case r.URL.Path == "/file/bot1:t/voice":
			_, _ = io.WriteString(w, voiceNote)
			return
		case method == "getFile":
			_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"file_path":%q}}`, in.ID)
			return
		}
		a.mu.Lock()
		if in.Secret != "" {
			a.secret = in.Secret
		}
		if len(in.Markup.Rows) > 0 {
			a.buttons = nil
			for _, row := range in.Markup.Rows {
				a.buttons = append(a.buttons, row[0].Data)
			}
		}
		a.mu.Unlock()
		a.keep(method + " " + string(raw))
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":9}}`)
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func playWhatsApp(t *testing.T) *chatApp {
	a := &chatApp{}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		switch name {
		case "bytes-photo":
			_, _ = io.WriteString(w, onePixel)
			return
		case "bytes-voice":
			_, _ = io.WriteString(w, voiceNote)
			return
		case "photo", "voice":
			_, _ = fmt.Fprintf(w, `{"url":"%s/bytes-%s","mime_type":%q}`, a.srv.URL, name, map[string]string{"photo": "image/png", "voice": "audio/ogg; codecs=opus"}[name])
			return
		case "media":
			a.keep("media " + string(raw))
			_, _ = io.WriteString(w, `{"id":"up"}`)
			return
		}
		var in struct {
			Interactive struct {
				Action struct {
					Buttons []struct {
						Reply struct {
							ID string `json:"id"`
						} `json:"reply"`
					} `json:"buttons"`
				} `json:"action"`
			} `json:"interactive"`
		}
		_ = json.Unmarshal(raw, &in)
		if b := in.Interactive.Action.Buttons; len(b) > 0 {
			a.mu.Lock()
			a.buttons = nil
			for _, one := range b {
				a.buttons = append(a.buttons, one.Reply.ID)
			}
			a.mu.Unlock()
		}
		a.keep(name + " " + string(raw))
		_, _ = io.WriteString(w, `{"messages":[{"id":"wamid.out"}]}`)
	}))
	t.Cleanup(a.srv.Close)
	return a
}

// TestChannelMediaAndApprovals does on each shipped channel what people do in a chat: a photo, a voice note, files back,
// and an approval by a button.
func TestChannelMediaAndApprovals(t *testing.T) {
	telegramPost := func(n int, inner string) (string, string) {
		return fmt.Sprintf(`{"update_id":%d,"message":{"message_id":%d,"date":1,"from":{"id":42},"chat":{"id":42,"type":"private"},%s}}`, n, n, inner), ""
	}
	whatsAppPost := func(n int, inner string) (string, string) {
		body := fmt.Sprintf(`{"entry":[{"changes":[{"value":{"metadata":{"phone_number_id":"1001"},"messages":[{"id":"w%d","from":"336","timestamp":"1798000000",%s}]}}]}]}`, n, inner)
		mac := hmac.New(sha256.New, []byte("app"))
		mac.Write([]byte(body))
		return body, "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}
	for _, c := range []struct {
		name, config               string
		play                       func(*testing.T) *chatApp
		post                       func(int, string) (string, string)
		text, photo, voice, choice string
		press                      func(int, string) string
		image, audio, buttons      []string
	}{
		{
			name: "telegram", config: `{token: "{{secret.TOKEN}}", mode: webhook, api_base: %q}`, play: playTelegram, post: telegramPost,
			text:  `"text":%q`,
			photo: `"caption":"what is this","photo":[{"file_id":"photo","width":9,"height":9}]`,
			voice: `"voice":{"file_id":"voice","mime_type":"audio/ogg"}`,
			press: func(n int, id string) string {
				return fmt.Sprintf(`{"update_id":%d,"callback_query":{"id":"q%d","from":{"id":42},"data":%q,"message":{"message_id":9,"chat":{"id":42,"type":"private"},"text":"x"}}}`, n, n, id)
			},
			image: []string{"sendPhoto ", "the poster"}, audio: []string{"sendVoice ", "OpusHead"}, buttons: []string{"sendMessage ", "inline_keyboard"},
		},
		{
			name: "whatsapp", config: `{phone_number_id: "1001", access_token: "{{secret.TOKEN}}", app_secret: "{{secret.APP}}", verify_token: "{{secret.APP}}", api_base: %q}`, play: playWhatsApp, post: whatsAppPost,
			text:  `"type":"text","text":{"body":%q}`,
			photo: `"type":"image","image":{"id":"photo","mime_type":"image/png","caption":"what is this"}`,
			voice: `"type":"audio","audio":{"id":"voice","mime_type":"audio/ogg; codecs=opus"}`,
			press: func(n int, id string) string {
				body, _ := whatsAppPost(n, fmt.Sprintf(`"type":"interactive","interactive":{"button_reply":{"id":%q,"title":"x"}}`, id))
				return body
			},
			image: []string{"messages ", `"type":"image"`}, audio: []string{"messages ", `"type":"audio"`}, buttons: []string{"messages ", `"type":"button"`},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			var heardMu sync.Mutex
			heard := ""
			var chat *model
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/audio/transcriptions") {
					heardMu.Lock()
					answer := chat
					heardMu.Unlock()
					if answer == nil {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					answer.serve(w, r)
					return
				}
				raw, _ := io.ReadAll(r.Body)
				heardMu.Lock()
				heard += r.URL.Path + " " + string(raw)
				heardMu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"text":"when is the soundcheck"}`)
			}))
			t.Cleanup(gateway.Close)
			srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "office", Version: "v1"}, nil)
			mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "get_media", Description: "Gives the poster and a voice note."},
				func(context.Context, *mcpsdk.CallToolRequest, map[string]any) (*mcpsdk.CallToolResult, any, error) {
					file := func(uri, mime, content string) mcpsdk.Content {
						return &mcpsdk.EmbeddedResource{Annotations: &mcpsdk.Annotations{Audience: []mcpsdk.Role{"user"}},
							Resource: &mcpsdk.ResourceContents{URI: uri, MIMEType: mime, Blob: []byte(content)}}
					}
					return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{file("office://poster.png", "image/png", "\x89PNG\r\n\x1a\nthe poster"), file("office://hello.ogg", "audio/ogg", voiceNote)}}, nil, nil
				})
			office := httptest.NewServer(mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, nil))
			t.Cleanup(office.Close)

			app := c.play(t)
			t.Setenv("TIDE_BG_OPS_TOKEN", channelOpsToken)
			hooks := fmt.Sprintf("http://127.0.0.1:%d", freePort(t))
			rt := startRuntimeWith(t, fmt.Sprintf("features:\n  channel_plugins: true\nbackground:\n  manage: true\n  ops_url: %s\n  public_url: %s\nworkers:\n  llm:\n    gateway_url: %s/v1\n", hooks, hooks, gateway.URL))
			heardMu.Lock()
			chat = rt.llm
			heardMu.Unlock()
			if out, err := exec.Command("../scripts/build-channels.sh", filepath.Join(rt.home, ".tide", "channels")).CombinedOutput(); err != nil {
				t.Fatalf("build the plugins: %v\n%s", err, out)
			}
			key := rt.key("support")
			rt.llm.setRules(rule{When: "send me the media", Tool: "get_media"}, writeRule("save the rule", "everywhere"))
			rt.install("support", "", fmt.Sprintf("tools:\n  modules:\n    channels:\n      config:\n        providers:\n          chat:\n            channel: %s@1\n            config: %s\n            conversation: {key: \"{{secret.KEY}}\", users: {mode: open}}\n    mcp:\n      config:\n        servers:\n          office: {transport: streamable_http, url: %q}\n%s",
				c.name, fmt.Sprintf(c.config, app.srv.URL), office.URL, strings.Replace(approveWrites, "default_policy: block", "default_policy: auto", 1)))
			for name, value := range map[string]string{"TOKEN": "1:t", "APP": "app", "KEY": key} {
				rt.run("tide", "secret", "set", "support", name, value)
			}
			post := func(body, signature string) int {
				app.mu.Lock()
				secret := app.secret
				app.mu.Unlock()
				req, _ := http.NewRequest(http.MethodPost, hooks+"/channels/support.chat", strings.NewReader(body))
				req.Header.Set("X-Telegram-Bot-Api-Secret-Token", secret)
				req.Header.Set("X-Hub-Signature-256", signature)
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					return 0
				}
				defer res.Body.Close()
				return res.StatusCode
			}

			waitFor(t, "the photo to be taken", func() bool { return post(c.post(1, c.photo)) == http.StatusOK })
			waitFor(t, "an answer about the photo", func() bool { return app.has("what is this") })
			if !rt.llm.sawTogether("what is this", "<data:image/") {
				t.Error("the agent did not see the picture")
			}

			post(c.post(2, c.voice))
			waitFor(t, "an answer to the voice note", func() bool { return app.has("when is the soundcheck") })
			heardMu.Lock()
			if !strings.Contains(heard, "/v1/audio/transcriptions") || !strings.Contains(heard, voiceNote) {
				t.Errorf("the voice note was not given to be transcribed: %q", heard)
			}
			heardMu.Unlock()

			post(c.post(3, fmt.Sprintf(c.text, "send me the media")))
			waitFor(t, "the picture", func() bool { return app.has(c.image...) })
			waitFor(t, "the voice note", func() bool { return app.has(c.audio...) })
			if !app.has("the poster") || !app.has("OpusHead") {
				t.Error("the files are not the ones of the tool")
			}

			post(c.post(4, fmt.Sprintf(c.text, "save the rule")))
			waitFor(t, "the buttons", func() bool { return app.has(c.buttons...) && app.button(0) != "" })
			if body, _ := written(rt.home, "note.txt"); body != "" {
				t.Fatal("the action ran without an approval")
			}
			body := c.press(5, app.button(0))
			mac := hmac.New(sha256.New, []byte("app"))
			mac.Write([]byte(body))
			post(body, "sha256="+hex.EncodeToString(mac.Sum(nil)))
			waitFor(t, "the approved action", func() bool { body, _ := written(rt.home, "note.txt"); return body == "everywhere" })
			if app.has("Sorry") || app.has("could not be read") {
				t.Errorf("the person received an apology")
			}
		})
	}
}
