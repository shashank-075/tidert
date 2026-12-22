//go:build e2e

package e2e

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const writeNeedsApproval = `tools:
  modules:
    filesystem: {}
  capabilities:
    default_policy: block
    approve:
      - module: filesystem
        actions: [write]
`

func written(home, name string) (string, bool) {
	body, found := "", false
	_ = filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == name {
			b, _ := os.ReadFile(p)
			body, found = string(b), true
		}
		return nil
	})
	return body, found
}

func writeRule(when, content string) rule {
	return rule{When: when, Tool: "write", Args: func(string) map[string]any {
		return map[string]any{"path": "note.txt", "content": content}
	}}
}

func startNotes(t *testing.T, capability string) (*runtime, call, string, string) {
	t.Helper()
	rt := startRuntime(t)
	rt.llm.setRules(writeRule("save the rule", "everywhere"))
	rt.install("notes", "", writeNeedsApproval+capability)
	c := call{key: rt.key("notes"), user: "u1"}
	_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "notes", "message": "save the rule", "wait": 20})
	pending := asList(conv["pending_approvals"])
	if str(conv["status"]) != "waiting_approval" || len(pending) != 1 {
		t.Fatalf("the write waits for a decision: %v", conv)
	}
	return rt, c, str(conv["id"]), str(pending[0]["id"])
}

func TestApprovals_AMessageAnswersTheCard(t *testing.T) {
	rt, c, id, first := startNotes(t, "    approval_on_message: answer\n")
	// The fake model reads the last message only: the line the runtime writes under a message sent while the agent works.
	rt.llm.setRules(writeRule("sent a new message while you were working", "paris"))

	_, sent := rt.do(c, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": "yes, but only for Paris", "wait": 20})
	pending := asList(sent["pending_approvals"])
	if len(pending) != 1 || str(pending[0]["id"]) == first {
		t.Fatalf("the agent reads the message and asks again on a new card: %v", sent)
	}
	if got := pending[0]["params"].(map[string]any)["content"]; got != "paris" {
		t.Errorf("the new card holds what the user changed, got %v", got)
	}
	if body, found := written(rt.home, "note.txt"); found {
		t.Fatalf("a message never runs the action, but the file holds %q", body)
	}
	if in := rt.llm.inputWith("Not run, and not refused"); !strings.Contains(in, "only for Paris") {
		t.Error("the agent reads, in the same request, that the action was not refused and what the user wrote")
	}
	if code, _ := rt.do(c, "POST", "/v1/conversations/"+id+"/approvals/"+first, map[string]any{"decision": "approve"}); code != http.StatusNotFound {
		t.Errorf("the closed card can still be approved: %d", code)
	}
	users := 0
	for _, m := range rt.messages(c, id) {
		if str(m["role"]) == "user" && strings.Contains(str(m["content"]), "only for Paris") {
			users++
		}
	}
	if users != 1 {
		t.Errorf("the message is in the conversation once, got %d", users)
	}

	rt.do(c, "POST", "/v1/conversations/"+id+"/approvals/"+str(pending[0]["id"]), map[string]any{"decision": "approve"})
	waitFor(t, "the write approved on the new card", func() bool { body, _ := written(rt.home, "note.txt"); return body == "paris" })
}

func TestApprovals_AYesInWordsApprovesNothing(t *testing.T) {
	rt, c, id, _ := startNotes(t, "    approval_on_message: answer\n")
	_, sent := rt.do(c, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": "yes go ahead", "wait": 20})
	if str(sent["status"]) != "completed" {
		t.Fatalf("the turn goes on and ends: %v", sent)
	}
	if body, found := written(rt.home, "note.txt"); found {
		t.Fatalf("a yes in words ran the action: %q", body)
	}
}

func TestApprovals_ByDefaultTheCardStaysOpen(t *testing.T) {
	rt, c, id, first := startNotes(t, "")
	rt.do(c, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": "hello", "wait": 0})
	time.Sleep(time.Second)
	_, conv := rt.do(c, "GET", "/v1/conversations/"+id, nil)
	pending := asList(conv["pending_approvals"])
	if len(pending) != 1 || str(pending[0]["id"]) != first {
		t.Fatalf("the card still waits for a decision: %v", conv)
	}
	rt.do(c, "POST", "/v1/conversations/"+id+"/approvals/"+first, map[string]any{"decision": "approve"})
	waitFor(t, "the approved write", func() bool { body, _ := written(rt.home, "note.txt"); return body == "everywhere" })
	waitFor(t, "the held message to be answered", func() bool { return strings.Contains(lastContent(rt.messages(c, id)), "hello") })
}

func TestApprovals_AMessageClosesACardWhoseTurnIsOver(t *testing.T) {
	rt, c, id, first := startNotes(t, "    approval_on_message: answer\n")
	rt.crash()
	rt.launch()

	_, sent := rt.do(c, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": "forget it", "wait": 20})
	if str(sent["status"]) != "completed" || len(asList(sent["pending_approvals"])) != 0 {
		t.Fatalf("the message is answered and no card waits any more: %v", sent)
	}
	if code, _ := rt.do(c, "POST", "/v1/conversations/"+id+"/approvals/"+first, map[string]any{"decision": "approve"}); code != http.StatusNotFound {
		t.Errorf("the card the user moved past can still be approved: %d", code)
	}
	if body, found := written(rt.home, "note.txt"); found {
		t.Errorf("the action ran: %q", body)
	}
}

func TestApprovals_TheSameDecisionAgainReturnsTheAnswer(t *testing.T) {
	rt, c, id, first := startNotes(t, "")
	card := "/v1/conversations/" + id + "/approvals/" + first
	_, once := rt.do(c, "POST", card, map[string]any{"decision": "approve", "wait": 20})
	code, again := rt.do(c, "POST", card, map[string]any{"decision": "approve", "wait": 20})
	if code != http.StatusOK || str(again["reply"]) == "" || str(again["reply"]) != str(once["reply"]) {
		t.Errorf("sent again: %d %q, first %q", code, str(again["reply"]), str(once["reply"]))
	}
	if code, _ := rt.do(c, "POST", card, map[string]any{"decision": "deny"}); code != http.StatusNotFound {
		t.Errorf("the opposite decision comes too late, got %d", code)
	}
}

func TestApprovals_AMessageSentAgainKeepsItsOwnCard(t *testing.T) {
	rt := startRuntime(t)
	rt.llm.setRules(writeRule("save the rule", "everywhere"))
	rt.install("notes", "", writeNeedsApproval)
	c := call{key: rt.key("notes"), user: "u1"}
	_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "notes"})
	send := func() []map[string]any {
		_, out := rt.do(c, "POST", "/v1/conversations/"+str(conv["id"])+"/messages", map[string]any{
			"content": "save the rule", "client_message_id": "m1", "supersede_approvals": true, "wait": 20,
		})
		return asList(out["pending_approvals"])
	}
	first, again := send(), send()
	if len(first) != 1 || len(again) != 1 || str(first[0]["id"]) != str(again[0]["id"]) {
		t.Errorf("the card changed: %v then %v", first, again)
	}
}
