//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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
	rt := startRuntimeWith(t, "features:\n  channel_plugins: true\nbackground:\n  manage: true\n  ops_url: "+hooks+"\n")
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
	body, _ := json.Marshal(map[string]string{"user_id": user})
	req, _ := http.NewRequest(http.MethodPost, g.hooks+"/ops/channels/support.chat/link-codes", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+channelOpsToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatal(err)
	}
	defer res.Body.Close()
	var out struct{ Code string }
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil || out.Code == "" {
		g.t.Fatalf("no code: %d %v", res.StatusCode, err)
	}
	return out.Code
}

func TestChannelPlugin_ALinkedPersonTalksToTheirOwnAgent(t *testing.T) {
	g := startChannels(t, "mode: linked, unknown_text: who are you, linked_text: welcome")
	if code := g.post("/ops/channels/support.chat/link-codes", nil, `{"user_id":"u1"}`); code != http.StatusUnauthorized {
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
