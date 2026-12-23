package server

import (
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func TestV1ToolPartOfAnMCPToolCarriesItsResult(t *testing.T) {
	s := sessionstore.NewSessionState("s1")
	sessionstore.Apply(s, &sessionstore.Event{Type: sessionstore.EventToolResult, SessionID: "s1", Tool: &sessionstore.ToolPayload{
		CallID: "c1",
		Name:   "mcp_shop__get_order",
		Status: "completed",
		Parts:  []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: `{"id":"A1","total":42}`}},
	}})
	part := v1ToolPartOf(s.ToolCalls["c1"], "", false)
	if part["output"] != `{"id":"A1","total":42}` {
		t.Fatalf("output = %#v", part["output"])
	}
	res, ok := part["result"].(map[string]any)
	if !ok || res["id"] != "A1" {
		t.Fatalf("result = %#v", part["result"])
	}
}
