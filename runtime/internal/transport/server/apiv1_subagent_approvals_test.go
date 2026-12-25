package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func TestV1Subagents_ARunsQuestionIsSeenAndAnsweredLikeTheParents(t *testing.T) {
	f := newV1RunFixture(t)
	child := v1PublicID(f.child)
	var forwarded map[string]any
	inner := chi.NewRouter()
	inner.Post("/api/apps/support/approve", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &forwarded)
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	f.x.d.v1Handler = inner
	srv := httptest.NewServer(f.x.api)
	defer srv.Close()
	paths := []struct{ name, path string }{
		{"the run's own stream", "/v1/conversations/" + child + "/events"},
		{"the family stream", "/v1/conversations/" + f.root + "/events?agents=all"},
		{"the global stream", "/v1/events"},
	}
	bodies := make([]chan string, len(paths))
	for i, c := range paths {
		bodies[i] = make(chan string, 1)
		go func(i int, path string) {
			ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
			for k, v := range f.owner {
				req.Header.Set(k, v)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				bodies[i] <- err.Error()
				return
			}
			defer res.Body.Close()
			b, _ := io.ReadAll(res.Body)
			bodies[i] <- string(b)
		}(i, c.path)
		time.Sleep(150 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	if _, err := f.x.d.sessionStore.AppendDurable(context.Background(), sessionstore.Event{
		Type: sessionstore.EventApprovalRequest, SessionID: f.child, AppID: "support", UserID: "eu_u-ada",
		Approval: &sessionstore.ApprovalPayload{ID: "apr_lena", Kind: "question", Status: "pending", Reason: "Send the draft to Lena now?"},
	}); err != nil {
		t.Fatal(err)
	}
	for i, c := range paths {
		body := <-bodies[i]
		if !strings.Contains(body, "event: approval.requested") || !strings.Contains(body, `"id":"apr_lena"`) {
			t.Errorf("%s does not show the run's question:\n%s", c.name, body)
		}
		if c.name != "the run's own stream" && !strings.Contains(body, `"conversation":"`+child+`"`) {
			t.Errorf("%s does not say which conversation asks:\n%s", c.name, body)
		}
	}
	rec, out := f.x.do(t, http.MethodGet, "/v1/conversations/"+child, f.owner, "")
	pending, _ := out["pending_approvals"].([]any)
	if rec.Code != http.StatusOK || len(pending) != 1 || pending[0].(map[string]any)["id"] != "apr_lena" {
		t.Fatalf("the run lists its question: %d %v", rec.Code, out)
	}
	rec, out = f.x.do(t, http.MethodPost, "/v1/conversations/"+child+"/approvals/apr_lena", f.owner, `{"answer":"Yes, send it"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("answer the run's question: %d %v", rec.Code, out)
	}
	if forwarded["session_id"] != f.child || forwarded["approval_id"] != "apr_lena" || forwarded["reason"] != "Yes, send it" {
		t.Fatalf("the answer reached the engine as %v", forwarded)
	}
	if rec, out := f.x.do(t, http.MethodPost, "/v1/conversations/"+child+"/approvals/apr_lena", f.other, `{"answer":"No"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("another user answered the run's question: %d %v", rec.Code, out)
	}
}
