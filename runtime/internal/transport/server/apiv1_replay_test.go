package server

import (
	"context"
	"fmt"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"net/http"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/replay"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

func TestV1Replay_TheOwnerLoadsARecordingOfAnySizeAndNobodyElseSeesIt(t *testing.T) {
	f := newV1RunFixture(t)
	path := "/v1/conversations/" + f.root + "/replay"

	if rec, out := f.x.do(t, "POST", path, f.owner, "{}"); rec.Code != http.StatusNotFound || errCodeOf(out) != "replay_off" {
		t.Fatalf("replays off: %d %v", rec.Code, out)
	}
	f.x.d.replays = replay.New()

	big := strings.Repeat("x", 1<<20)
	var b strings.Builder
	b.WriteString(`{"seq":1,"type":"user_message","session_id":"orig","message":{"role":"user","content":"hello"}}` + "\n")
	fmt.Fprintf(&b, `{"seq":2,"type":"tool_result","session_id":"orig","tool":{"name":"mcp.gmail_get_thread","status":"completed","arguments":{"id":"42"},"parts":[{"type":"text","text":%q}]}}`+"\n", big)
	b.WriteString(`{"seq":3,"type":"tool_result","session_id":"orig::agent::w1","tool":{"name":"mcp.gmail_create_draft","status":"errored","arguments":{},"error":"Write this mail in English"}}`)

	if rec, out := f.x.do(t, "POST", path, f.other, b.String()); rec.Code != http.StatusNotFound || f.x.d.replays.Active(f.root) {
		t.Fatalf("another user loaded a recording: %d %v", rec.Code, out)
	}
	rec, out := f.x.do(t, "POST", path, f.owner, b.String())
	if rec.Code != http.StatusOK || out["tool_calls"] != float64(2) || out["errored"] != float64(1) || !f.x.d.replays.Active(f.root) {
		t.Fatalf("load: %d %v", rec.Code, out)
	}
	if got, ok := f.x.d.replays.Replay(f.root, "mcp.gmail_get_thread", map[string]any{"id": "42"}); !ok || len(got.Parts) != 1 || len(got.Parts[0].Text) != 1<<20 {
		t.Fatal("the recorded result was not kept whole")
	}
	if rec, out := f.x.do(t, "GET", path, f.owner, ""); rec.Code != http.StatusOK || out["matches"].(map[string]any)["exact"] != float64(1) {
		t.Fatalf("status: %d %v", rec.Code, out)
	}
	if rec, _ := f.x.do(t, "GET", path, f.other, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("another user read the status: %d", rec.Code)
	}
	if rec, out := f.x.do(t, "POST", path, f.owner, `{"seq":1,"type":"user_message","session_id":"orig"}`); rec.Code != http.StatusUnprocessableEntity || errCodeOf(out) != "empty_recording" {
		t.Fatalf("a recording without tool results: %d %v", rec.Code, out)
	}
	if rec, _ := f.x.do(t, "DELETE", path, f.owner, ""); rec.Code != http.StatusNoContent || f.x.d.replays.Active(f.root) {
		t.Fatalf("end: %d", rec.Code)
	}
}

func TestV1Replay_ALiveReplayNeedsARuntimeThatAllowsItAndReportsEachCall(t *testing.T) {
	f := newV1RunFixture(t)
	f.x.d.replays = replay.New()
	path := "/v1/conversations/" + f.root + "/replay"
	recording := `{"seq":2,"type":"tool_result","session_id":"orig","tool":{"name":"mcp.gmail_create_draft","status":"errored","arguments":{"to":"a@b.c"},"error":"Write this mail in English"}}`

	if rec, out := f.x.do(t, "POST", path+"?mode=live", f.owner, recording); rec.Code != http.StatusForbidden || errCodeOf(out) != "live_replay_off" || f.x.d.replays.Active(f.root) {
		t.Fatalf("a runtime that does not allow live replays ran one: %d %v", rec.Code, out)
	}
	if rec, out := f.x.do(t, "POST", path+"?mode=whatever", f.owner, recording); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown mode: %d %v", rec.Code, out)
	}
	f.x.d.cfg.Replay.Live = true
	rec, out := f.x.do(t, "POST", path+"?mode=live", f.owner, recording)
	if rec.Code != http.StatusOK || out["mode"] != "live" || !f.x.d.replays.Live(f.root) {
		t.Fatalf("load live: %d %v", rec.Code, out)
	}
	f.x.d.replays.Observe(f.root, "mcp.gmail_create_draft", map[string]any{"to": "a@b.c"}, harness.ToolOutcome{Status: "completed"})
	rec, out = f.x.do(t, "GET", path, f.owner, "")
	calls, _ := out["calls"].([]any)
	if rec.Code != http.StatusOK || out["mode"] != "live" || out["verdicts"].(map[string]any)["fixed"] != float64(1) || len(calls) != 1 {
		t.Fatalf("status: %d %v", rec.Code, out)
	}
}

func TestV1Replay_AConversationTakesUpTheOriginalAtOneOfItsMessages(t *testing.T) {
	f := newV1RunFixture(t)
	fresh := "conv-replay-0002"
	if _, err := f.x.d.sessionStore.AppendDurable(context.Background(), sessionstore.Event{Type: sessionstore.EventSessionStarted, SessionID: fresh, AppID: "support", UserID: "eu_u-ada", Meta: &sessionstore.MetaPayload{Title: "Replay of orig"}}); err != nil {
		t.Fatal(err)
	}
	original := strings.Join([]string{
		`{"seq":1,"type":"session_started","session_id":"orig","app_id":"support","user_id":"someone-else","meta":{"title":"Pieces"}}`,
		`{"seq":2,"type":"user_message","session_id":"orig","message":{"role":"user","content":"Find the Blitz deal"}}`,
		`{"seq":3,"type":"assistant_message","session_id":"orig","message":{"role":"assistant","content":"Deal 42."}}`,
		`{"seq":4,"type":"context_compacted","session_id":"orig","ctx_compact":{"cutoff_seq":3,"summary":"The Blitz deal is 42."}}`,
		`{"seq":5,"type":"user_message","session_id":"orig","message":{"role":"user","content":"Draft the mail"}}`,
		`{"seq":6,"type":"assistant_message","session_id":"orig","message":{"role":"assistant","content":"Drafted."}}`,
		`{"seq":7,"type":"user_message","session_id":"orig","message":{"role":"user","content":"Now Club Space"}}`,
	}, "\n")
	path := "/v1/conversations/" + fresh + "/replay/history?before=3"

	if rec, out := f.x.do(t, "POST", path, f.owner, original); rec.Code != http.StatusNotFound || errCodeOf(out) != "replay_off" {
		t.Fatalf("replays off: %d %v", rec.Code, out)
	}
	f.x.d.replays = replay.New()
	if rec, _ := f.x.do(t, "POST", path, f.other, original); rec.Code != http.StatusNotFound {
		t.Fatalf("another user gave the conversation a history: %d", rec.Code)
	}
	if rec, out := f.x.do(t, "POST", "/v1/conversations/"+fresh+"/replay/history?before=9", f.owner, original); rec.Code != http.StatusUnprocessableEntity || errCodeOf(out) != "too_few_messages" {
		t.Fatalf("a message past the last: %d %v", rec.Code, out)
	}
	rec, out := f.x.do(t, "POST", path, f.owner, original)
	if rec.Code != http.StatusOK || out["messages"] != float64(2) || out["events"] != float64(5) {
		t.Fatalf("history: %d %v", rec.Code, out)
	}
	st, _ := f.x.d.sessionStore.State(fresh)
	st.RLock()
	title, user, n := st.Title, st.UserID, len(st.Messages)
	last := st.Messages[n-1]
	cut := st.ContextCompaction
	st.RUnlock()
	if title != "Replay of orig" || user != "eu_u-ada" || n != 2 || last.Content != "Drafted." || cut == nil || cut.CutoffSeq != 3 || cut.Summary != "The Blitz deal is 42." {
		t.Fatalf("the conversation holds the original up to message 3, as its own: %q %q %d %+v %+v", title, user, n, last, cut)
	}
	if rec, out := f.x.do(t, "POST", path, f.owner, original); rec.Code != http.StatusConflict || errCodeOf(out) != "conversation_started" {
		t.Fatalf("a conversation with messages took a second history: %d %v", rec.Code, out)
	}
}

func TestV1Replay_ATokenAnEndUserHoldsCannotReachReplays(t *testing.T) {
	x := newV1Harness(t)
	x.d.replays = replay.New()
	id, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", id).Update("agents", `["shop"]`)
	rec, minted := x.do(t, "POST", "/v1/users/paul/token", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint: %d %v", rec.Code, minted)
	}
	user := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/v1/conversations/c1/replay", "{}"},
		{"POST", "/v1/conversations/c1/replay/history", `{"messages":[]}`},
		{"GET", "/v1/conversations/c1/replay", ""},
		{"DELETE", "/v1/conversations/c1/replay", ""},
	} {
		if rec, out := x.do(t, c.method, c.path, user, c.body); rec.Code != http.StatusForbidden || errCodeOf(out) != "forbidden" {
			t.Fatalf("%s %s with an end user's token: %d %v", c.method, c.path, rec.Code, out)
		}
	}
}
