//go:build e2e

package e2e

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConversation_AnswerFollowUpAndStream(t *testing.T) {
	rt := startRuntime(t)
	rt.install("shop", "", "")
	c := call{key: rt.key("shop"), user: "u1"}

	code, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "shop", "message": "Do you have rice?", "wait": 20})
	if code != http.StatusCreated || str(conv["status"]) != "completed" {
		t.Fatalf("create: %d %v", code, conv)
	}
	if replies := asList(conv["replies"]); len(replies) != 1 || str(replies[0]["content"]) != "Echo: Do you have rice?" {
		t.Fatalf("the answer comes back in replies: %v", conv["replies"])
	}
	id := str(conv["id"])
	_, next := rt.do(c, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": "I take two", "wait": 20})
	if replies := asList(next["replies"]); len(replies) != 1 || str(replies[0]["content"]) != "Echo: I take two" {
		t.Fatalf("follow-up: %v", next)
	}
	if msgs := rt.messages(c, id); len(msgs) != 4 {
		t.Fatalf("the conversation keeps its 4 messages, got %v", msgs)
	}

	req, _ := http.NewRequest("POST", rt.url+"/v1/conversations", strings.NewReader(`{"agent":"shop","message":"stream it","stream":true}`))
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Runtime-User", "u1")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var kinds []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if k, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
			kinds = append(kinds, k)
			if k == "turn.ended" {
				break
			}
		}
	}
	got := strings.Join(kinds, ",")
	if !strings.HasPrefix(got, "conversation,") || !strings.Contains(got, "message") || !strings.HasSuffix(got, "turn.ended") {
		t.Fatalf("the stream opens with the conversation and ends with the turn: %s", got)
	}
}

func TestAccess_KeysUsersAndIsolation(t *testing.T) {
	rt := startRuntime(t)
	rt.install("shop", "", "")
	rt.install("other", "", "")
	k := rt.key("shop")
	u1 := call{key: k, user: "u1"}

	_, conv := rt.do(u1, "POST", "/v1/conversations", map[string]any{"agent": "shop", "message": "hello", "wait": 20})
	id := str(conv["id"])
	if code, _ := rt.do(call{key: k, user: "u2"}, "GET", "/v1/conversations/"+id+"/messages", nil); code != http.StatusNotFound {
		t.Errorf("another user reads the conversation: %d", code)
	}
	if code, _ := rt.do(call{key: "sk_wrong"}, "GET", "/v1/agents", nil); code != http.StatusUnauthorized {
		t.Errorf("a wrong key is accepted: %d", code)
	}
	if code, _ := rt.do(call{key: k, headers: map[string]string{"Origin": "https://evil.example"}}, "GET", "/v1/agents", nil); code != http.StatusForbidden && code != http.StatusUnauthorized {
		t.Errorf("a secret key is accepted from a browser: %d", code)
	}
	if code, _ := rt.do(call{key: rt.key("other"), user: "u1"}, "POST", "/v1/conversations", map[string]any{"agent": "shop", "message": "hi"}); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Errorf("a key reaches an agent it was not made for: %d", code)
	}

	admin := call{key: k}
	if code, u := rt.do(admin, "PUT", "/v1/users/ada", map[string]any{"email": "ada@example.com", "claims": map[string]any{"tier": "gold"}}); code >= 300 || str(u["email"]) != "ada@example.com" {
		t.Fatalf("create user: %d %v", code, u)
	}
	if _, u := rt.do(admin, "GET", "/v1/users/ada", nil); str(u["claims"].(map[string]any)["tier"]) != "gold" {
		t.Errorf("claims are kept: %v", u)
	}
	rt.do(admin, "PUT", "/v1/users/ada", map[string]any{"disabled": true})
	if code, _ := rt.do(call{key: k, user: "ada"}, "POST", "/v1/conversations", map[string]any{"agent": "shop", "message": "hi"}); code < 400 {
		t.Errorf("a disabled user still talks: %d", code)
	}
	rt.do(admin, "DELETE", "/v1/users/ada", nil)
	if code, _ := rt.do(admin, "GET", "/v1/users/ada", nil); code != http.StatusNotFound {
		t.Errorf("a deleted user is still there: %d", code)
	}

	if code, _ := rt.do(u1, "DELETE", "/v1/conversations/"+id, nil); code >= 300 {
		t.Fatalf("delete conversation: %d", code)
	}
	if code, _ := rt.do(u1, "GET", "/v1/conversations/"+id, nil); code != http.StatusNotFound {
		t.Errorf("a deleted conversation is still there: %d", code)
	}

	first := call{key: k, user: "u1", headers: map[string]string{"Idempotency-Key": "order-7"}}
	_, a := rt.do(first, "POST", "/v1/conversations", map[string]any{"agent": "shop", "message": "once"})
	_, b := rt.do(first, "POST", "/v1/conversations", map[string]any{"agent": "shop", "message": "once"})
	if str(a["id"]) == "" || str(a["id"]) != str(b["id"]) {
		t.Errorf("the same Idempotency-Key makes one conversation: %v %v", a["id"], b["id"])
	}
}

func TestModelKey_TheOwnersKeyServesEveryUser(t *testing.T) {
	rt := startRuntime(t)
	agents := strings.Replace(rt.agent("main", "worker", ""), "api_key: k", `api_key: "{{secret.MODEL_KEY}}"`, 1)
	rt.install("shop", agents, "")
	rt.run("tide", "secret", "set", "shop", "MODEL_KEY", "sk-owner")

	c := call{key: rt.key("shop"), user: "customer-1"}
	_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "shop", "message": "hello", "wait": 20})
	if str(conv["status"]) != "completed" {
		t.Fatalf("a customer reaches the model with the owner's key: %v", conv)
	}
	auth := rt.llm.seenAuth()
	if len(auth) == 0 || auth[len(auth)-1] != "Bearer sk-owner" {
		t.Fatalf("the model is called with the owner's key, got %v", auth)
	}
}

func TestApprovals_ApproveRunsDenyExplains(t *testing.T) {
	rt := startRuntime(t)
	rt.llm.setRules(rule{When: "write", Tool: "write", Args: func(string) map[string]any {
		return map[string]any{"path": "note.txt", "content": "from the agent"}
	}})
	rt.install("notes", "", `tools:
  modules:
    filesystem: {}
  capabilities:
    default_policy: block
    approve:
      - module: filesystem
        actions: [write]
`)
	k := rt.key("notes")

	ask := func(user string) (call, string, map[string]any) {
		c := call{key: k, user: user}
		_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "notes", "message": "please write it", "wait": 20})
		pending := asList(conv["pending_approvals"])
		if str(conv["status"]) != "waiting_approval" || len(pending) != 1 {
			t.Fatalf("the write waits for a decision: %v", conv)
		}
		return c, str(conv["id"]), pending[0]
	}

	c, id, ap := ask("u1")
	if str(ap["action"]) != "filesystem.write" || ap["params"].(map[string]any)["path"] != "note.txt" {
		t.Fatalf("the approval names the action and its parameters: %v", ap)
	}
	if code, _ := rt.do(call{key: k, user: "u2"}, "POST", "/v1/conversations/"+id+"/approvals/"+str(ap["id"]), map[string]any{"decision": "approve"}); code != http.StatusNotFound {
		t.Errorf("another user decides: %d", code)
	}
	rt.do(c, "POST", "/v1/conversations/"+id+"/approvals/"+str(ap["id"]), map[string]any{"decision": "approve"})
	waitFor(t, "the approved write to finish", func() bool { return strings.HasPrefix(lastContent(rt.messages(c, id)), "Done:") })
	var written []byte
	_ = filepath.WalkDir(rt.home, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "note.txt" {
			written, _ = os.ReadFile(p)
		}
		return nil
	})
	if string(written) != "from the agent" {
		t.Errorf("the approved write happened: %q", written)
	}

	c, id, ap = ask("u3")
	rt.do(c, "POST", "/v1/conversations/"+id+"/approvals/"+str(ap["id"]), map[string]any{"decision": "deny", "reason": "not today"})
	waitFor(t, "the denial to reach the agent", func() bool {
		last := lastContent(rt.messages(c, id))
		return strings.Contains(last, "declined") && strings.Contains(last, "not today")
	})
}

func TestClientTools_TheInterfaceRunsThemAndAnswers(t *testing.T) {
	rt := startRuntime(t)
	rt.llm.setRules(rule{When: "cart", Tool: "open_cart", Args: func(string) map[string]any { return map[string]any{"item": "rice"} }})
	rt.install("shop", "", `ui:
  client_tools:
    - name: open_cart
      description: Open the cart.
      parameters:
        type: object
        properties:
          item: {type: string}
`)
	c := call{key: rt.key("shop"), user: "u1"}
	_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "shop", "message": "open my cart", "wait": 20})
	pending := asList(conv["pending_approvals"])
	if len(pending) != 1 || str(pending[0]["kind"]) != "client_tool" || str(pending[0]["action"]) != "open_cart" || pending[0]["params"].(map[string]any)["item"] != "rice" {
		t.Fatalf("the interface is told which tool to run and with what: %v", conv)
	}
	id := str(conv["id"])
	rt.do(c, "POST", "/v1/conversations/"+id+"/approvals/"+str(pending[0]["id"]), map[string]any{"decision": "approve", "reason": "cart opened"})
	waitFor(t, "the interface's answer to reach the agent", func() bool { return lastContent(rt.messages(c, id)) == "Done: cart opened" })
}

func TestSubAgents_ARunIsAConversation(t *testing.T) {
	rt := startRuntime(t)
	rt.llm.setRules(rule{When: "delegate", Tool: "agent", Args: func(string) map[string]any {
		return map[string]any{"agent": "helper", "task": "Say hi", "wait": true}
	}})
	agents := rt.agent("main", "coordinator", "    delegate_to: [helper]\n") + rt.agent("helper", "worker", "")
	rt.install("boss", agents, "tools:\n  modules:\n    agent_spawn: {}\n  capabilities:\n    grant:\n      - module: agent_spawn\n")
	c := call{key: rt.key("boss"), user: "u1"}

	_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "boss", "message": "delegate it", "wait": 30})
	if r := asList(conv["replies"]); len(r) == 0 || !strings.Contains(str(r[len(r)-1]["content"]), "Echo: Say hi") {
		t.Fatalf("the coordinator gets the helper's result: %v", conv)
	}
	_, runs := rt.do(c, "GET", "/v1/conversations/"+str(conv["id"])+"/agents", nil)
	list := asList(runs["data"])
	if len(list) != 1 || str(list[0]["agent"]) != "helper" || str(list[0]["status"]) != "completed" {
		t.Fatalf("the run is listed: %v", runs)
	}
	if msgs := rt.messages(c, str(list[0]["conversation"])); lastContent(msgs) != "Echo: Say hi" {
		t.Errorf("the run's conversation can be opened: %v", msgs)
	}
	if code, _ := rt.do(call{key: c.key, user: "u2"}, "GET", "/v1/conversations/"+str(list[0]["conversation"])+"/messages", nil); code != http.StatusNotFound {
		t.Errorf("another user opens the run: %d", code)
	}
}

func TestAgentMessaging_DelegateAnswerAndStopLoops(t *testing.T) {
	rt := startRuntime(t)
	rt.llm.setRules(
		rule{When: "delegated this task", Tool: "reply", Args: func(last string) map[string]any {
			id := ""
			if m := messageIDRe.FindStringSubmatch(last); m != nil {
				id = m[1]
			}
			return map[string]any{"message_id": id, "answer": "3 bags reserved"}
		}},
		rule{When: "order rice", Tool: "ask_agent", Args: func(string) map[string]any {
			return map[string]any{"app_id": "stock", "question": "Reserve 3 bags", "new_session": true}
		}},
	)
	grant := "tools:\n  capabilities:\n    grant:\n      - module: context_builder\n        tools: [ask_agent, reply]\n"
	rt.install("shop", "", grant)
	rt.install("stock", "", grant)
	c := call{key: rt.key("shop", "stock"), user: "u1"}

	_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "shop", "message": "order rice", "wait": 20})
	id := str(conv["id"])
	var from map[string]any
	defer func() {
		if t.Failed() {
			_, all := rt.do(c, "GET", "/v1/conversations", nil)
			for _, cv := range asList(all["data"]) {
				t.Logf("%s %s: %v", str(cv["agent"]), str(cv["id"]), rt.messages(c, str(cv["id"])))
			}
		}
	}()
	waitFor(t, "the stock agent's answer", func() bool {
		for _, m := range rt.messages(c, id) {
			if f, ok := m["from"].(map[string]any); ok && strings.Contains(str(m["content"]), "3 bags reserved") {
				from = f
				return true
			}
		}
		return false
	})
	if str(from["agent"]) != "stock" || str(from["kind"]) != "agent_reply" || str(from["conversation"]) == "" || str(from["conversation"]) == id {
		t.Fatalf("the answer says which agent and conversation it came from: %v", from)
	}

	b, _ := json.Marshal(from)
	if strings.Contains(string(b), "session_url") {
		t.Errorf("no link to a web client: %s", b)
	}
}

func TestLongConversation_WithoutAGatewayKeepsAnswering(t *testing.T) {
	rt := startRuntime(t)
	rt.llm.setWindow(200000)
	rt.install("chat", "", "")
	c := call{key: rt.key("chat"), user: "u1"}

	_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "chat", "message": "start", "wait": 20})
	id := str(conv["id"])
	for i := 0; i < 8; i++ {
		long := fmt.Sprintf("part %d: %s", i, strings.Repeat("lorem ipsum dolor sit amet ", 1500))
		code, next := rt.do(c, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": long, "wait": 30})
		if code >= 300 || str(next["status"]) != "completed" || len(asList(next["replies"])) == 0 {
			refused, sizes := rt.llm.stats()
			t.Fatalf("message %d: the conversation stops answering once it outgrows the model (%d refused, sizes %v): %d %v", i, refused, sizes, code, next)
		}
	}
	refused, sizes := rt.llm.stats()
	if refused > 1 {
		t.Errorf("once the model has said its window, no request goes over it again: %d refusals, sizes %v", refused, sizes)
	}
}

func TestBackgroundSummary_OnlyWhenCompactionIsNear(t *testing.T) {
	rt := startRuntime(t)
	withWindow := func(tokens int) string {
		return strings.Replace(rt.agent("main", "worker", ""), "model: mock,", fmt.Sprintf("model: mock, context: {max_tokens: %d},", tokens), 1)
	}
	talk := func(app string, msgs int, size int) {
		c := call{key: rt.key(app), user: "u1"}
		_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": app, "message": "hello", "wait": 20})
		for i := 0; i < msgs; i++ {
			rt.do(c, "POST", "/v1/conversations/"+str(conv["id"])+"/messages", map[string]any{"content": strings.Repeat("word ", size), "wait": 20})
		}
		time.Sleep(time.Second)
	}

	rt.install("short", withWindow(200000), "")
	talk("short", 8, 20)
	if n := rt.llm.summaryCount(); n != 0 {
		t.Errorf("a short conversation far from its window prepares no summary, got %d summary calls", n)
	}

	rt.install("long", withWindow(16000), "")
	talk("long", 8, 1500)
	if n := rt.llm.summaryCount(); n == 0 {
		t.Errorf("a conversation close to its window prepares its summary")
	}
}

func TestLimits_AProductsOwnTrafficIsNotCapped(t *testing.T) {
	rt := startRuntime(t)
	rt.install("chat", "", "")
	c := call{key: rt.key("chat"), user: "busy-customer"}

	_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "chat", "message": "hello", "wait": 20})
	for i := 0; i < 40; i++ {
		code, next := rt.do(c, "POST", "/v1/conversations/"+str(conv["id"])+"/messages", map[string]any{"content": fmt.Sprintf("message %d", i), "wait": 20})
		if code >= 300 {
			t.Fatalf("message %d of one customer, sent by the product's server, was refused: %d %v", i, code, next)
		}
	}
	for i := 0; i < 700; i++ {
		if code, out := rt.do(call{key: c.key}, "GET", "/v1/agents", nil); code != 200 {
			t.Fatalf("request %d of the product's key was refused: %d %v", i, code, out)
		}
	}
}
