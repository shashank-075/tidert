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

func TestV1ToolPartKeepsTheFilesTheToolGave(t *testing.T) {
	s := sessionstore.NewSessionState("s1")
	sessionstore.Apply(s, &sessionstore.Event{Type: sessionstore.EventToolResult, SessionID: "s1", Tool: &sessionstore.ToolPayload{
		CallID: "c1", Name: "mcp_office__invoice", Status: "completed",
		Files: []sessionstore.BlobRef{{Hash: "9f86", Mime: "application/pdf", Size: 18420, Name: "invoice-42.pdf"}},
	}})
	files, _ := v1ToolPartOf(s.ToolCalls["c1"], "", false)["files"].([]sessionstore.BlobRef)
	if len(files) != 1 || files[0].Hash != "9f86" || files[0].Name != "invoice-42.pdf" {
		t.Fatalf("a reloaded conversation loses the file the user was given: %#v", files)
	}
}
