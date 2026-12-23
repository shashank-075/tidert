//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestChannelTelegram talks to an agent through the shipped Telegram plugin and a server that plays Telegram: one bot is
// polled, the other has a webhook.
func TestChannelTelegram(t *testing.T) {
	var mu sync.Mutex
	var waiting []string // the updates Telegram keeps for the polled bot, the first being number 1
	var sent []map[string]any
	hook := map[string]any{}
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		bot, method, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/bot"), "/")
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
		case "setWebhook":
			hook = body
			_, _ = fmt.Fprint(w, `{"ok":true,"result":true}`)
		default:
			body["bot"], body["method"] = bot, method
			sent = append(sent, body)
			_, _ = fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d}}`, 100+len(sent))
		}
	}))
	t.Cleanup(telegram.Close)
	count := func(bot, method, chat, text string) int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, b := range sent {
			if b["bot"] == bot && b["method"] == method && b["chat_id"] == chat && strings.Contains(str(b["text"]), text) {
				n++
			}
		}
		return n
	}

	t.Setenv("TIDE_BG_OPS_TOKEN", channelOpsToken)
	local := fmt.Sprintf("http://127.0.0.1:%d", freePort(t))
	rt := startRuntimeWith(t, "features:\n  channel_plugins: true\nbackground:\n  manage: true\n  ops_url: "+local+"\n  public_url: https://hooks.example.com\n")
	if out, err := exec.Command("../scripts/build-channels.sh", filepath.Join(rt.home, ".tide", "channels")).CombinedOutput(); err != nil {
		t.Fatalf("build the plugins: %v\n%s", err, out)
	}
	key := rt.key("support")
	provider := func(name, token, more string) string {
		return fmt.Sprintf(`          %s:
            channel: telegram@1
            config: {token: "{{secret.%s}}", api_base: %q%s}
            conversation: {key: "{{secret.KEY}}"}
`, name, token, telegram.URL, more)
	}
	rt.install("support", "", "tools:\n  modules:\n    channels:\n      config:\n        providers:\n"+
		provider("polled", "POLLED", ", mode: polling")+provider("hooked", "HOOKED", ""))
	for name, value := range map[string]string{"POLLED": "1:polled", "HOOKED": "2:hooked", "KEY": key} {
		rt.run("tide", "secret", "set", "support", name, value)
	}
	message := func(update, id int, from int, text string) string {
		return fmt.Sprintf(`{"update_id":%d,"message":{"message_id":%d,"date":%d,"from":{"id":%d,"first_name":"Sam"},"chat":{"id":%d,"type":"private"},"text":%q}}`, update, id, time.Now().Unix(), from, from, text)
	}
	say := func(from int, text string) {
		mu.Lock()
		defer mu.Unlock()
		n := len(waiting) + 1
		waiting = append(waiting, message(n, n, from, text))
	}

	owner := call{key: key}
	say(42, "anyone here")
	waitFor(t, "the words to a stranger", func() bool { return count("1:polled", "sendMessage", "42", "I don't know this account yet") == 1 })
	code, out := rt.do(owner, "POST", "/v1/channels/support.polled/link-codes", map[string]any{"user": "sam", "context": map[string]any{"role": "drummer"}})
	if code >= 300 || str(out["code"]) == "" {
		t.Fatalf("a link code: %d %v", code, out)
	}
	say(42, "/start "+str(out["code"]))
	say(42, "who plays")
	waitFor(t, "the answer", func() bool { return count("1:polled", "sendMessage", "42", "who plays") == 1 })
	if !rt.llm.saw("drummer") {
		t.Error("the agent does not know who writes")
	}
	if count("1:polled", "sendChatAction", "42", "") == 0 {
		t.Error("typing was not shown")
	}

	mu.Lock()
	address, secret := str(hook["url"]), str(hook["secret_token"])
	mu.Unlock()
	if address != "https://hooks.example.com/channels/support.hooked" || secret == "" {
		t.Fatalf("the webhook given to Telegram: %q", address)
	}
	post := func(secret, body string) int {
		req, _ := http.NewRequest(http.MethodPost, local+strings.TrimPrefix(address, "https://hooks.example.com"), strings.NewReader(body))
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", secret)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	if code, out := rt.do(owner, "PUT", "/v1/channels/support.hooked/links/77", map[string]any{"user": "ana"}); code != http.StatusOK {
		t.Fatalf("link: %d %v", code, out)
	}
	if code := post("guess", message(1, 1, 77, "forged words")); code != http.StatusUnauthorized {
		t.Errorf("a post that is not from Telegram: %d", code)
	}
	for range 2 {
		if code := post(secret, message(1, 1, 77, "by the webhook")); code != http.StatusOK {
			t.Fatalf("a message: %d", code)
		}
	}
	waitFor(t, "the answer by the other bot", func() bool { return count("2:hooked", "sendMessage", "77", "by the webhook") > 0 })
	post(secret, message(2, 2, 77, "last words"))
	waitFor(t, "the next answer", func() bool { return count("2:hooked", "sendMessage", "77", "last words") > 0 })
	if n := count("2:hooked", "sendMessage", "77", "by the webhook"); n != 1 {
		t.Errorf("a message sent twice was answered %d times", n)
	}
	if rt.llm.saw("forged words") {
		t.Error("the agent read a forged message")
	}
}
