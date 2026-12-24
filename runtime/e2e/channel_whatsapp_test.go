//go:build e2e

package e2e

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestChannelWhatsApp talks to an agent through the shipped WhatsApp plugin and a server that plays Meta.
func TestChannelWhatsApp(t *testing.T) {
	var mu sync.Mutex
	var sent []map[string]any
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer meta-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		body := map[string]any{}
		if strings.HasSuffix(r.URL.Path, "/media") {
			body["upload"] = string(raw)
		} else {
			_ = json.Unmarshal(raw, &body)
		}
		sent = append(sent, body)
		_, _ = fmt.Fprintf(w, `{"id":"media-1","messages":[{"id":"wamid.out%d"}]}`, len(sent))
	}))
	t.Cleanup(meta.Close)
	// to is the "to" or the "recipient" of the messages that hold text.
	to := func(text string) string {
		mu.Lock()
		defer mu.Unlock()
		for _, b := range sent {
			if inner, _ := b["text"].(map[string]any); strings.Contains(str(inner["body"]), text) {
				return str(b["to"]) + str(b["recipient"])
			}
		}
		return ""
	}

	failures := map[string]string{} // client_message_id → why, as the app's server hears it
	app := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var e struct {
			Type, Error string
			Message     map[string]any
		}
		_ = json.NewDecoder(r.Body).Decode(&e)
		if e.Type == "message.failed" {
			mu.Lock()
			defer mu.Unlock()
			failures[str(e.Message["client_message_id"])] = e.Error
		}
	}))
	t.Cleanup(app.Close)

	t.Setenv("TIDE_BG_OPS_TOKEN", channelOpsToken)
	hooks := fmt.Sprintf("http://127.0.0.1:%d", freePort(t))
	rt := startRuntimeWith(t, "features:\n  channel_plugins: true\nbackground:\n  manage: true\n  ops_url: "+hooks+"\n  public_url: "+hooks+"\n")
	if out, err := exec.Command("../scripts/build-channels.sh", filepath.Join(rt.home, ".tide", "channels")).CombinedOutput(); err != nil {
		t.Fatalf("build the plugins: %v\n%s", err, out)
	}
	key := rt.key("support")
	rt.install("support", "", fmt.Sprintf(`tools:
  modules:
    channels:
      config:
        providers:
          phone:
            channel: whatsapp@1
            config:
              phone_number_id: "1001"
              access_token: "{{secret.TOKEN}}"
              app_secret: "{{secret.APP}}"
              verify_token: "{{secret.VERIFY}}"
              api_base: %q
            conversation:
              key: "{{secret.KEY}}"
              events: {url: %q, secret: events-secret}
`, meta.URL, app.URL))
	for name, value := range map[string]string{"TOKEN": "meta-token", "APP": "app-secret", "VERIFY": "verify", "KEY": key} {
		rt.run("tide", "secret", "set", "support", name, value)
	}
	const at = "/channels/support.phone"
	waitFor(t, "Meta's check of the address", func() bool {
		res, err := http.Get(hooks + at + "?hub.mode=subscribe&hub.verify_token=verify&hub.challenge=4242")
		if err != nil {
			return false
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode == http.StatusOK && string(raw) == "4242"
	})
	post := func(value string) int {
		body := `{"entry":[{"changes":[{"value":{"metadata":{"phone_number_id":"1001"},` + value + `}}]}]}`
		mac := hmac.New(sha256.New, []byte("app-secret"))
		mac.Write([]byte(body))
		req, _ := http.NewRequest(http.MethodPost, hooks+at, strings.NewReader(body))
		req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	say := func(id, from, text string) int {
		return post(fmt.Sprintf(`"messages":[{"id":%q,%s,"timestamp":"%d","type":"text","text":{"body":%q}}]`, id, from, time.Now().Unix(), text))
	}

	owner := call{key: key}
	const links = "/v1/channels/support.phone/links/"
	if code, out := rt.do(owner, "PUT", links+url.PathEscape("06 12 34 56 78"), map[string]any{"user": "sam"}); code != http.StatusUnprocessableEntity {
		t.Errorf("a number without its country code: %d %v", code, out)
	}
	if code, out := rt.do(owner, "PUT", links+url.PathEscape("+33 6 12 34 56 78"), map[string]any{"user": "sam", "context": map[string]any{"role": "drummer"}}); code != http.StatusOK || out["sender"] != "33612345678" {
		t.Fatalf("link a number as people write it: %d %v", code, out)
	}
	for range 2 {
		if code := say("wamid.1", `"from":"33612345678","from_user_id":"FR.77"`, "who plays"); code != http.StatusOK {
			t.Fatalf("a message: %d", code)
		}
	}
	waitFor(t, "the answer", func() bool { return to("who plays") == "33612345678" })
	// WhatsApp now hides the number.
	say("wamid.2", `"from_user_id":"FR.77"`, "and tomorrow")
	waitFor(t, "the answer to the same person", func() bool { return to("and tomorrow") == "33612345678" })
	if !rt.llm.saw("drummer") {
		t.Error("the agent does not know who writes")
	}
	_, all := rt.do(call{key: key, user: "sam"}, "GET", "/v1/conversations", nil)
	if n := len(asList(all["data"])); n != 1 {
		t.Errorf("sam has %d conversations, want 1", n)
	}
	say("wamid.3", `"from_user_id":"FR.88"`, "hello")
	waitFor(t, "the words to a stranger", func() bool { return to("I don't know this account yet") == "FR.88" })

	// Ana never wrote: WhatsApp takes no free message to her.
	rt.do(owner, "PUT", links+"447700900123", map[string]any{"user": "ana"})
	const messages = "/v1/channels/support.phone/messages"
	state := func(id string) (string, string) {
		_, out := rt.do(owner, "GET", messages+"/"+id, nil)
		return str(out["status"]), str(out["error"])
	}
	rt.do(owner, "POST", messages, map[string]any{"user": "ana", "text": "too late", "client_message_id": "bare"})
	waitFor(t, "the refusal", func() bool { s, why := state("bare"); return s == "failed" && strings.Contains(why, "send a template") })
	reminder := map[string]any{"user": "ana", "text": "Your show moved to 21:00", "client_message_id": "r1", "template": map[string]any{"name": "news", "language": "en", "params": []string{"Ana"}}}
	if code, out := rt.do(owner, "POST", messages, reminder); code != http.StatusOK {
		t.Fatalf("send with a template: %d %v", code, out)
	}
	waitFor(t, "the message to be held", func() bool { s, _ := state("r1"); return s == "waiting" })
	invitations := func() (ids []string) {
		mu.Lock()
		defer mu.Unlock()
		for i, b := range sent {
			if tpl, _ := b["template"].(map[string]any); str(tpl["name"]) == "news" && b["to"] == "447700900123" {
				ids = append(ids, fmt.Sprintf("wamid.out%d", i+1))
			}
		}
		return ids
	}
	// What follows waits behind the same invitation.
	next := maps.Clone(reminder)
	next["text"], next["client_message_id"] = "Doors open at 19:00", "r2"
	rt.do(owner, "POST", messages, next)
	waitFor(t, "the next message to be held", func() bool { s, _ := state("r2"); return s == "waiting" })
	if n := len(invitations()); n != 1 || to("moved to 21:00") != "" {
		t.Fatalf("the template was sent %d times, the message to %q", n, to("moved to 21:00"))
	}
	// WhatsApp could not deliver the invitation. The person may write all the same.
	post(fmt.Sprintf(`"statuses":[{"id":%q,"status":"failed","timestamp":"1798000000","recipient_id":"447700900123","errors":[{"code":131042,"title":"Payment issue"}]}]`, invitations()[0]))
	waitFor(t, "the app to be able to read why", func() bool { s, why := state("r1"); return s == "waiting" && strings.Contains(why, "Payment issue") })
	say("wamid.4", `"from":"447700900123"`, "what news")
	waitFor(t, "the message, then the answer", func() bool { return to("what news") != "" })
	if s, _ := state("r1"); s != "sent" || to("moved to 21:00") != "447700900123" {
		t.Errorf("once she wrote, the message is %s", s)
	}
	if !rt.llm.sawTogether("what news", "moved to 21:00") {
		t.Error("the agent does not know what the app sent")
	}
	// WhatsApp says later that it could not deliver it.
	mu.Lock()
	id := ""
	for i, b := range sent {
		if inner, _ := b["text"].(map[string]any); str(inner["body"]) == "Your show moved to 21:00" {
			id = fmt.Sprintf("wamid.out%d", i+1)
		}
	}
	mu.Unlock()
	post(fmt.Sprintf(`"statuses":[{"id":%q,"status":"failed","timestamp":"1798000000","recipient_id":"447700900123","errors":[{"code":131026,"title":"Message undeliverable"}]}]`, id))
	waitFor(t, "the app to know", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return strings.Contains(failures["r1"], "131026") && strings.Contains(failures["bare"], "template")
	})
	if s, why := state("r1"); s != "failed" || !strings.Contains(why, "undeliverable") {
		t.Errorf("an undelivered message is %s: %s", s, why)
	}

	mu.Lock()
	defer mu.Unlock()
	answers, typing := 0, map[string]bool{}
	for _, b := range sent {
		if inner, _ := b["text"].(map[string]any); strings.Contains(str(inner["body"]), "who plays") {
			answers++
		}
		if b["typing_indicator"] != nil {
			typing[str(b["message_id"])] = true
		}
	}
	if answers != 1 {
		t.Errorf("a message Meta sent twice was answered %d times", answers)
	}
	if !typing["wamid.1"] || !typing["wamid.2"] {
		t.Errorf("typing was shown for %v", typing)
	}
}
