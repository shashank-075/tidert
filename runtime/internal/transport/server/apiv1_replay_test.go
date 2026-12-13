package server

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/replay"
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
