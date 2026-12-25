//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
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

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const channelOpsToken = "e2e-ops-token"

// platform is the messaging service the echo plugin talks to. Like a real one, it drops a send whose idempotency key it
// has already seen.
type platform struct {
	srv  *httptest.Server
	mu   sync.Mutex
	seen map[string]bool
	sent []string
	// buttons are the ids of every button sent, in order.
	buttons []string
}

func newPlatform(t *testing.T) *platform {
	p := &platform{seen: map[string]bool{}}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte("doors open at 19h45"))
			return
		}
		var in struct {
			To, Text string
			File     struct {
				Name    string
				Content []byte
			}
			Choices []struct{ ID, Label string }
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		p.mu.Lock()
		defer p.mu.Unlock()
		if key := r.Header.Get("Idempotency-Key"); !p.seen[key] {
			p.seen[key] = true
			if in.File.Name != "" {
				in.Text = "<" + in.File.Name + "> " + string(in.File.Content)
			}
			p.sent = append(p.sent, in.To+": "+in.Text)
			for _, c := range in.Choices {
				p.buttons = append(p.buttons, c.ID)
			}
		}
		_, _ = w.Write([]byte(`{"id":"m"}`))
	}))
	t.Cleanup(func() {
		p.srv.Close()
		if t.Failed() {
			t.Logf("the platform received %q", p.all())
		}
	})
	return p
}

func (p *platform) all() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.sent...)
}

func (p *platform) button(i int) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i >= len(p.buttons) {
		return ""
	}
	return p.buttons[i]
}

func (p *platform) count(part string) int {
	n := 0
	for _, s := range p.all() {
		if strings.Contains(s, part) {
			n++
		}
	}
	return n
}

type channelRig struct {
	*runtime
	platform *platform
	hooks    string
	key      string
}

// startChannels starts a runtime whose app "support" answers on the echo plugin, installed in the user's own directory.
func startChannels(t *testing.T, users string) *channelRig {
	t.Helper()
	return startChannelsWith(t, users, "")
}

// startChannelsWith adds modules to the app.
func startChannelsWith(t *testing.T, users, modules string) *channelRig {
	t.Helper()
	t.Setenv("TIDE_BG_OPS_TOKEN", channelOpsToken)
	hooks := fmt.Sprintf("http://127.0.0.1:%d", freePort(t))
	rt := startRuntimeWith(t, "features:\n  channel_plugins: true\nbackground:\n  manage: true\n  ops_url: "+hooks+"\n  public_url: "+hooks+"\n")
	g := &channelRig{runtime: rt, platform: newPlatform(t), hooks: hooks}
	dir := filepath.Join(rt.home, ".tide", "channels", "echo", "1.0.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", filepath.Join(dir, "echo"), "../pkg/channel/examples/echo").CombinedOutput(); err != nil {
		t.Fatalf("build the plugin: %v\n%s", err, out)
	}
	manifest, err := os.ReadFile("../pkg/channel/examples/echo/channel.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "channel.yaml"), manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	g.key = rt.key("support")
	rt.install("support", "", fmt.Sprintf(`tools:
  modules:
    channels:
      config:
        providers:
          chat:
            channel: echo@1
            config: {api_base: %q, webhook_secret: "{{secret.HOOK}}"}
            conversation:
              key: "{{secret.KEY}}"
              users: {%s}
%s`, g.platform.srv.URL, users, modules))
	for name, value := range map[string]string{"HOOK": "s3cret", "KEY": g.key} {
		rt.run("tide", "secret", "set", "support", name, value)
	}
	g.waitOpen()
	return g
}

// waitOpen waits until the instance answers the platform: 400 for an empty message with the right secret.
func (g *channelRig) waitOpen() {
	g.t.Helper()
	waitFor(g.t, "the channel to open", func() bool {
		return g.post("/channels/support.chat", map[string]string{"X-Echo-Secret": "s3cret"}, `{}`) == http.StatusBadRequest
	})
}

func (g *channelRig) post(path string, headers map[string]string, body string) int {
	req, _ := http.NewRequest(http.MethodPost, g.hooks+path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	defer res.Body.Close()
	return res.StatusCode
}

func (g *channelRig) write(id, from, text string) {
	g.t.Helper()
	body, _ := json.Marshal(map[string]string{"id": id, "from": from, "text": text})
	if code := g.post("/channels/support.chat", map[string]string{"X-Echo-Secret": "s3cret"}, string(body)); code != http.StatusOK {
		g.t.Fatalf("the platform's message was answered %d", code)
	}
}

func (g *channelRig) linkCode(user string) string {
	g.t.Helper()
	code, out := g.do(call{key: g.key}, "POST", "/v1/channels/support.chat/link-codes", map[string]any{"user": user})
	if str(out["code"]) == "" {
		g.t.Fatalf("no code: %d %v", code, out)
	}
	return str(out["code"])
}

func TestChannelPlugin_TheAgentKnowsWhatTheAppSaysOfTheSender(t *testing.T) {
	g := startChannels(t, "mode: linked")
	owner := call{key: g.key}
	const at = "/v1/channels/support.chat/links/33612"
	if code, out := g.do(owner, "PUT", "/v1/users/sam", map[string]any{"claims": map[string]any{"role": "tour-manager-role"}}); code >= 300 {
		t.Fatalf("claims: %d %v", code, out)
	}
	if code, out := g.do(owner, "PUT", at, map[string]any{"user": "sam", "context": map[string]any{"city": "based-in-lyon"}}); code != http.StatusOK {
		t.Fatalf("link: %d %v", code, out)
	}
	g.write("1", "33612", "hello")
	waitFor(t, "the first answer", func() bool { return g.platform.count("Echo: hello") == 1 })
	if !g.llm.sawTogether("hello", "based-in-lyon", "tour-manager-role") {
		t.Errorf("the agent did not learn the city and the role")
	}
	g.do(owner, "PUT", at, map[string]any{"user": "sam", "context": map[string]any{"city": "moved-to-paris"}})
	g.write("2", "33612", "again")
	waitFor(t, "the second answer", func() bool { return g.platform.count("Echo: again") == 1 })
	if !g.llm.sawTogether("again", "moved-to-paris") {
		t.Errorf("the agent did not learn the new city")
	}
	if code, out := g.do(owner, "PUT", at, map[string]any{"user": "sam", "context": map[string]any{"big": strings.Repeat("x", 17<<10)}}); code != http.StatusUnprocessableEntity {
		t.Errorf("a context of 17 KB: %d %v", code, out)
	}

	_, code := g.do(owner, "POST", "/v1/channels/support.chat/link-codes", map[string]any{"user": "kim", "context": map[string]any{"city": "lives-in-rome"}})
	g.write("3", "44700", str(code["code"]))
	waitFor(t, "the link", func() bool { return g.platform.count("44700:") == 1 })
	g.write("4", "44700", "ciao")
	waitFor(t, "the answer to kim", func() bool { return g.platform.count("Echo: ciao") == 1 })
	if !g.llm.sawTogether("ciao", "lives-in-rome") || g.llm.sawTogether("ciao", "moved-to-paris") {
		t.Errorf("kim's agent did not get kim's context, or got sam's")
	}
}

func TestChannelPlugin_TheAppWritesFirst(t *testing.T) {
	g := startChannels(t, "mode: linked")
	owner := call{key: g.key}
	const at = "/v1/channels/support.chat"
	send := func(c call, body map[string]any) (int, map[string]any) { return g.do(c, "POST", at+"/messages", body) }
	reminder := map[string]any{"user": "sam", "text": "Your show starts at 20h", "client_message_id": "r/1"}
	if code, out := send(owner, reminder); code != http.StatusNotFound {
		t.Fatalf("a message to a person nobody linked: %d %v", code, out)
	}
	g.do(owner, "PUT", at+"/links/33612", map[string]any{"user": "sam"})
	if code, _ := send(call{key: g.runtime.key("support")}, reminder); code != http.StatusNotFound {
		t.Fatalf("another project wrote to sam: %d", code)
	}
	for range 2 {
		if code, out := send(owner, reminder); code != http.StatusOK || str(out["id"]) != "r/1" || str(out["sender"]) != "33612" {
			t.Fatalf("send: %d %v", code, out)
		}
	}
	waitFor(t, "the reminder", func() bool { return g.platform.count("33612: Your show starts at 20h") == 1 })
	waitFor(t, "its status", func() bool {
		_, out := g.do(owner, "GET", at+"/messages/r%2F1", nil)
		return str(out["status"]) == "sent"
	})
	g.write("1", "33612", "what is the address")
	waitFor(t, "the answer", func() bool { return g.platform.count("what is the address") == 1 })
	if !g.llm.sawTogether("what is the address", "Your show starts at 20h") {
		t.Errorf("the agent does not know what the app sent")
	}
	g.write("2", "33612", "thanks")
	waitFor(t, "the second answer", func() bool { return g.platform.count("Echo: thanks") == 1 })
	if g.platform.count("Your show starts at 20h") != 2 { // the reminder, and the echo of the first message
		t.Errorf("the reminder was sent again, or read twice: %q", g.platform.all())
	}
	if code, out := g.do(owner, "GET", at+"/messages/none", nil); code != http.StatusNotFound {
		t.Errorf("a message nobody sent: %v", out)
	}
	g.do(owner, "PUT", at+"/links/44700", map[string]any{"user": "sam"})
	if code, _ := send(owner, map[string]any{"user": "sam", "text": "x"}); code != http.StatusConflict {
		t.Errorf("a user with two phones: %d", code)
	}
	if code, _ := send(owner, map[string]any{"sender": "44700", "text": "on this phone"}); code != http.StatusOK {
		t.Errorf("one phone of two: %d", code)
	}
	waitFor(t, "the message to the second phone", func() bool { return g.platform.count("44700: on this phone") == 1 })
}

func TestChannelPlugin_TheAppSendsAFileAndHearsWhatHappens(t *testing.T) {
	var mu sync.Mutex
	var heard []map[string]any
	down, bad := true, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		m := hmac.New(sha256.New, []byte("events-secret"))
		_, _ = fmt.Fprintf(m, "%s.%s.%s", r.Header.Get("Webhook-Id"), r.Header.Get("Webhook-Timestamp"), body)
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Webhook-Signature") != "v1,"+base64.StdEncoding.EncodeToString(m.Sum(nil)) {
			bad++
		}
		if down {
			down = false
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		var e map[string]any
		_ = json.Unmarshal(body, &e)
		heard = append(heard, e)
	}))
	t.Cleanup(srv.Close)
	g := startChannels(t, fmt.Sprintf("mode: linked}\n              events: {url: %q, secret: events-secret", srv.URL))
	owner := call{key: g.key}
	const at = "/v1/channels/support.chat"

	g.write("1", "33612", "hello")
	code := g.linkCode("sam")
	g.write("2", "33612", code)
	waitFor(t, "the link", func() bool { return g.platform.count("Your account is linked") == 1 })
	g.write("3", "33612", "who plays")
	waitFor(t, "the answer", func() bool { return g.platform.count("Echo: who plays") == 1 })

	upload := func(key string) string {
		req, _ := http.NewRequest(http.MethodPost, g.url+"/v1/files?name=rider.txt", strings.NewReader("two towels"))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "text/plain")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var f struct{ Hash string }
		_ = json.NewDecoder(res.Body).Decode(&f)
		return f.Hash
	}
	hash := upload(g.key)
	file := map[string]any{"user": "sam", "text": "Here is the rider", "client_message_id": "rider-1", "attachments": []map[string]any{{"hash": hash, "mime": "text/plain", "name": "rider.txt"}}}
	if code, out := g.do(owner, "POST", at+"/messages", file); code != http.StatusOK {
		t.Fatalf("send the file: %d %v", code, out)
	}
	waitFor(t, "the file", func() bool { return g.platform.count("33612: <rider.txt> two towels") == 1 })
	if code, _ := g.do(call{key: g.key, user: "sam"}, "GET", "/v1/files/"+hash+"?grant=9999999999.00", nil); code != http.StatusNotFound {
		t.Errorf("a forged grant opened the file: %d", code)
	}
	g.write("4", "33612", "got it")
	waitFor(t, "the answer after the file", func() bool { return g.platform.count("got it") == 1 })
	if !g.llm.sawTogether("got it", "Here is the rider", "rider.txt") {
		t.Errorf("the agent does not know that the app sent a file")
	}

	want := []string{
		"message.received: hello", "message.sent: I don't know this account yet. Send me the link code shown in the app.",
		"message.received: the code", "link.created: ", "message.sent: Your account is linked. You can write to me here.",
		"message.received: who plays", "message.sent: Echo: who plays",
		"message.sent: Here is the rider (rider-1)", "message.sent: rider.txt (rider-1)", "message.received: got it",
	}
	told := func() (all []string, users map[string]string) {
		mu.Lock()
		defer mu.Unlock()
		users = map[string]string{}
		for _, e := range heard {
			m, _ := e["message"].(map[string]any)
			text := str(m["text"]) + str(m["file"])
			if str(m["text"]) == code {
				text = "the code"
			}
			if id := str(m["client_message_id"]); id != "" {
				text += " (" + id + ")"
			}
			all = append(all, str(e["type"])+": "+text)
			users[text] = str(e["user"])
		}
		return all, users
	}
	waitFor(t, "every event", func() bool { all, _ := told(); return len(all) == len(want)+1 }) // and the last answer
	all, users := told()
	for _, pair := range [][2]int{{0, 1}, {2, 3}, {3, 4}, {4, 5}, {5, 6}, {7, 8}} {
		if first, then := want[pair[0]], want[pair[1]]; slices.Index(all, first) > slices.Index(all, then) {
			t.Errorf("heard %q before %q: %q", then, first, all)
		}
	}
	for _, w := range want {
		if !slices.Contains(all, w) {
			t.Errorf("not heard: %s in %q", w, all)
		}
	}
	if users["who plays"] != "sam" || users["got it"] != "sam" || users["rider.txt (rider-1)"] != "sam" {
		t.Errorf("the events do not name the user: %v", users)
	}
	mu.Lock()
	defer mu.Unlock()
	if bad != 0 {
		t.Errorf("%d events were not signed as they should be", bad)
	}
	ids := map[string]bool{}
	for _, e := range heard {
		if ids[str(e["id"])] {
			t.Errorf("the event %v was sent again after it was taken", e)
		}
		ids[str(e["id"])] = true
	}
}

// A channel its author writes in another language, with no SDK, gets links, codes and context from the host.
func TestChannelPlugin_AChannelWrittenByAnyoneHasLinksAndContext(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	g := startChannels(t, "mode: linked")
	if err := os.CopyFS(filepath.Join(g.home, ".tide", "channels", "chatbox", "1.0.0"), os.DirFS("../pkg/channel/examples/chatbox")); err != nil {
		t.Fatal(err)
	}
	key := g.runtime.key("desk")
	g.install("desk", "", fmt.Sprintf(`tools:
  modules:
    channels:
      config:
        providers:
          box:
            channel: chatbox@1
            config: {api_base: %q, webhook_token: "{{secret.TOKEN}}"}
            conversation: {key: "{{secret.KEY}}"}
`, g.platform.srv.URL))
	g.run("tide", "secret", "set", "desk", "TOKEN", "t0ken")
	time.Sleep(500 * time.Millisecond)
	if code := g.post("/channels/desk.box", map[string]string{"X-Chatbox-Token": "t0ken"}, "{}"); code == http.StatusBadRequest {
		t.Errorf("the channel opened without the project's key")
	}
	g.run("tide", "secret", "set", "desk", "KEY", key)
	post := func(id, from, text string) int {
		body, _ := json.Marshal(map[string]string{"message_id": id, "user": from, "body": text})
		return g.post("/channels/desk.box", map[string]string{"X-Chatbox-Token": "t0ken"}, string(body))
	}
	waitFor(t, "the channel to open", func() bool {
		return g.post("/channels/desk.box", map[string]string{"X-Chatbox-Token": "t0ken"}, "{}") == http.StatusBadRequest
	})
	owner := call{key: key}
	if code, out := g.do(owner, "PUT", "/v1/channels/desk.box/links/ana-1", map[string]any{"user": "ana", "context": map[string]any{"city": "based-in-oslo"}}); code != http.StatusOK {
		t.Fatalf("link: %d %v", code, out)
	}
	post("1", "ana-1", "good morning")
	waitFor(t, "the answer to ana", func() bool { return g.platform.count("ana-1: Echo: good morning") == 1 })
	if !g.llm.sawTogether("good morning", "based-in-oslo") {
		t.Errorf("the agent did not learn the city")
	}

	_, out := g.do(owner, "POST", "/v1/channels/desk.box/link-codes", map[string]any{"user": "bob", "context": map[string]any{"city": "based-in-rome"}})
	post("2", "bob-1", "/start "+str(out["code"]))
	waitFor(t, "bob's link", func() bool { return g.platform.count("bob-1:") == 1 })
	post("3", "bob-1", "good evening")
	waitFor(t, "the answer to bob", func() bool { return g.platform.count("bob-1: Echo: good evening") == 1 })
	if !g.llm.sawTogether("good evening", "based-in-rome") || g.llm.sawTogether("good evening", "based-in-oslo") {
		t.Errorf("the agent did not get bob's city, or got ana's")
	}
	if code, out := g.do(owner, "GET", "/v1/channels/support.chat/links", nil); code != http.StatusNotFound {
		t.Errorf("one app's key read the links of another project's channel: %d %v", code, out)
	}
}

func TestChannelPlugin_TheAppSaysWhoASenderIs(t *testing.T) {
	g := startChannels(t, "mode: linked, unknown_text: who are you")
	owner, stranger := call{key: g.key}, call{key: g.runtime.key("support")}
	const at = "/v1/channels/support.chat/links"
	link := func(c call, sender, user string) (int, map[string]any) {
		return g.do(c, "PUT", at+"/"+sender, map[string]any{"user": user})
	}
	if code, out := link(stranger, "+33612", "sam"); code != http.StatusNotFound {
		t.Fatalf("another project linked a phone here: %d %v", code, out)
	}
	if code, out := link(call{key: g.key, user: "sam"}, "+33612", "sam"); code < 400 {
		t.Fatalf("a call made for one user linked a phone: %d %v", code, out)
	}
	if code, out := link(owner, "+33612", "sam"); code != http.StatusOK || str(out["user"]) != "sam" || str(out["sender"]) != "+33612" {
		t.Fatalf("the link: %d %v", code, out)
	}

	g.write("1", "+33612", "when do I play")
	waitFor(t, "the answer to sam", func() bool { return g.platform.count("Echo: when do I play") == 1 })
	_, before := g.do(owner, "GET", at+"/+33612", nil)
	link(owner, "+33612", "sam")
	if _, after := g.do(owner, "GET", at+"/+33612", nil); str(before["conversation"]) == "" || after["conversation"] != before["conversation"] {
		t.Errorf("the same link sent again changed the conversation: %v, %v", before, after)
	}

	link(owner, "+33612", "kim")
	g.write("2", "+33612", "and me")
	waitFor(t, "the answer to kim", func() bool { return g.platform.count("Echo: and me") == 1 })
	for _, who := range []string{"sam", "kim"} {
		if _, out := g.do(call{key: g.key, user: who}, "GET", "/v1/conversations", nil); len(asList(out["data"])) != 1 {
			t.Errorf("%s has %v", who, out)
		}
	}
	link(owner, "+44700", "kim")
	if _, out := g.do(owner, "GET", at+"?user=kim&limit=1", nil); len(asList(out["data"])) != 1 || str(out["next_cursor"]) == "" {
		t.Errorf("the first page of kim's links: %v", out)
	}
	if _, out := g.do(owner, "GET", at+"?user=sam", nil); len(asList(out["data"])) != 0 {
		t.Errorf("sam still has %v", out)
	}

	if code, out := g.do(owner, "DELETE", "/v1/users/kim", nil); code != http.StatusOK {
		t.Fatalf("delete kim: %d %v", code, out)
	}
	if _, out := g.do(owner, "GET", at, nil); len(asList(out["data"])) != 0 {
		t.Errorf("a deleted user is still linked: %v", out)
	}
	g.write("3", "+33612", "still there?")
	waitFor(t, "the answer to a stranger", func() bool { return g.platform.count("who are you") == 1 })
}

func TestChannelPlugin_ALinkedPersonTalksToTheirOwnAgent(t *testing.T) {
	g := startChannels(t, "mode: linked, unknown_text: who are you, linked_text: welcome")
	if code := g.post("/ops/projects/p/channels/support.chat/link-codes?user=u1", nil, ""); code != http.StatusUnauthorized {
		t.Fatalf("a code was given without the ops token: %d", code)
	}

	g.write("1", "phone-1", "hello there")
	waitFor(t, "the answer to a stranger", func() bool { return g.platform.count("who are you") == 1 })
	if n := g.llm.callCount(); n != 0 {
		t.Fatalf("a stranger reached the model %d times", n)
	}

	g.write("2", "phone-1", g.linkCode("u1"))
	waitFor(t, "the link", func() bool { return g.platform.count("welcome") == 1 })

	g.write("3", "phone-1", "my order is late")
	g.write("3", "phone-1", "my order is late")
	waitFor(t, "the answer", func() bool { return g.platform.count("my order is late") == 1 })
	g.write("4", "phone-1", "any news")
	waitFor(t, "the second answer", func() bool { return g.platform.count("any news") == 1 })

	_, mine := g.do(call{key: g.key, user: "u1"}, "GET", "/v1/conversations", nil)
	if list := asList(mine["data"]); len(list) != 1 {
		t.Fatalf("u1 has %d conversations, one expected: %v", len(list), mine)
	}
	_, others := g.do(call{key: g.key, user: "u2"}, "GET", "/v1/conversations", nil)
	if list := asList(others["data"]); len(list) != 0 {
		t.Fatalf("u2 sees %v", others)
	}
	if n := g.platform.count("my order is late"); n != 1 {
		t.Fatalf("a message delivered twice by the platform was answered %d times: %v", n, g.platform.all())
	}
}

func TestChannelPlugin_ADocumentReachesTheAgent(t *testing.T) {
	g := startChannels(t, "mode: open")
	body := `{"id":"1","from":"phone-1","media":{"type":"file","ref":"plan","mime":"text/plain","name":"plan.txt","size":19}}`
	if code := g.post("/channels/support.chat", map[string]string{"X-Echo-Secret": "s3cret"}, body); code != http.StatusOK {
		t.Fatalf("the platform's document was answered %d", code)
	}
	waitFor(t, "an answer", func() bool { return len(g.platform.all()) == 1 })
	if !g.llm.saw("doors open at 19h45") {
		t.Errorf("the agent did not read the document: answered %q", g.platform.all())
	}
	if g.platform.count("could not be read") != 0 || g.platform.count("Sorry") != 0 {
		t.Errorf("the document was refused: %q", g.platform.all())
	}
}

func TestChannelPlugin_AToolGivesAFileToThePerson(t *testing.T) {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "office", Version: "v1"}, nil)
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "get_contract", Description: "Gives the contract."},
		func(context.Context, *mcpsdk.CallToolRequest, map[string]any) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.EmbeddedResource{
				Annotations: &mcpsdk.Annotations{Audience: []mcpsdk.Role{"user"}},
				Resource:    &mcpsdk.ResourceContents{URI: "office://contract.txt", MIMEType: "text/plain", Text: "the fee is 900"},
			}}}, nil, nil
		})
	office := httptest.NewServer(mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, nil))
	defer office.Close()

	g := startChannelsWith(t, "mode: open", fmt.Sprintf("    mcp:\n      config:\n        servers:\n          office: {transport: streamable_http, url: %q}\n", office.URL))
	g.llm.setRules(rule{When: "contract please", Tool: "get_contract"})
	if code := g.post("/channels/support.chat", map[string]string{"X-Echo-Secret": "s3cret"}, `{"id":"1","from":"phone-1","text":"contract please"}`); code != http.StatusOK {
		t.Fatalf("the message was answered %d", code)
	}
	waitFor(t, "the answer and the file", func() bool { return len(g.platform.all()) >= 2 })
	if all := g.platform.all(); len(all) != 2 || !strings.HasPrefix(all[0], "phone-1: Done:") || all[1] != "phone-1: <contract.txt> the fee is 900" {
		t.Errorf("the person received %q", all)
	}
	if g.llm.saw("the fee is 900") || !g.llm.saw("contract.txt") {
		t.Errorf("the model must know the file and not read it")
	}
}

const approveWrites = `    filesystem: {}
  capabilities:
    default_policy: block
    approve:
      - module: filesystem
        actions: [write]
`

func (g *channelRig) say(body string) {
	g.t.Helper()
	if code := g.post("/channels/support.chat", map[string]string{"X-Echo-Secret": "s3cret"}, body); code != http.StatusOK {
		g.t.Fatalf("the message %s was answered %d", body, code)
	}
}

func TestChannelPlugin_AnActionIsApprovedFromTheChat(t *testing.T) {
	g := startChannelsWith(t, "mode: open", approveWrites)
	g.llm.setRules(writeRule("save the rule", "everywhere"))
	file := func() string { body, _ := written(g.home, "note.txt"); return body }

	g.say(`{"id":"1","from":"p","text":"save the rule"}`)
	waitFor(t, "the first buttons", func() bool { return g.platform.button(1) != "" })
	g.say(`{"id":"2","from":"p","text":"yes go ahead"}`)
	waitFor(t, "an answer to the words", func() bool { return g.platform.count("Echo:") == 1 })
	g.say(fmt.Sprintf(`{"id":"3","from":"p","choice":%q}`, g.platform.button(0)))
	waitFor(t, "the old button to be refused", func() bool { return g.platform.count("already closed") == 1 })
	if file() != "" {
		t.Fatal("the action ran without an approval")
	}

	g.say(`{"id":"4","from":"p","text":"save the rule"}`)
	waitFor(t, "the second buttons", func() bool { return g.platform.button(3) != "" })
	g.say(fmt.Sprintf(`{"id":"5","from":"p","choice":%q}`, g.platform.button(2)))
	waitFor(t, "the approved write", func() bool { return file() == "everywhere" })
	waitFor(t, "the end of the turn", func() bool { return g.platform.count("Done:") == 1 })
	if g.platform.count("Sorry") != 0 {
		t.Errorf("the person received %q", g.platform.all())
	}
}

func TestChannelPlugin_ATurnOfTheAppRunsBesideAnAskLeftOpen(t *testing.T) {
	g := startChannelsWith(t, "mode: linked", approveWrites)
	g.llm.setRules(writeRule("save the rule", "everywhere"), writeRule("save the plan", "paris"), writeRule("Run exactly that action now", "everywhere"))
	owner := call{key: g.key}
	file := func() string { body, _ := written(g.home, "note.txt"); return body }
	ask := func(id, text string) (int, map[string]any) {
		return g.do(owner, "POST", "/v1/channels/support.chat/turns", map[string]any{"user": "sam", "text": text, "client_message_id": id})
	}
	g.do(owner, "PUT", "/v1/channels/support.chat/links/33612", map[string]any{"user": "sam"})
	g.say(`{"id":"1","from":"33612","text":"save the rule"}`)
	waitFor(t, "the buttons", func() bool { return g.platform.button(1) != "" })
	if code, out := ask("r1", "list the shows"); code != http.StatusConflict {
		t.Fatalf("a turn waits for the person, and another was taken: %d %v", code, out)
	}

	// The turn that asked is gone, and its card stays.
	g.killBackground()
	g.crash()
	g.launch()
	g.waitOpen()
	if code, out := ask("r1", "list the shows"); code != http.StatusOK {
		t.Fatalf("nothing waits any more, and the turn is refused: %d %v", code, out)
	}
	waitFor(t, "the answer of the app's turn", func() bool { return g.platform.count("list the shows") == 1 })
	if file() != "" || g.platform.button(2) != "" {
		t.Fatalf("the app's turn answered for the person, or showed the card again: %q", g.platform.all())
	}

	// The app's turn asks something itself: one card at a time, and the first one comes back.
	if code, out := ask("r2", "save the plan"); code != http.StatusOK {
		t.Fatalf("the second turn: %d %v", code, out)
	}
	waitFor(t, "the card of the app's turn", func() bool { return g.platform.button(3) != "" })
	g.say(fmt.Sprintf(`{"id":"2","from":"33612","choice":%q}`, g.platform.button(2)))
	waitFor(t, "the write of the app's turn", func() bool { return file() == "paris" })
	waitFor(t, "the first card again", func() bool { return g.platform.button(5) != "" })
	g.say(fmt.Sprintf(`{"id":"3","from":"33612","choice":%q}`, g.platform.button(4)))
	waitFor(t, "the write approved late", func() bool { return file() == "everywhere" })
}

func TestChannelPlugin_ATurnInItsOwnConversation(t *testing.T) {
	g := startChannelsWith(t, "mode: linked", approveWrites)
	g.llm.setRules(writeRule("save the plan", "paris"))
	owner := call{key: g.key}
	ask := func(id, text, conversation string) (int, map[string]any) {
		return g.do(owner, "POST", "/v1/channels/support.chat/turns", map[string]any{"user": "sam", "text": text, "client_message_id": id, "conversation": conversation})
	}
	g.do(owner, "PUT", "/v1/channels/support.chat/links/33612", map[string]any{"user": "sam"})
	g.say(`{"id":"1","from":"33612","text":"my tour is in May"}`)
	waitFor(t, "the first answer", func() bool { return g.platform.count("Echo: my tour is in May") == 1 })
	if code, out := ask("r0", "check the mail", "other"); code != http.StatusUnprocessableEntity {
		t.Fatalf("an unknown conversation was taken: %d %v", code, out)
	}
	if code, out := ask("r1", "check the mail", "new"); code != http.StatusOK {
		t.Fatalf("the turn was refused: %d %v", code, out)
	}
	waitFor(t, "the answer of the app's turn", func() bool { return g.platform.count("Echo: check the mail") == 1 })
	_, list := g.do(call{key: g.key, user: "sam"}, "GET", "/v1/conversations", nil)
	if data, _ := list["data"].([]any); len(data) != 2 {
		t.Fatalf("sam has the conversations %v", list)
	}

	if code, out := ask("r2", "save the plan", "new"); code != http.StatusOK {
		t.Fatalf("the second turn: %d %v", code, out)
	}
	waitFor(t, "the card of the app's turn", func() bool { return g.platform.button(1) != "" })
	g.say(fmt.Sprintf(`{"id":"2","from":"33612","choice":%q}`, g.platform.button(0)))
	waitFor(t, "the approved write", func() bool { body, _ := written(g.home, "note.txt"); return body == "paris" })
	waitFor(t, "the end of the turn", func() bool { return g.platform.count("Done:") == 1 })
	g.say(`{"id":"3","from":"33612","text":"what did you do?"}`)
	waitFor(t, "an answer that knows of both", func() bool {
		return g.llm.sawTogether("Sent to the person by the app since their last message", "Echo: check the mail", "Done:", "what did you do?")
	})
	if g.platform.count("Sorry") != 0 {
		t.Errorf("the person received %q", g.platform.all())
	}
}

func TestChannelPlugin_MessagesSentTogetherAreOneTurn(t *testing.T) {
	g := startChannels(t, "mode: open}\n              batch: {idle: 1s, max: 10s")
	g.say(`{"id":"1","from":"p","text":"hello"}`)
	g.say(`{"id":"2","from":"p","text":"I am Sam"}`)
	g.say(`{"id":"3","from":"p","media":{"type":"file","ref":"plan","mime":"text/plain","name":"plan.txt","size":19}}`)
	g.say(`{"id":"4","from":"other","text":"alone"}`)
	waitFor(t, "both answers", func() bool { return g.platform.count("Echo:") == 2 })
	if g.platform.count("Echo: hello\nI am Sam") != 1 || !g.llm.saw("doors open at 19h45") {
		t.Errorf("the three messages were not read together: %q", g.platform.all())
	}
	g.say(`{"id":"5","from":"p","text":"and now?"}`)
	waitFor(t, "the next answer", func() bool { return g.platform.count("Echo: and now?") == 1 })
	if n := len(g.platform.all()); n != 3 {
		t.Errorf("%d answers for 3 turns: %q", n, g.platform.all())
	}
}

func TestChannelPlugin_StopGivesUpWhatWaits(t *testing.T) {
	g := startChannels(t, "mode: open}\n              batch: {idle: 2s, max: 10s")
	g.say(`{"id":"1","from":"p","text":"book the hotel"}`)
	time.Sleep(300 * time.Millisecond)
	g.say(`{"id":"2","from":"p","text":"/stop"}`)
	waitFor(t, "the stop", func() bool { return g.platform.count("Stopped.") == 1 })
	g.say(`{"id":"3","from":"p","text":"hello"}`)
	waitFor(t, "the next answer", func() bool { return g.platform.count("Echo: hello") == 1 })
	time.Sleep(2 * time.Second)
	if g.llm.saw("book the hotel") || len(g.platform.all()) != 2 {
		t.Errorf("the stopped message was still handled: %q", g.platform.all())
	}
}

func TestChannelPlugin_StopDoesNotWaitForTheTurn(t *testing.T) {
	g := startChannels(t, "mode: open")
	g.llm.setDelay(15 * time.Second)
	g.say(`{"id":"1","from":"p","text":"write a book"}`)
	waitFor(t, "the turn to start", func() bool { return g.llm.callCount() > 0 })
	began := time.Now()
	g.say(`{"id":"2","from":"p","text":"/stop"}`)
	waitFor(t, "the stop", func() bool { return g.platform.count("Stopped.") == 1 })
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the stop took %s", took)
	}
	g.llm.setDelay(0)
	g.say(`{"id":"3","from":"p","text":"hello"}`)
	waitFor(t, "the next answer", func() bool { return g.platform.count("Echo: hello") == 1 })
	if g.platform.count("Sorry") != 0 || g.platform.count("write a book") != 0 {
		t.Errorf("the person received %q", g.platform.all())
	}
}

func TestChannelPlugin_AMessageSurvivesACrashAndIsAnsweredOnce(t *testing.T) {
	g := startChannels(t, "mode: open")
	g.llm.setDelay(3 * time.Second)
	g.write("1", "phone-1", "before the cut")
	waitFor(t, "the turn to start", func() bool { return g.llm.callCount() > 0 })
	g.killBackground()
	g.crash()
	g.llm.setDelay(0)
	g.launch()
	g.waitOpen()
	g.write("2", "phone-1", "after the cut")
	waitForLong(t, "both answers", 100*time.Second, func() bool {
		return g.platform.count("after the cut") > 0 && len(g.platform.all()) >= 2
	})
	time.Sleep(2 * time.Second)
	if got := g.platform.all(); len(got) != 2 || !strings.Contains(got[0], "before the cut") || !strings.Contains(got[1], "after the cut") {
		t.Fatalf("each message once and in order, got %q", got)
	}
}

// killBackground kills the background service of this runtime alone, found by the home it runs in.
func (g *channelRig) killBackground() {
	g.t.Helper()
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range dirs {
		exe, _ := os.Readlink(filepath.Join(dir, "exe"))
		env, _ := os.ReadFile(filepath.Join(dir, "environ"))
		if filepath.Base(exe) != "tide-background" || !bytes.Contains(env, []byte("HOME="+g.home+"\x00")) {
			continue
		}
		if err := exec.Command("kill", "-9", filepath.Base(dir)).Run(); err != nil {
			g.t.Fatal(err)
		}
		return
	}
	g.t.Fatal("the background service of this runtime was not found")
}

func waitForLong(t *testing.T, what string, limit time.Duration, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// decider is the app's own server: it checks the signature of each call and answers what the test says.
type decider struct {
	mu    sync.Mutex
	calls []map[string]any
	bad   int
	files []string
	srv   *httptest.Server
}

func newDecider(t *testing.T, answer func(ask map[string]any, text string) map[string]any) *decider {
	d := &decider{}
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		m := hmac.New(sha256.New, []byte("resolver-secret"))
		_, _ = fmt.Fprintf(m, "%s.%s.%s", r.Header.Get("Webhook-Id"), r.Header.Get("Webhook-Timestamp"), body)
		var ask map[string]any
		_ = json.Unmarshal(body, &ask)
		message, _ := ask["message"].(map[string]any)
		text, _ := message["text"].(string)
		var file string
		for _, a := range asList(message["attachments"]) {
			if u, _ := a["url"].(string); u != "" {
				if res, err := http.Get(u); err == nil {
					raw, _ := io.ReadAll(res.Body)
					_ = res.Body.Close()
					forged, err := http.Get(strings.Replace(u, "ref=", "ref=x", 1))
					if err == nil {
						_ = forged.Body.Close()
						file = fmt.Sprintf("%s|%d", raw, forged.StatusCode)
					}
				}
			}
		}
		d.mu.Lock()
		d.calls = append(d.calls, ask)
		if r.Header.Get("Webhook-Signature") != "v1,"+base64.StdEncoding.EncodeToString(m.Sum(nil)) {
			d.bad++
		}
		if file != "" {
			d.files = append(d.files, file)
		}
		d.mu.Unlock()
		out := answer(ask, text)
		if out == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(d.srv.Close)
	return d
}

func (d *decider) seen() (calls []map[string]any, bad int, files []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]map[string]any(nil), d.calls...), d.bad, append([]string(nil), d.files...)
}

func TestChannelPlugin_TheAppsServerDecides(t *testing.T) {
	var g *channelRig
	var mu sync.Mutex
	down, user, token := true, "artist-1", ""
	d := newDecider(t, func(_ map[string]any, text string) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.Contains(text, "nobody"):
			return map[string]any{"action": "ignore"}
		case strings.Contains(text, "price"):
			return map[string]any{"action": "reply", "replies": []string{"See our website"}}
		case strings.Contains(text, "outage") && down:
			down = false
			return nil
		}
		return map[string]any{"action": "run", "user": user, "token": token, "context": map[string]any{"today": "a snowy tuesday"}, "append": "(filed with the show)"}
	})
	g = startChannels(t, fmt.Sprintf("mode: resolver, resolver: {url: %q, secret: resolver-secret}", d.srv.URL))

	g.say(`{"id":"1","from":"p","text":"nobody"}`)
	g.say(`{"id":"2","from":"p","text":"what price"}`)
	waitFor(t, "the reply of the app", func() bool { return g.platform.count("See our website") == 1 })
	if g.llm.callCount() != 0 || len(g.platform.all()) != 1 {
		t.Fatalf("the model was called, or a message to ignore was answered: %q", g.platform.all())
	}

	g.say(`{"id":"3","from":"p","text":"after the outage"}`)
	waitFor(t, "the answer once the server is back", func() bool { return g.platform.count("after the outage") == 1 })
	if !g.llm.saw("(filed with the show)") || !g.llm.saw("a snowy tuesday") {
		t.Errorf("the agent did not get what the app added")
	}
	g.say(`{"id":"4","from":"p","media":{"type":"file","ref":"plan","mime":"text/plain","name":"plan.txt","size":19}}`)
	waitFor(t, "the answer to the document", func() bool { return len(g.platform.all()) == 3 })

	conversations := func(who string) int {
		_, out := g.do(call{key: g.key, user: who}, "GET", "/v1/conversations", nil)
		return len(asList(out["data"]))
	}
	if n := conversations("artist-1"); n != 1 {
		t.Errorf("artist-1 has %d conversations", n)
	}

	// The same phone now belongs to someone else, whose token the app gives.
	_, minted := g.do(call{key: g.key}, "POST", "/v1/users/artist-2/token", map[string]any{})
	mu.Lock()
	user = "artist-2"
	token, _ = minted["token"].(string)
	missing := token == ""
	mu.Unlock()
	if missing {
		t.Fatalf("no token: %v", minted)
	}
	g.say(`{"id":"5","from":"p","text":"who am I"}`)
	waitFor(t, "the answer to the second user", func() bool { return g.platform.count("who am I") == 1 })
	if a, b := conversations("artist-1"), conversations("artist-2"); a != 1 || b != 1 {
		t.Errorf("artist-1 has %d conversations and artist-2 has %d", a, b)
	}

	calls, bad, files := d.seen()
	if bad != 0 {
		t.Errorf("%d calls of %d were not signed", bad, len(calls))
	}
	if len(files) != 1 || files[0] != "doors open at 19h45|404" {
		t.Errorf("the app read %q; a forged address must answer 404", files)
	}
	if calls[2]["id"] != calls[3]["id"] {
		t.Errorf("one message was asked about under two ids: %v, %v", calls[2]["id"], calls[3]["id"])
	}
}
