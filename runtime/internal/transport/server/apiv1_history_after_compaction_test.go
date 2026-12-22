package server

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1_HistoryAndCompactionCountSurviveContextCompaction(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)
	serverAuth := map[string]string{"Authorization": "Bearer " + sk}
	rec, minted := x.do(t, "POST", "/v1/users/bob/token", serverAuth, `{}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint: %d %v", rec.Code, minted)
	}
	auth := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}

	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "bob")
	sid := "conv-history-01"
	ctx := context.Background()
	appendEv := func(ev sessionstore.Event) uint64 {
		t.Helper()
		ev.SessionID = sid
		ev.AppID = "shop"
		ev.UserID = embedUserPrefix + u.ID
		seq, err := bus.AppendDurable(ctx, ev)
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	exchange := func(i int) uint64 {
		appendEv(sessionstore.Event{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: fmt.Sprintf("question %d", i)}})
		return appendEv(sessionstore.Event{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant", Content: fmt.Sprintf("answer %d", i)}})
	}
	compact := func(cutoff uint64) {
		appendEv(sessionstore.Event{Type: sessionstore.EventContextCompacted, CtxCompact: &sessionstore.ContextCompactPayload{
			CutoffSeq: cutoff, Summary: "earlier talk", Strategy: "summarize", KeepRecent: 2}})
	}

	appendEv(sessionstore.Event{Type: sessionstore.EventSessionStarted, Meta: &sessionstore.MetaPayload{Title: "History"}})
	exchange(1)
	cut := exchange(2)
	exchange(3)
	compact(cut)
	exchange(4)

	snap, err := bus.State(sid)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(sessionstore.ClientMessages(snap.Snapshot().Messages)); n >= 8 {
		t.Fatalf("the setup must leave the model's context shortened, got %d messages", n)
	}

	want := []string{"question 1", "answer 1", "question 2", "answer 2", "question 3", "answer 3", "question 4", "answer 4"}
	contents := func(out map[string]any) []string {
		var got []string
		for _, m := range out["data"].([]any) {
			got = append(got, m.(map[string]any)["content"].(string))
		}
		return got
	}
	same := func(a, b []string) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}

	for _, q := range []string{"", "?include=parts"} {
		rec, out := x.do(t, "GET", "/v1/conversations/"+sid+"/messages"+q, auth, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("messages%s: %d %v", q, rec.Code, out)
		}
		if got := contents(out); !same(got, want) {
			t.Fatalf("messages%s after a compaction: got %v, want the whole conversation %v", q, got, want)
		}
	}

	rec, page := x.do(t, "GET", "/v1/conversations/"+sid+"/messages?limit=3", auth, "")
	if rec.Code != http.StatusOK || !same(contents(page), want[:3]) || page["next_cursor"] == nil {
		t.Fatalf("first page: %d %v", rec.Code, page)
	}
	rec, page = x.do(t, "GET", "/v1/conversations/"+sid+"/messages?limit=3&after="+page["next_cursor"].(string), auth, "")
	if rec.Code != http.StatusOK || !same(contents(page), want[3:6]) {
		t.Fatalf("second page: %d %v", rec.Code, page)
	}

	countOf := func() (float64, float64) {
		t.Helper()
		rec, c := x.do(t, "GET", "/v1/conversations/"+sid+"/context", auth, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("context: %d %v", rec.Code, c)
		}
		rec, m := x.do(t, "GET", "/v1/conversations/"+sid+"/messages?include=parts", auth, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("messages: %d %v", rec.Code, m)
		}
		w, _ := m["context_window"].(map[string]any)
		return c["compactions"].(float64), w["compactions"].(float64)
	}
	if a, b := countOf(); a != 1 || b != 1 {
		t.Fatalf("one context compaction: /context says %v, context_window says %v", a, b)
	}
	compact(cut + 4)
	if a, b := countOf(); a != 2 || b != 2 {
		t.Fatalf("two context compactions: /context says %v, context_window says %v", a, b)
	}
}
