package sessionstore

import "testing"

func TestProjection_ToolResultWithOnlyParts_KeepsTheirTextAsOutput(t *testing.T) {
	s := NewSessionState("s1")
	Apply(s, &Event{Type: EventToolResult, SessionID: "s1", Tool: &ToolPayload{
		CallID: "c1",
		Name:   "mcp_shop__get_order",
		Status: "completed",
		Parts: []MessagePart{
			{Type: PartTypeText, Text: `{"id":"A1","total":42}`},
			{Type: PartTypeText, Text: "shipped"},
		},
	}})
	if got := s.ToolCalls["c1"].Output; got != "{\"id\":\"A1\",\"total\":42}\nshipped" {
		t.Fatalf("Output = %#v", got)
	}
}

func TestProjection_ToolResultWithOutput_KeepsItOverParts(t *testing.T) {
	s := NewSessionState("s1")
	out := map[string]any{"ok": true}
	Apply(s, &Event{Type: EventToolResult, SessionID: "s1", Tool: &ToolPayload{
		CallID: "c1",
		Name:   "filesystem.read",
		Output: out,
		Parts:  []MessagePart{{Type: PartTypeText, Text: "other"}},
	}})
	if got, ok := s.ToolCalls["c1"].Output.(map[string]any); !ok || got["ok"] != true {
		t.Fatalf("Output = %#v", s.ToolCalls["c1"].Output)
	}
}
