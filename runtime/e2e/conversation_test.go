//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCancel_StopsTheTurnAndTheConversationGoesOn(t *testing.T) {
	rt := startRuntime(t)
	rt.install("chat", "", "")
	c := call{key: rt.key("chat"), user: "ana"}

	rt.llm.setDelay(30 * time.Second)
	code, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "chat", "message": "a slow question"})
	if code >= 300 {
		t.Fatalf("create: %d %v", code, conv)
	}
	id := str(conv["id"])
	waitFor(t, "the model to be asked", func() bool { return rt.llm.callCount() > 0 })
	if _, got := rt.do(c, "GET", "/v1/conversations/"+id, nil); str(got["status"]) != "running" {
		t.Fatalf("status during the turn = %q, want running", str(got["status"]))
	}

	start := time.Now()
	if code, out := rt.do(c, "POST", "/v1/conversations/"+id+"/cancel", nil); code != 200 {
		t.Fatalf("cancel: %d %v", code, out)
	}
	waitFor(t, "the turn to stop", func() bool {
		_, got := rt.do(c, "GET", "/v1/conversations/"+id, nil)
		return str(got["status"]) == "idle"
	})
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the turn stopped %s after cancel, long after it was asked to", took)
	}
	for _, m := range rt.messages(c, id) {
		if strings.Contains(str(m["content"]), "Echo: a slow question") {
			t.Fatalf("the cancelled turn still answered: %v", m)
		}
	}

	rt.llm.setDelay(0)
	code, next := rt.do(c, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": "and now?", "wait": 20})
	if code >= 300 || !strings.Contains(str(next["reply"])+lastContent(rt.messages(c, id)), "and now?") {
		t.Fatalf("after cancel the conversation does not answer: %d %v", code, next)
	}
}

func TestMidTurnMessage_TheRunningTurnReadsIt(t *testing.T) {
	rt := startRuntime(t)
	rt.install("chat", "", "")
	c := call{key: rt.key("chat"), user: "ana"}

	rt.llm.setDelay(2 * time.Second)
	code, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "chat", "message": "first question"})
	if code >= 300 {
		t.Fatalf("create: %d %v", code, conv)
	}
	id := str(conv["id"])
	waitFor(t, "the model to be asked", func() bool { return rt.llm.callCount() > 0 })

	if code, out := rt.do(c, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": "also check the delivery date"}); code >= 300 {
		t.Fatalf("message during the turn: %d %v", code, out)
	}
	waitFor(t, "the model to read the message sent during the turn", func() bool { return rt.llm.saw("also check the delivery date") })
	waitFor(t, "the conversation to settle", func() bool {
		_, got := rt.do(c, "GET", "/v1/conversations/"+id, nil)
		return str(got["status"]) == "idle"
	})
}

func TestFiles_AnUploadedFileReachesTheAgent(t *testing.T) {
	rt := startRuntime(t)
	rt.install("chat", "", "")
	c := call{key: rt.key("chat"), user: "ana"}

	file := rt.upload(c, "order.txt", "text/plain", []byte("Order 7731: two boxes of green tea"))
	if str(file["hash"]) == "" {
		t.Fatalf("upload returned no hash: %v", file)
	}
	code, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{
		"agent": "chat", "message": "what is in my order?", "wait": 20,
		"attachments": []any{file},
	})
	if code >= 300 {
		t.Fatalf("create with a file: %d %v", code, conv)
	}
	if !rt.llm.saw("Order 7731: two boxes of green tea") {
		t.Fatalf("the model never read the uploaded file (it saw its name: %v)", rt.llm.saw("order.txt"))
	}

	other := call{key: c.key, user: "bob"}
	code, _ = rt.do(other, "GET", "/v1/conversations/"+str(conv["id"])+"/files", nil)
	if code != 404 && code != 403 {
		t.Fatalf("another user listed this conversation's files: %d", code)
	}
}

func TestConversations_ListedPerUserAndDeleted(t *testing.T) {
	rt := startRuntime(t)
	rt.install("chat", "", "")
	key := rt.key("chat")
	ana, bob := call{key: key, user: "ana"}, call{key: key, user: "bob"}

	var ids []string
	for _, m := range []string{"one", "two"} {
		_, conv := rt.do(ana, "POST", "/v1/conversations", map[string]any{"agent": "chat", "message": m, "wait": 20})
		ids = append(ids, str(conv["id"]))
	}
	rt.do(bob, "POST", "/v1/conversations", map[string]any{"agent": "chat", "message": "bob's", "wait": 20})

	listed := func(c call) map[string]bool {
		_, out := rt.do(c, "GET", "/v1/conversations", nil)
		seen := map[string]bool{}
		for _, conv := range asList(out["data"]) {
			seen[str(conv["id"])] = true
		}
		return seen
	}
	if got := listed(ana); len(got) != 2 || !got[ids[0]] || !got[ids[1]] {
		t.Fatalf("ana's list: %v, want her two conversations", got)
	}
	if got := listed(bob); got[ids[0]] || got[ids[1]] {
		t.Fatalf("bob's list holds ana's conversations: %v", got)
	}

	if code, _ := rt.do(bob, "DELETE", "/v1/conversations/"+ids[0], nil); code < 400 {
		t.Fatalf("bob deleted ana's conversation: %d", code)
	}
	if code, out := rt.do(ana, "DELETE", "/v1/conversations/"+ids[0], nil); code >= 300 {
		t.Fatalf("delete: %d %v", code, out)
	}
	if code, _ := rt.do(ana, "GET", "/v1/conversations/"+ids[0], nil); code != 404 {
		t.Fatalf("a deleted conversation still answers: %d", code)
	}
	if got := listed(ana); got[ids[0]] || !got[ids[1]] {
		t.Fatalf("after delete ana's list is %v", got)
	}
}

// upload sends a file to /v1/files and returns the attachment it describes.
func (rt *runtime) upload(c call, name, mime string, data []byte) map[string]any {
	rt.t.Helper()
	req, _ := http.NewRequest("POST", rt.url+"/v1/files?name="+name, bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", mime)
	if c.user != "" {
		req.Header.Set("Runtime-User", c.user)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		rt.t.Fatalf("upload: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode != http.StatusCreated {
		rt.t.Fatalf("upload: %d %s", resp.StatusCode, raw)
	}
	return out
}

func TestPlans_AUserIsStoppedAtTheirLimitAndAPlanLiftsIt(t *testing.T) {
	rt := startRuntime(t)
	owner := call{headers: map[string]string{"X-User-ID": "owner-1"}}
	dir := filepath.Join(rt.home, "account", "chat")
	manifest := "schema_version: 1\napp: {app_id: chat, name: chat, version: \"0.1.0\"}\nruntime: {mode: conversation}\nagents:\n" + rt.agent("main", "worker", "")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := rt.do(owner, "POST", "/api/apps/install", map[string]any{"source": dir}); code >= 300 {
		t.Fatalf("install as the account: %d %v", code, out)
	}

	code, project := rt.do(owner, "POST", "/api/published-projects", map[string]any{"name": "shop"})
	if code >= 300 {
		t.Fatalf("create project: %d %v", code, project)
	}
	pid := str(project["id"])
	if code, out := rt.do(owner, "PATCH", "/api/published-projects/"+pid, map[string]any{"enabled": true, "agents": []string{"chat"}}); code >= 300 {
		t.Fatalf("enable project: %d %v", code, out)
	}
	_, made := rt.do(owner, "POST", "/api/published-projects/"+pid+"/keys", map[string]any{"kind": "sk"})
	key := str(made["key"])
	if key == "" {
		t.Fatalf("no key: %v", made)
	}
	for _, plan := range []struct {
		key  string
		body map[string]any
	}{
		{"free", map[string]any{"name": "Free", "limits": []any{map[string]any{"counter": "messages", "amount": 2, "period": "day"}}}},
		{"premium", map[string]any{"name": "Premium"}},
	} {
		if code, out := rt.do(owner, "PUT", "/api/published-projects/"+pid+"/plans/"+plan.key, plan.body); code >= 300 {
			t.Fatalf("plan %s: %d %v", plan.key, code, out)
		}
	}

	ana := call{key: key, user: "ana"}
	_, conv := rt.do(ana, "POST", "/v1/conversations", map[string]any{"agent": "chat", "message": "one", "wait": 20})
	id := str(conv["id"])
	if code, out := rt.do(ana, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": "two", "wait": 20}); code >= 300 {
		t.Fatalf("second message, within the plan: %d %v", code, out)
	}
	calls := rt.llm.callCount()
	code, refused := rt.do(ana, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": "three", "wait": 20})
	if code != 429 {
		t.Fatalf("third message over a 2-a-day plan: %d %v, want 429", code, refused)
	}
	if rt.llm.callCount() != calls {
		t.Fatal("the agent ran for a message over the limit")
	}
	problem, _ := refused["error"].(map[string]any)
	quota, _ := problem["quota"].(map[string]any)
	if str(quota["counter"]) != "messages" || str(quota["resets_at"]) == "" {
		t.Fatalf("the refusal does not say which limit and when it resets: %v", refused)
	}

	_, usage := rt.do(call{key: key}, "GET", "/v1/users/ana/usage", nil)
	found := false
	for _, u := range asList(usage["usage"]) {
		if str(u["counter"]) == "messages" && str(u["period"]) == "day" {
			found = true
			if used, _ := u["used"].(float64); used != 2 {
				t.Fatalf("usage says %v messages today, want 2: %v", u["used"], u)
			}
		}
	}
	if !found || str(usage["plan"]) != "free" {
		t.Fatalf("usage: %v", usage)
	}

	if code, out := rt.do(call{key: key}, "PUT", "/v1/users/ana/plan", map[string]any{"plan": "premium"}); code >= 300 {
		t.Fatalf("move to premium: %d %v", code, out)
	}
	if code, out := rt.do(ana, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": "three again", "wait": 20}); code >= 300 {
		t.Fatalf("on premium the message is still refused: %d %v", code, out)
	}
}

func TestPlans_AProjectKeyManagesItsOwnPlans(t *testing.T) {
	rt := startRuntime(t)
	rt.install("chat", "", "")
	key := rt.key("chat")
	server := call{key: key}

	if code, out := rt.do(server, "PUT", "/v1/plans/free", map[string]any{"name": "Free", "limits": []any{map[string]any{"counter": "messages", "amount": 1, "period": "day"}}}); code != 200 || out["is_default"] != true {
		t.Fatalf("the first plan: %d %v, want saved as the default", code, out)
	}
	if code, out := rt.do(server, "PUT", "/v1/plans/pro", map[string]any{"name": "Pro"}); code != 200 {
		t.Fatalf("a second plan: %d %v", code, out)
	}
	_, list := rt.do(server, "GET", "/v1/plans", nil)
	if got := asList(list["data"]); len(got) != 2 {
		t.Fatalf("plans listed: %v, want free and pro", list)
	}
	if code, _ := rt.do(server, "PUT", "/v1/plans/Bad Key", map[string]any{"name": "x"}); code < 400 || code >= 500 {
		t.Fatalf("an invalid plan key was accepted: %d", code)
	}
	if code, out := rt.do(server, "DELETE", "/v1/plans/free", nil); code != 409 {
		t.Fatalf("deleting the default plan: %d %v, want 409", code, out)
	}

	ana := call{key: key, user: "ana"}
	_, conv := rt.do(ana, "POST", "/v1/conversations", map[string]any{"agent": "chat", "message": "one", "wait": 20})
	if code, _ := rt.do(ana, "POST", "/v1/conversations/"+str(conv["id"])+"/messages", map[string]any{"content": "two", "wait": 20}); code != 429 {
		t.Fatalf("second message on a 1-a-day plan: %d, want 429", code)
	}
	rt.do(server, "PUT", "/v1/users/ana/plan", map[string]any{"plan": "pro"})
	if code, out := rt.do(ana, "POST", "/v1/conversations/"+str(conv["id"])+"/messages", map[string]any{"content": "two again", "wait": 20}); code >= 300 {
		t.Fatalf("on pro the message is refused: %d %v", code, out)
	}
	if code, _ := rt.do(server, "DELETE", "/v1/plans/pro", nil); code != 204 {
		t.Fatalf("delete a plan: %d", code)
	}
}

// The sentinels are words no log line can hold by chance: "4417" was once found in daemon.log inside a request's
// duration (1.444177ms), which read as a message left on disk.
func TestUsers_DeletingAUserErasesTheirConversations(t *testing.T) {
	rt := startRuntime(t)
	rt.install("chat", "", "")
	key := rt.key("chat")
	ana, bob := call{key: key, user: "ana"}, call{key: key, user: "bob"}
	for _, m := range []string{"my locker code is lockzq4417", "my locker code is still lockzq4417"} {
		if code, out := rt.do(ana, "POST", "/v1/conversations", map[string]any{"agent": "chat", "message": m, "wait": 20}); code >= 300 {
			t.Fatalf("ana's conversation: %d %v", code, out)
		}
	}
	rt.do(bob, "POST", "/v1/conversations", map[string]any{"agent": "chat", "message": "bob keeps lockzq9020", "wait": 20})

	sessions := filepath.Join(rt.home, ".tide")
	if len(filesHolding(t, sessions, "lockzq4417")) == 0 {
		t.Fatal("ana's messages are not on disk before the delete: the check below would prove nothing")
	}
	if code, out := rt.do(call{key: key}, "DELETE", "/v1/users/ana", nil); code != 200 {
		t.Fatalf("delete ana: %d %v", code, out)
	}
	if left := filesHolding(t, sessions, "lockzq4417"); len(left) > 0 {
		t.Fatalf("ana is deleted but her messages are still on disk: %v", left)
	}
	if len(filesHolding(t, sessions, "lockzq9020")) == 0 {
		t.Fatal("deleting ana erased bob's conversation")
	}

	rt.stop()
	rt.launch()
	if left := filesHolding(t, sessions, "lockzq4417"); len(left) > 0 {
		t.Fatalf("ana's messages came back after a restart: %v", left)
	}
	if _, out := rt.do(ana, "GET", "/v1/conversations", nil); len(asList(out["data"])) != 0 {
		t.Fatalf("a new user with ana's id sees conversations: %v", out["data"])
	}
}

func filesHolding(t *testing.T, root, text string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(root, func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return nil
		}
		if b, err := os.ReadFile(path); err == nil && strings.Contains(string(b), text) {
			out = append(out, path)
		}
		return nil
	})
	return out
}
