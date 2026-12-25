//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// guideBlock returns the code block of a guide that has this title.
func guideBlock(t *testing.T, guide, title string) string {
	t.Helper()
	m := regexp.MustCompile("(?s)```yaml title=\"" + regexp.QuoteMeta(title) + "\"\n(.*?)```").FindStringSubmatch(guide)
	if m == nil {
		t.Fatalf("the guide has no block %q", title)
	}
	return m[1]
}

func replaceOnce(t *testing.T, s, old, with string) string {
	t.Helper()
	if strings.Count(s, old) != 1 {
		t.Fatalf("%q is in the guide's file %d times, want 1", old, strings.Count(s, old))
	}
	return strings.Replace(s, old, with, 1)
}

// TestTelegramGuide follows docs/howtos/telegram-agent.md with the files written in it. Only the addresses of
// Telegram and of the model change.
func TestTelegramGuide(t *testing.T) {
	page, err := os.ReadFile("../../docs/howtos/telegram-agent.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := string(page)

	var mu sync.Mutex
	var waiting []string
	sent := map[string][]string{}
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, method, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/bot"), "/")
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "getWebhookInfo":
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{"url":""}}`)
		case "getUpdates":
			offset, _ := body["offset"].(float64)
			left := waiting[min(max(int(offset)-1, 0), len(waiting)):]
			_, _ = fmt.Fprintf(w, `{"ok":true,"result":[%s]}`, strings.Join(left, ","))
			mu.Unlock()
			time.Sleep(50 * time.Millisecond)
			mu.Lock()
		default:
			if method == "sendMessage" {
				sent[str(body["chat_id"])] = append(sent[str(body["chat_id"])], str(body["text"]))
			}
			_, _ = fmt.Fprint(w, `{"ok":true,"result":{"message_id":100}}`)
		}
	}))
	t.Cleanup(telegram.Close)
	say := func(from int, text string) {
		mu.Lock()
		defer mu.Unlock()
		n := len(waiting) + 1
		waiting = append(waiting, fmt.Sprintf(`{"update_id":%d,"message":{"message_id":%d,"date":%d,"from":{"id":%d,"first_name":"Sam"},"chat":{"id":%d,"type":"private"},"text":%q}}`,
			n, n, time.Now().Unix(), from, from, text))
	}
	reads := func(chat, text string) func() bool {
		return func() bool {
			mu.Lock()
			defer mu.Unlock()
			return strings.Contains(strings.Join(sent[chat], "\n"), text)
		}
	}

	config := strings.TrimPrefix(guideBlock(t, guide, "~/.tide/config.yaml"), "public_api:\n  enabled: true\n")
	rt := startRuntimeWith(t, config+fmt.Sprintf("  ops_url: http://127.0.0.1:%d\n", freePort(t)))

	app := guideBlock(t, guide, "telegram-agent/app.yaml")
	app = replaceOnce(t, app, "https://api.openai.com/v1", rt.llm.url())
	app = replaceOnce(t, app, "              token: ", fmt.Sprintf("              api_base: %q\n              token: ", telegram.URL))
	install := func(manifest string) {
		t.Helper()
		dir := filepath.Join(rt.home, "telegram-agent")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		rt.run("tide", "install", "./telegram-agent")
	}
	install(app)
	key := rt.key("telegram-agent")
	for name, value := range map[string]string{"OPENAI_API_KEY": "k", "TELEGRAM_TOKEN": "1:guide", "PROJECT_KEY": key} {
		rt.run("tide", "secret", "set", "telegram-agent", name, value)
	}

	say(42, "/start")
	waitFor(t, "the answer to Start", reads("42", "Your account is linked. You can write to me here."))
	say(42, "hello from the guide")
	waitFor(t, "the agent's first answer", reads("42", "hello from the guide"))

	code, out := rt.do(call{key: key}, "GET", "/v1/channels/telegram-agent.bot/links", nil)
	if b, _ := json.Marshal(out); code != http.StatusOK || !strings.Contains(string(b), `"sender":"42"`) {
		t.Fatalf("the links: %d %s", code, b)
	}

	closed := regexp.MustCompile(`users: \{ mode: allowlist, allow: \["\d+"\] \}`).FindString(guide)
	if closed == "" {
		t.Fatal("the guide does not say how to close the bot")
	}
	install(replaceOnce(t, app, "users: { mode: open }", regexp.MustCompile(`"\d+"`).ReplaceAllString(closed, `"42"`)))
	waitFor(t, "the bot to be closed to strangers", func() bool {
		say(77, "a stranger's words")
		time.Sleep(500 * time.Millisecond)
		return reads("77", "I don't know this account yet")()
	})
	say(42, "still me")
	waitFor(t, "the answer to the person allowed", reads("42", "still me"))
}
