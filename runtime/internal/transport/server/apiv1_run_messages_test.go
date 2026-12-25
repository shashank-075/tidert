package server

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/subagent"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

type v1LiveRun struct {
	x       *v1Harness
	am      *subagent.Manager
	owner   map[string]string
	other   map[string]string
	root    string
	run     string
	child   string
	sub     string
	release chan struct{}
	mu      sync.Mutex
	read    []string
}

type v1LiveRunner struct {
	f       *v1LiveRun
	started chan string
	seed    bool
	step    bool
}

func (r *v1LiveRunner) RunSubAgent(ctx context.Context, spec harness.SubAgentSpec) (harness.AgentResult, error) {
	f := r.f
	sid := spec.ParentSession + sessionstore.SubAgentSep + spec.RunID
	if r.seed {
		for _, ev := range []sessionstore.Event{
			{Type: sessionstore.EventSessionStarted, SessionID: sid, AppID: spec.AppID, UserID: spec.UserID},
			{Type: sessionstore.EventUserMessage, SessionID: sid, AppID: spec.AppID, UserID: spec.UserID, Message: &sessionstore.MessagePayload{Role: "user", Content: spec.Task}},
		} {
			if _, err := f.x.d.sessionStore.AppendDurable(ctx, ev); err != nil {
				return harness.AgentResult{}, err
			}
		}
	}
	r.started <- spec.RunID
	select {
	case <-f.release:
	case <-ctx.Done():
		return harness.AgentResult{Status: "cancelled"}, ctx.Err()
	}
	if r.step && f.x.d.drainMidTurnInject(ctx, sid, spec.AppID) {
		st, _ := f.x.d.sessionStore.State(sid)
		f.mu.Lock()
		for _, m := range st.Snapshot().Messages {
			if m.Role == "user" && m.Content != spec.Task {
				f.read = append(f.read, m.Content)
			}
		}
		f.mu.Unlock()
	}
	if _, err := f.x.d.sessionStore.AppendDurable(ctx, sessionstore.Event{Type: sessionstore.EventAssistantMessage, SessionID: sid, AppID: spec.AppID, UserID: spec.UserID,
		Message: &sessionstore.MessagePayload{Role: "assistant", Content: "Draft ready"}}); err != nil {
		return harness.AgentResult{}, err
	}
	return harness.AgentResult{RunID: spec.RunID, Status: "completed", Content: "Draft ready"}, nil
}

func newV1LiveRun(t *testing.T, seed, step bool) *v1LiveRun {
	t.Helper()
	x := newV1Harness(t)
	id, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", id).Update("agents", `["support"]`)
	for _, u := range []models.PublicEndUser{{ID: "u-ada", ProjectID: id, ExternalID: "ada", Kind: "token"}, {ID: "u-bob", ProjectID: id, ExternalID: "bob", Kind: "token"}} {
		if err := x.d.gdb.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
	}
	x.d.sessionStore = newCompactorTestBus(t)
	f := &v1LiveRun{
		x:       x,
		owner:   map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "ada"},
		other:   map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "bob"},
		root:    "conv-root-live",
		release: make(chan struct{}),
	}
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventSessionStarted, SessionID: f.root, AppID: "support", UserID: "eu_u-ada"},
		{Type: sessionstore.EventUserMessage, SessionID: f.root, AppID: "support", UserID: "eu_u-ada", Message: &sessionstore.MessagePayload{Role: "user", Content: "Answer the three promoters"}},
	} {
		if _, err := x.d.sessionStore.AppendDurable(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	runner := &v1LiveRunner{f: f, started: make(chan string, 1), seed: seed, step: step}
	f.am = subagent.New(nil)
	f.am.AttachSink(x.d.sessionStore)
	f.am.AttachRunner(runner)
	f.am.AttachUnread(x.d.cancelUnreadRunMessages)
	x.d.agents = f.am
	run, err := f.am.Spawn(context.Background(), subagent.SpawnRequest{AppID: "support", RootSession: f.root, UserID: "eu_u-ada", AgentID: "writer", Task: "Draft the reply to Lena"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(2 * time.Second):
		t.Fatal("the run never started")
	}
	f.run, f.child = run, f.root+sessionstore.SubAgentSep+run
	f.sub = v1PublicID(f.child)
	t.Cleanup(func() {
		select {
		case <-f.release:
		default:
			close(f.release)
		}
		_, _ = f.am.Wait(context.Background(), f.root, f.run, 2*time.Second)
	})
	return f
}

func (f *v1LiveRun) end(t *testing.T) {
	t.Helper()
	close(f.release)
	if _, err := f.am.Wait(context.Background(), f.root, f.run, 2*time.Second); err != nil {
		t.Fatal(err)
	}
}

func (f *v1LiveRun) queue(t *testing.T) []sessionstore.QueueEntry {
	t.Helper()
	st, err := f.x.d.sessionStore.State(f.child)
	if err != nil {
		t.Fatal(err)
	}
	st.RLock()
	defer st.RUnlock()
	var out []sessionstore.QueueEntry
	for _, e := range st.Queue {
		if e.Status == "queued" {
			out = append(out, e)
		}
	}
	return out
}

func TestV1RunMessages_ARunningRunReadsTheMessageAtItsNextStep(t *testing.T) {
	f := newV1LiveRun(t, true, true)
	path := "/v1/conversations/" + f.sub + "/messages"
	var evMu sync.Mutex
	var kinds []string
	subscription, err := f.x.d.sessionStore.Subscribe(f.child, func(ev sessionstore.Event) {
		if kind, data, ok := v1PublicEvent(ev); ok && kind == "queue.updated" && data["client_message_id"] == "m-warm" {
			evMu.Lock()
			kinds = append(kinds, data["action"].(string))
			evMu.Unlock()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer subscription.Cancel()

	rec, out := f.x.do(t, "POST", path, f.owner, `{"message":"Use a warmer tone","client_message_id":"m-warm"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send to a running run: %d %v", rec.Code, out)
	}
	msg, _ := out["message"].(map[string]any)
	if out["conversation"] != f.sub || out["status"] != "running" || msg["queued"] != true || msg["id"] != "0" || msg["role"] != "user" || msg["client_message_id"] != "m-warm" || msg["queue_id"] == nil || msg["position"] != float64(1) {
		t.Fatalf("the answer: %v", out)
	}
	queueID := msg["queue_id"]

	rec, again := f.x.do(t, "POST", path, f.owner, `{"message":"Use a warmer tone","client_message_id":"m-warm"}`)
	if m2, _ := again["message"].(map[string]any); rec.Code != http.StatusOK || m2["queue_id"] != queueID {
		t.Fatalf("the same message sent again: %d %v, want the same queue entry", rec.Code, again)
	}
	q := f.queue(t)
	if len(q) != 1 || !q[0].Inject || q[0].Message != "Use a warmer tone" || q[0].CorrelationID != "m-warm" {
		t.Fatalf("the run's queue: %+v, want the message once, to inject", q)
	}
	if f.x.d.sessionRunner != nil && f.x.d.sessionRunner.IsRunning(f.child) {
		t.Fatal("the message started a turn of its own on the run, outside its parent")
	}
	rst, _ := f.x.d.sessionStore.State(f.root)
	rst.RLock()
	parentQueue := len(rst.Queue)
	rst.RUnlock()
	if parentQueue != 0 {
		t.Fatal("the message landed in the parent's queue")
	}

	rec, view := f.x.do(t, "GET", "/v1/conversations/"+f.sub+"/queue", f.owner, "")
	if data, _ := view["data"].([]any); rec.Code != http.StatusOK || len(data) != 1 {
		t.Fatalf("the run's queue through the API: %d %v", rec.Code, view)
	}

	f.end(t)
	f.mu.Lock()
	read := append([]string(nil), f.read...)
	f.mu.Unlock()
	if len(read) != 1 || read[0] != "Use a warmer tone" {
		t.Fatalf("the run read %q, want the message", read)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		evMu.Lock()
		got := strings.Join(kinds, ",")
		evMu.Unlock()
		if got == "queued,started" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the run's stream told %q about the message, want queued then started", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if q := f.queue(t); len(q) != 0 {
		t.Fatalf("the queue still holds %+v after the run read it", q)
	}
	rec, msgs := f.x.do(t, "GET", "/v1/conversations/"+f.sub+"/messages", f.owner, "")
	if rec.Code != http.StatusOK || !strings.Contains(mustJSON(t, msgs), "Use a warmer tone") {
		t.Fatalf("the run's messages: %d %v", rec.Code, msgs)
	}

	rec, done := f.x.do(t, "POST", path, f.owner, `{"message":"Use a warmer tone","client_message_id":"m-warm"}`)
	if m3, _ := done["message"].(map[string]any); rec.Code != http.StatusOK || m3["queued"] != false || m3["id"] == "0" {
		t.Fatalf("the delivered message sent again: %d %v, want it named with its id, not queued twice", rec.Code, done)
	}
	rec, out = f.x.do(t, "POST", path, f.owner, `{"message":"One more thing"}`)
	if code := v1ErrCode(out); rec.Code != http.StatusConflict || code != "run_not_running" {
		t.Fatalf("a new message to an ended run: %d %v, want 409 run_not_running", rec.Code, out)
	}
}

func TestV1RunMessages_AMessageTheRunNeverReadsIsCancelledWhereItCanBeSeen(t *testing.T) {
	f := newV1LiveRun(t, true, false)
	var mu sync.Mutex
	var seen []sessionstore.Event
	sub, err := f.x.d.sessionStore.Subscribe(f.child, func(ev sessionstore.Event) {
		mu.Lock()
		seen = append(seen, ev)
		mu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Cancel()

	rec, out := f.x.do(t, "POST", "/v1/conversations/"+f.sub+"/messages", f.owner, `{"message":"Too late","client_message_id":"m-late"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send: %d %v", rec.Code, out)
	}
	f.end(t)
	if q := f.queue(t); len(q) != 0 {
		t.Fatalf("the message the run never read still waits: %+v", q)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		var cancelled *sessionstore.Event
		for i := range seen {
			if seen[i].Type == sessionstore.EventMessageCancelled && seen[i].CorrelationID == "m-late" {
				cancelled = &seen[i]
			}
		}
		mu.Unlock()
		if cancelled != nil {
			kind, data, ok := v1PublicEvent(*cancelled)
			if !ok || kind != "queue.updated" || data["action"] != "cancelled" || data["client_message_id"] != "m-late" {
				t.Fatalf("the cancellation as a client sees it: %s %v %v", kind, data, ok)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no message_cancelled event for the message the run never read")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestV1RunMessages_WhatARunningRunRefuses(t *testing.T) {
	f := newV1LiveRun(t, true, true)
	path := "/v1/conversations/" + f.sub + "/messages"
	for _, c := range []struct{ body, field string }{
		{`{"message":"x","stream":true}`, "stream"},
		{`{"message":"x","wait":10}`, "wait"},
		{`{"message":"x","mode":"plan"}`, "mode"},
		{`{"message":"x","skill":"tone"}`, "skill"},
		{`{"message":"x","mid_turn_mode":"queue"}`, "mid_turn_mode"},
		{`{"message":"x","mid_turn_mode":"answer"}`, "mid_turn_mode"},
		{`{"message":"x","supersede_approvals":true}`, "supersede_approvals"},
		{`{"message":"   "}`, "message"},
		{`{"message":"x","client_message_id":"has space"}`, "client_message_id"},
		{`{"message":"a","content":"b"}`, "message"},
	} {
		rec, out := f.x.do(t, "POST", path, f.owner, c.body)
		fields, _ := v1ErrObj(out)["fields"].(map[string]any)
		if rec.Code != http.StatusUnprocessableEntity || fields[c.field] == nil {
			t.Errorf("%s: %d %v, want 422 naming %s", c.body, rec.Code, out, c.field)
		}
	}
	rec, out := f.x.do(t, "POST", path, f.owner, `{"message":"x","mid_turn_mode":"inject"}`)
	if rec.Code != http.StatusOK {
		t.Errorf("mid_turn_mode inject is what a run does: %d %v", rec.Code, out)
	}
	if q := f.queue(t); len(q) != 1 {
		t.Fatalf("a refused message was queued: %+v", q)
	}
	rec, out = f.x.do(t, "POST", path, f.other, `{"message":"hello"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("another user: %d %v, want 404", rec.Code, out)
	}
	for _, write := range []struct{ method, path, body string }{
		{"PATCH", "/v1/conversations/" + f.sub, `{"title":"x"}`},
		{"DELETE", "/v1/conversations/" + f.sub, ""},
		{"POST", "/v1/conversations/" + f.sub + "/fork", `{}`},
		{"POST", "/v1/conversations/" + f.sub + "/compact", `{}`},
	} {
		rec, out := f.x.do(t, write.method, write.path, f.owner, write.body)
		if rec.Code != http.StatusConflict || v1ErrCode(out) != "subagent_conversation" {
			t.Errorf("%s %s on a run: %d %v, want 409 subagent_conversation", write.method, write.path, rec.Code, out)
		}
	}
}

func TestV1RunMessages_ARunThatHasNotStartedRefusesAMessage(t *testing.T) {
	f := newV1LiveRun(t, false, true)
	path := "/v1/conversations/" + f.sub + "/messages"
	get, _ := f.x.do(t, "GET", "/v1/conversations/"+f.sub, f.owner, "")
	rec, out := f.x.do(t, "POST", path, f.owner, `{"message":"too early"}`)
	if rec.Code != http.StatusNotFound || get.Code != http.StatusNotFound || v1ErrCode(out) != "conversation_not_found" {
		t.Fatalf("a run whose conversation does not exist yet: POST %d %v, GET %d, want 404 conversation_not_found on both", rec.Code, out, get.Code)
	}
	if _, err := f.x.d.sessionStore.AppendDurable(context.Background(), sessionstore.Event{Type: sessionstore.EventSessionStarted, SessionID: f.child, AppID: "support", UserID: "eu_u-ada"}); err != nil {
		t.Fatal(err)
	}
	rec, out = f.x.do(t, "POST", path, f.owner, `{"message":"too early"}`)
	if rec.Code != http.StatusConflict || v1ErrCode(out) != "run_not_running" {
		t.Fatalf("a run whose conversation is open but has not received its task: %d %v, want 409 run_not_running", rec.Code, out)
	}
	if q := f.queue(t); len(q) != 0 {
		t.Fatalf("the refused message was queued: %+v", q)
	}
}

func TestV1RunMessages_ARunTheRuntimeDoesNotKnowRefusesAMessage(t *testing.T) {
	f := newV1RunFixture(t)
	sub := v1PublicID(f.child)
	rec, out := f.x.do(t, "POST", "/v1/conversations/"+sub+"/messages", f.owner, `{"message":"hello"}`)
	if rec.Code != http.StatusConflict || v1ErrCode(out) != "subagent_conversation" {
		t.Fatalf("no sub-agent manager: %d %v, want the old 409 subagent_conversation", rec.Code, out)
	}
	f.x.d.agents = subagent.New(nil)
	rec, out = f.x.do(t, "POST", "/v1/conversations/"+sub+"/messages", f.owner, `{"message":"hello"}`)
	if rec.Code != http.StatusConflict || v1ErrCode(out) != "run_not_running" {
		t.Fatalf("a run the manager does not hold (ended, or before a restart): %d %v, want 409 run_not_running", rec.Code, out)
	}
}

func TestV1RunMessages_TheParentShowsItsRunsQuestions(t *testing.T) {
	f := newV1LiveRun(t, true, true)
	rec, out := f.x.do(t, "GET", "/v1/conversations/"+f.root, f.owner, "")
	if list, ok := out["child_approvals"].([]any); rec.Code != http.StatusOK || !ok || len(list) != 0 {
		t.Fatalf("a parent with no question waiting: %d %v, want child_approvals: []", rec.Code, out)
	}
	if _, err := f.x.d.sessionStore.AppendDurable(context.Background(), sessionstore.Event{
		Type: sessionstore.EventApprovalRequest, SessionID: f.child, AppID: "support", UserID: "eu_u-ada",
		Approval: &sessionstore.ApprovalPayload{ID: "apr_lena", Kind: "question", Status: "pending", Reason: "Send the draft to Lena now?"},
	}); err != nil {
		t.Fatal(err)
	}

	rec, out = f.x.do(t, "GET", "/v1/conversations/"+f.root, f.owner, "")
	list, _ := out["child_approvals"].([]any)
	if rec.Code != http.StatusOK || len(list) != 1 {
		t.Fatalf("the parent: %d %v, want the run's question in child_approvals", rec.Code, out)
	}
	ca := list[0].(map[string]any)
	ap, _ := ca["approval"].(map[string]any)
	if ca["conversation"] != f.sub || ca["run"] != f.run || ca["agent"] != "writer" || ap["id"] != "apr_lena" {
		t.Fatalf("the child approval: %v", ca)
	}
	if p, _ := out["pending_approvals"].([]any); len(p) != 0 {
		t.Fatalf("the run's question leaked into the parent's own pending_approvals: %v", p)
	}

	rec, out = f.x.do(t, "GET", "/v1/conversations/"+f.sub, f.owner, "")
	if _, has := out["child_approvals"]; rec.Code != http.StatusOK || has {
		t.Fatalf("a run has no child_approvals: %d %v", rec.Code, out)
	}
	if p, _ := out["pending_approvals"].([]any); len(p) != 1 {
		t.Fatalf("the run's own pending_approvals: %v", out)
	}

	f.end(t)
	rec, out = f.x.do(t, "GET", "/v1/conversations/"+f.root, f.owner, "")
	if list, _ := out["child_approvals"].([]any); rec.Code != http.StatusOK || len(list) != 0 {
		t.Fatalf("after the run ended: %d %v, want no child approval left", rec.Code, out)
	}
}

func v1ErrObj(out map[string]any) map[string]any {
	e, _ := out["error"].(map[string]any)
	return e
}

func v1ErrCode(out map[string]any) string {
	c, _ := v1ErrObj(out)["code"].(string)
	return c
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	return string(mustJSONBytes(t, v))
}

func TestV1RunMessages_TheRuntimesSubAgentManagerTakesMessages(t *testing.T) {
	var agents harness.SubAgents = subagent.New(nil)
	if _, ok := agents.(v1RunInbox); !ok {
		t.Fatal("the sub-agent manager the runtime builds cannot take messages: runs would refuse every message")
	}
}
