package replay

import (
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

func result(name, status, text, errText string, args map[string]any) sessionstore.Event {
	return sessionstore.Event{Type: sessionstore.EventToolResult, SessionID: "orig", Tool: &sessionstore.ToolPayload{
		Name: name, Status: status, Arguments: args, Error: errText,
		Parts: []sessionstore.MessagePart{{Type: "text", Text: text}},
	}}
}

func recordedConversation() []sessionstore.Event {
	return []sessionstore.Event{
		{Type: sessionstore.EventUserMessage, SessionID: "orig"},
		result("mcp_crm.find_deal", "completed", "deal Blitz", "", map[string]any{"venue": "Blitz"}),
		result("mcp_crm.find_deal", "completed", "deal Club Space", "", map[string]any{"venue": "Club Space"}),
		result("context_builder.execute_tool", "completed", "thread 42", "", map[string]any{"name": "mcp_crm.gmail_get_thread", "params": `{"id":"42"}`}),
		result("mcp_crm_gmail_create_draft", "errored", "", "Write this mail in English", map[string]any{"to": "a@b.c"}),
		{Type: sessionstore.EventToolCall, SessionID: "orig", Tool: &sessionstore.ToolPayload{Name: "mcp_crm.find_deal", Status: "pending"}},
	}
}

func text(t *testing.T, s *Store, sid, tool string, args map[string]any) (string, string, string) {
	t.Helper()
	out, ok := s.Replay(sid, tool, args)
	if !ok {
		t.Fatalf("%s was not answered from the recording", tool)
	}
	body := ""
	for _, p := range out.Parts {
		body += p.Text
	}
	return body, out.Error, out.Metadata["replay"].(string)
}

func TestReplay_EachCallIsAnsweredFromWhatTheOriginalRecorded(t *testing.T) {
	s := New()
	if s.Active("r1") {
		t.Fatal("a store with no replay says a conversation is one")
	}
	sum, err := s.Load("r1", recordedConversation())
	if err != nil || sum.ToolCalls != 4 || sum.Errored != 1 || sum.Tools["find_deal"] != 2 || sum.Tools["gmail_get_thread"] != 1 {
		t.Fatalf("load: %+v %v", sum, err)
	}
	if !s.Active("r1") || !s.Active("r1::agent::w1") || s.Active("other") {
		t.Fatal("only the replay and its sub-agents are replays")
	}

	if got, _, m := text(t, s, "r1", "mcp_crm.find_deal", map[string]any{"venue": "Club Space"}); got != "deal Club Space" || m != MatchExact {
		t.Fatalf("same arguments: %q %s", got, m)
	}
	if got, errText, m := text(t, s, "r1::agent::w1", "find_deal", map[string]any{"venue": "Blitz, Munich"}); got != "" || m != MatchDiverged || !strings.Contains(errText, `other arguments ({"venue":"Blitz"})`) {
		t.Fatalf("other arguments, from a sub-agent, under a bare name, must not get another call's result: %q %q %s", got, errText, m)
	}
	if got, _, m := text(t, s, "r1", "mcp_crm.find_deal", map[string]any{"venue": "Club Space"}); got != "deal Club Space" || m != MatchRepeat {
		t.Fatalf("asked again: %q %s", got, m)
	}
	if got, _, m := text(t, s, "r1", "mcp_crm__gmail_get_thread", map[string]any{"id": "42"}); got != "thread 42" || m != MatchExact {
		t.Fatalf("a call recorded through execute_tool: %q %s", got, m)
	}
	if _, errText, _ := text(t, s, "r1", "context_builder.execute_tool", map[string]any{"name": "gmail_create_draft", "params": map[string]any{"to": "a@b.c"}}); errText != "Write this mail in English" {
		t.Fatalf("a recorded failure fails again: %q", errText)
	}
	if _, errText, m := text(t, s, "r1", "mcp_crm.gmail_send", map[string]any{"to": "a@b.c"}); m != MatchNone || !strings.Contains(errText, "not available during a replay") {
		t.Fatalf("a tool the original never called must never run: %q %s", errText, m)
	}
	if got, _, m := text(t, s, "r1", "find_deal", map[string]any{"venue": "Blitz"}); got != "deal Blitz" || m != MatchExact {
		t.Fatalf("the diverged call left the original's result unused: %q %s", got, m)
	}
	if _, errText, m := text(t, s, "r1", "find_deal", map[string]any{"venue": "Berghain"}); m != MatchNone || !strings.Contains(errText, "fewer times, and never with these arguments") {
		t.Fatalf("a tool asked more often than the original, with new arguments: %q %s", errText, m)
	}
	matches, _ := s.Matches("r1")
	if matches[MatchExact] != 4 || matches[MatchDiverged] != 1 || matches[MatchRepeat] != 1 || matches[MatchNone] != 2 {
		t.Fatalf("matches: %v", matches)
	}

	s.Drop("r1")
	if _, ok := s.Replay("r1", "find_deal", nil); ok || s.Active("r1") {
		t.Fatal("a dropped replay still answers")
	}
	if _, err := s.Load("r2", []sessionstore.Event{{Type: sessionstore.EventUserMessage}}); err != ErrEmpty {
		t.Fatalf("a recording without tool results: %v", err)
	}
}

func TestReplay_ALiveReplayComparesEachRealCallWithTheOriginal(t *testing.T) {
	s := New()
	if _, err := s.LoadLive("r1", recordedConversation()); err != nil {
		t.Fatal(err)
	}
	if !s.Live("r1::agent::w1") || s.Live("other") {
		t.Fatal("only the live replay and its sub-agents run their tools for real")
	}
	done := func(text string) harness.ToolOutcome {
		return harness.ToolOutcome{Status: "completed", Parts: []sessionstore.MessagePart{{Type: "text", Text: text}}}
	}
	s.Observe("r1", "context_builder.execute_tool", map[string]any{"name": "mcp_crm.gmail_create_draft", "params": map[string]any{"to": "a@b.c"}}, done("draft 7"))
	s.Observe("r1::agent::w1", "find_deal", map[string]any{"venue": "Club Space"}, done("deal Club Space"))
	s.Observe("r1", "mcp_crm.find_deal", map[string]any{"venue": "Berghain"}, harness.ToolOutcome{Status: "errored", Error: "no such venue"})
	s.Observe("r1", "mcp_crm.gmail_send", map[string]any{"to": "a@b.c"}, done("sent"))

	calls, ok := s.Comparisons("r1")
	if !ok || len(calls) != 5 {
		t.Fatalf("comparisons: %+v", calls)
	}
	want := []struct{ tool, verdict, origStatus string }{
		{"mcp_crm.gmail_create_draft", VerdictFixed, "errored"},
		{"find_deal", VerdictSame, "completed"},
		{"mcp_crm.find_deal", VerdictBroke, "completed"},
		{"mcp_crm.gmail_send", VerdictNewCall, ""},
		{"mcp_crm.gmail_get_thread", VerdictNotCalled, "completed"},
	}
	for i, w := range want {
		c := calls[i]
		orig := ""
		if c.Original != nil {
			orig = c.Original.Status
		}
		if c.Tool != w.tool || c.Verdict != w.verdict || orig != w.origStatus {
			t.Fatalf("call %d: %+v, want %+v", i, c, w)
		}
	}
	if calls[0].Original.Error != "Write this mail in English" || calls[0].Replay.Text != "draft 7" || !calls[0].SameArgs {
		t.Fatalf("a fixed tool shows the original error beside the new result: %+v %+v", calls[0].Original, calls[0].Replay)
	}
	if calls[1].Original.Text != "deal Club Space" || !calls[1].SameArgs || calls[2].SameArgs || calls[2].Original.Text != "deal Blitz" {
		t.Fatalf("a call stands for the original with the same arguments, else the next of the same tool: %+v %+v", calls[1], calls[2])
	}

	if _, err := s.LoadLive("r2", nil); err != nil || !s.Live("r2") {
		t.Fatalf("a live replay needs no recorded result: %v", err)
	}
	s.Observe("r2", "find_deal", nil, done("deal"))
	if calls, _ := s.Comparisons("r2"); len(calls) != 1 || calls[0].Verdict != VerdictNewCall {
		t.Fatalf("every call of a conversation recorded without tools is new: %+v", calls)
	}
}

func BenchmarkActive_NoReplayRunning(b *testing.B) {
	s := New()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if s.Active("4829dc56-7b9a-47cc-bd0b-07651e37029d::agent::w1") {
			b.Fatal("active")
		}
	}
}

func BenchmarkActive_AnotherConversationIsReplayed(b *testing.B) {
	s := New()
	if _, err := s.Load("r1", recordedConversation()); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if s.Active("4829dc56-7b9a-47cc-bd0b-07651e37029d::agent::w1") {
			b.Fatal("active")
		}
	}
}
