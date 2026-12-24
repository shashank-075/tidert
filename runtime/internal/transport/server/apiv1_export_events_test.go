package server

import (
	"bufio"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func TestV1ExportEvents_GivesTheRecordingThatAReplayReads(t *testing.T) {
	f, cleanup := newFamilyFixture(t)
	defer cleanup()
	f.turnWithAWriter(t)

	rec := httptest.NewRecorder()
	f.d.v1ExportEvents(rec, httptest.NewRequest("GET", "/v1/conversations/"+f.root+"/export?format=events", nil), f.root)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	var sessions []string
	var texts []string
	sc := bufio.NewScanner(strings.NewReader(rec.Body.String()))
	for sc.Scan() {
		var ev sessionstore.Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("a line is not a session event: %s", sc.Text())
		}
		sessions = append(sessions, ev.SessionID)
		if ev.Message != nil {
			texts = append(texts, ev.Message.Content)
		}
	}
	got := strings.Join(texts, "|")
	if got != "Reply to Lena|Draft stored for Lena" {
		t.Fatalf("the conversation's own events and its sub-agent's, without another conversation's: %q", got)
	}
	for _, sid := range sessions {
		if sid != f.root && sid != f.child {
			t.Fatalf("another conversation's event: %s", sid)
		}
	}
}
