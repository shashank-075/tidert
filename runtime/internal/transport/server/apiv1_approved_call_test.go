package server

import (
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func TestV1TurnCalls_ACallApprovedAfterItWasAskedIsInTheAnswer(t *testing.T) {
	f, cleanup := newFamilyFixture(t)
	defer cleanup()
	f.add(t, sessionstore.Event{Type: sessionstore.EventSessionStarted, SessionID: f.root})
	f.add(t, sessionstore.Event{Type: sessionstore.EventToolCall, SessionID: f.root, Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "filesystem__write", Arguments: map[string]any{"path": "notes.md"}, Status: "pending"}})
	decided := f.add(t, sessionstore.Event{Type: sessionstore.EventApprovalGranted, SessionID: f.root, Approval: &sessionstore.ApprovalPayload{ID: "a1", CallID: "c1"}})
	f.add(t, sessionstore.Event{Type: sessionstore.EventToolResult, SessionID: f.root, Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "filesystem__write", Status: "completed", Output: "written"}})

	calls := f.d.v1TurnCalls(f.root, decided, false)
	if len(calls) != 1 || calls[0]["status"] != "completed" {
		t.Fatalf("the call the decision let run is in the answer to the decision: %v", calls)
	}
}
