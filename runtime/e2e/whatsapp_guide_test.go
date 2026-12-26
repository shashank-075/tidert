//go:build e2e

package e2e

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestWhatsAppGuide follows docs/howtos/whatsapp-agent.md with the files written in it, and reaches the runtime as
// Meta does: through the public name of a tunnel. Only the addresses of Meta and of the model change.
func TestWhatsAppGuide(t *testing.T) {
	page, err := os.ReadFile("../../docs/howtos/whatsapp-agent.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := string(page)

	var mu sync.Mutex
	sent := map[string][]string{}
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer meta-token" || !strings.Contains(r.URL.Path, "/106540352242922/") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		defer mu.Unlock()
		if text, _ := body["text"].(map[string]any); text != nil {
			sent[str(body["to"])] = append(sent[str(body["to"])], str(text["body"]))
		}
		_, _ = fmt.Fprint(w, `{"messages":[{"id":"wamid.out"}]}`)
	}))
	t.Cleanup(meta.Close)
	reads := func(to, text string) func() bool {
		return func() bool {
			mu.Lock()
			defer mu.Unlock()
			return strings.Contains(strings.Join(sent[to], "\n"), text)
		}
	}

	config := strings.TrimPrefix(guideBlock(t, guide, "~/.tide/config.yaml"), "public_api:\n  enabled: true\n")
	rt := startRuntimeWith(t, config+fmt.Sprintf("  ops_url: http://127.0.0.1:%d\n", freePort(t)))

	app := guideBlock(t, guide, "whatsapp-agent/app.yaml")
	app = replaceOnce(t, app, "https://api.openai.com/v1", rt.llm.url())
	app = replaceOnce(t, app, "              access_token: ", fmt.Sprintf("              api_base: %q\n              access_token: ", meta.URL))
	install := func(manifest string) {
		t.Helper()
		dir := filepath.Join(rt.home, "whatsapp-agent")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		rt.run("tide", "install", "./whatsapp-agent")
	}
	install(app)
	key := rt.key("whatsapp-agent")
	for name, value := range map[string]string{
		"OPENAI_API_KEY": "k", "WHATSAPP_TOKEN": "meta-token", "WHATSAPP_APP_SECRET": "app-secret",
		"WHATSAPP_VERIFY_TOKEN": "verify", "PROJECT_KEY": key,
	} {
		rt.run("tide", "secret", "set", "whatsapp-agent", name, value)
	}

	tunnel := func(method, path, body, signature string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, rt.url+path, strings.NewReader(body))
		req.Host = "demo.trycloudflare.com"
		req.Header.Set("X-Hub-Signature-256", signature)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(raw)
	}
	const at = "/channels/whatsapp-agent.phone"
	waitFor(t, "Meta's check of the address", func() bool {
		code, out := tunnel("GET", at+"?hub.mode=subscribe&hub.verify_token=verify&hub.challenge=4242", "", "")
		return code == http.StatusOK && out == "4242"
	})
	if code, _ := tunnel("GET", at+"?hub.mode=subscribe&hub.verify_token=guess&hub.challenge=4242", "", ""); code != http.StatusForbidden {
		t.Errorf("a wrong verify token: %d", code)
	}
	for _, path := range []string{"/api/apps", "/v1/conversations", "/health"} {
		if code, _ := tunnel("GET", path, "", ""); code != http.StatusForbidden {
			t.Errorf("%s answers %d through the tunnel", path, code)
		}
	}

	n := 0
	say := func(from, text, secret string) int {
		t.Helper()
		n++
		body := fmt.Sprintf(`{"entry":[{"changes":[{"value":{"metadata":{"phone_number_id":"106540352242922"},"messages":[{"id":"wamid.%d","from":%q,"timestamp":"%d","type":"text","text":{"body":%q}}]}}]}]}`,
			n, from, time.Now().Unix(), text)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(body))
		code := 0
		// The channel answers 503 while it opens with new settings, and Meta posts the message again.
		waitFor(t, "the channel to take a message", func() bool {
			code, _ = tunnel("POST", at, body, "sha256="+hex.EncodeToString(mac.Sum(nil)))
			return code != http.StatusServiceUnavailable
		})
		return code
	}
	if code := say("33612345678", "a forged message", "guess"); code != http.StatusUnauthorized {
		t.Errorf("a message Meta did not sign: %d", code)
	}
	if code := say("33612345678", "hello from the guide", "app-secret"); code != http.StatusOK {
		t.Fatalf("a message: %d", code)
	}
	waitFor(t, "the agent's first answer", reads("33612345678", "hello from the guide"))
	say("447700900123", "a stranger's words", "app-secret")
	waitFor(t, "the stranger to be turned away", reads("447700900123", "I don't know this account yet"))
	if rt.llm.saw("a stranger's words") || rt.llm.saw("a forged message") {
		t.Error("the model read a message it should not have")
	}

	// The part for a product: linked users only.
	allow := `users: { mode: allowlist, allow: ["+33612345678"] }`
	linked := `users: { mode: linked }`
	if !strings.Contains(guide, linked) {
		t.Fatal("the guide does not say how to open the agent to a product's users")
	}
	opened := func() int {
		b, _ := os.ReadFile(filepath.Join(rt.home, "tided.log"))
		return strings.Count(string(b), `msg="channel: instance open" instance=whatsapp-agent.phone`)
	}
	before := opened()
	install(replaceOnce(t, app, allow, linked))
	waitFor(t, "the channel to open again with linked users", func() bool { return opened() > before })
	links := "/v1/channels/whatsapp-agent.phone/links/%2B447700900123"
	waitFor(t, "a link made by the product", func() bool {
		code, _ := rt.do(call{key: key}, "PUT", links, map[string]any{"user": "u_123"})
		return code == http.StatusOK
	})
	if code := say("447700900123", "now I am known", "app-secret"); code != http.StatusOK {
		t.Fatalf("a message after the settings changed: %d", code)
	}
	waitFor(t, "the answer to the linked person", reads("447700900123", "now I am known"))
}
