//go:build e2e

package e2e

import (
	"bufio"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCrash_HistoryAndAPendingApprovalSurvive(t *testing.T) {
	rt := startRuntime(t)
	rt.llm.setRules(rule{When: "write", Tool: "write", Args: func(string) map[string]any {
		return map[string]any{"path": "note.txt", "content": "after the crash"}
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
	done := call{key: k, user: "u2"}
	_, answered := rt.do(done, "POST", "/v1/conversations", map[string]any{"agent": "notes", "message": "hello", "wait": 20})
	waiting := call{key: k, user: "u1"}
	_, conv := rt.do(waiting, "POST", "/v1/conversations", map[string]any{"agent": "notes", "message": "please write it", "wait": 20})
	pending := asList(conv["pending_approvals"])
	if len(pending) != 1 {
		t.Fatalf("the write waits for a decision: %v", conv)
	}

	rt.crash()
	rt.launch()

	if msgs := rt.messages(done, str(answered["id"])); len(msgs) != 2 || lastContent(msgs) != "Echo: hello" {
		t.Fatalf("a finished conversation survives the crash: %v", msgs)
	}
	id := str(conv["id"])
	_, after := rt.do(waiting, "GET", "/v1/conversations/"+id, nil)
	still := asList(after["pending_approvals"])
	if str(after["status"]) != "waiting_approval" || len(still) != 1 || str(still[0]["id"]) != str(pending[0]["id"]) {
		t.Fatalf("the pending approval survives the crash: %v", after)
	}
	rt.do(waiting, "POST", "/v1/conversations/"+id+"/approvals/"+str(still[0]["id"]), map[string]any{"decision": "approve"})
	var written []byte
	waitFor(t, "the write approved after the crash to run", func() bool {
		_ = filepath.WalkDir(rt.home, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && d.Name() == "note.txt" {
				written, _ = os.ReadFile(p)
			}
			return nil
		})
		return string(written) == "after the crash"
	})
	waitFor(t, "the agent to go on after the approved write", func() bool {
		_, now := rt.do(waiting, "GET", "/v1/conversations/"+id, nil)
		msgs := rt.messages(waiting, id)
		return str(now["status"]) == "idle" && len(msgs) >= 2 && str(msgs[len(msgs)-1]["role"]) == "assistant"
	})
	var results int
	var order []string
	for _, e := range readEvents(t, rt, waiting, id, 0) {
		if e.kind == "tool.result" {
			results++
		}
		if e.kind == "tool.result" || e.kind == "error" {
			order = append(order, e.kind)
		}
	}
	if strings.Join(order, ",") != "error,tool.result" {
		t.Errorf("the turn the crash cut is closed before the approved write runs: %v", order)
	}
	if results != 1 {
		t.Errorf("the approved write runs once, got %d results", results)
	}
}

func TestCrash_ATurnCutByACrashEndsAndTheConversationGoesOn(t *testing.T) {
	rt := startRuntime(t)
	rt.install("chat", "", "")
	c := call{key: rt.key("chat"), user: "u1"}
	_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "chat", "message": "first", "wait": 20})
	id := str(conv["id"])
	lastSeq := lastEventSeq(t, rt, c, id)

	rt.llm.setDelay(30 * time.Second)
	go rt.do(c, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": "cut me"})
	// The title of the conversation also asks the model, after the first turn: only this message says that its own turn runs.
	waitFor(t, "the turn to reach the model", func() bool { return rt.llm.saw("cut me") })
	rt.crash()
	rt.llm.setDelay(0)
	rt.launch()

	waitFor(t, "the cut turn to be closed", func() bool {
		_, now := rt.do(c, "GET", "/v1/conversations/"+id, nil)
		return str(now["status"]) != "running"
	})
	var seqs []int
	var kinds []string
	for _, ev := range readEvents(t, rt, c, id, lastSeq) {
		seqs = append(seqs, ev.seq)
		kinds = append(kinds, ev.kind)
	}
	for i, s := range seqs {
		if s <= lastSeq || (i > 0 && s <= seqs[i-1]) {
			t.Fatalf("resuming after seq %d replays nothing twice and keeps the order: %v", lastSeq, seqs)
		}
	}
	if !strings.Contains(strings.Join(kinds, ","), "message") {
		t.Errorf("the message sent before the crash is kept: %v", kinds)
	}

	_, next := rt.do(c, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": "still there?", "wait": 20})
	if r := asList(next["replies"]); len(r) == 0 || str(r[len(r)-1]["content"]) != "Echo: still there?" {
		t.Fatalf("the conversation answers after the crash: %v", next)
	}
}

type event struct {
	seq  int
	kind string
}

// readEvents reads every event recorded after since, then returns.
func readEvents(t *testing.T, rt *runtime, c call, id string, since int) []event {
	t.Helper()
	req, _ := http.NewRequest("GET", rt.url+"/v1/conversations/"+id+"/events?since="+strconv.Itoa(since)+"&until=now", nil)
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Runtime-User", c.user)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out []event
	cur := event{}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "id: "):
			cur.seq, _ = strconv.Atoi(strings.TrimPrefix(line, "id: "))
		case strings.HasPrefix(line, "event: "):
			cur.kind = strings.TrimPrefix(line, "event: ")
		case line == "" && cur.kind != "":
			out = append(out, cur)
			cur = event{}
		}
	}
	return out
}

func lastEventSeq(t *testing.T, rt *runtime, c call, id string) int {
	evs := readEvents(t, rt, c, id, 0)
	if len(evs) == 0 {
		t.Fatal("no event in the conversation")
	}
	return evs[len(evs)-1].seq
}

// A caller that lost its connection to a crash sends its message again, under the same id: it learns that the turn was cut
// instead of reading an empty success.
func TestCrash_AMessageSentAgainSaysItsTurnWasCut(t *testing.T) {
	rt := startRuntime(t)
	rt.install("chat", "", "")
	c := call{key: rt.key("chat"), user: "u1"}
	_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "chat", "message": "first", "wait": 20})
	path := "/v1/conversations/" + str(conv["id"]) + "/messages"
	message := map[string]any{"content": "cut me", "client_message_id": "m-1"}

	rt.llm.setDelay(30 * time.Second)
	rt.do(c, "POST", path, message)
	waitFor(t, "the turn to reach the model", func() bool { return rt.llm.saw("cut me") })
	message["wait"] = 1
	if _, live := rt.do(c, "POST", path, message); str(live["status"]) != "running" {
		t.Fatalf("a message sent again while its turn runs leaves the turn alone: %v", live)
	}
	rt.crash()
	rt.llm.setDelay(0)
	rt.launch()

	message["wait"] = 20
	for range 2 {
		_, again := rt.do(c, "POST", path, message)
		failure, _ := again["error"].(map[string]any)
		if str(again["status"]) != "failed" || str(failure["code"]) != "daemon_restarted" || failure["retryable"] != true {
			t.Fatalf("the caller is not told that the turn was cut: %v", again)
		}
	}
	_, next := rt.do(c, "POST", path, map[string]any{"content": "still there?", "client_message_id": "m-2", "wait": 20})
	if str(next["status"]) != "completed" || str(next["reply"]) != "Echo: still there?" {
		t.Fatalf("the conversation goes on: %v", next)
	}
	if _, answered := rt.do(c, "POST", path, map[string]any{"content": "still there?", "client_message_id": "m-2", "wait": 20}); str(answered["status"]) != "completed" || str(answered["reply"]) != "Echo: still there?" {
		t.Fatalf("a message already answered, sent again, gives its answer: %v", answered)
	}
}
