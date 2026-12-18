package runtime_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

// Every token of the next request is in exactly one part: the parts and the framing add up to the measure.
func TestMeasureContext_PartsAddUpToTheRequest(t *testing.T) {
	for _, app := range []struct {
		name  string
		model string
	}{{"public tokenizer", "gpt-4o-mini"}, {"provider-only tokenizer", "claude-sonnet-5-5"}} {
		t.Run(app.name, func(t *testing.T) {
			sid := "sess-parts-" + app.model
			sess := newProjectingSessions(sid)
			seedLongConversation(t, sess, sid, 12, "what did the warehouse answer?")
			seedToolExchange(t, sess, sid)
			lc := &ceilingLLM{lastAsk: "what did the warehouse answer?"}
			a := realDispatchApp()
			a.Definition.Agents[0].Brain.Model = app.model
			cb, disp := buildRealBus(t, t.TempDir())
			e := newEngine(t, &stubApps{app: a}, sess, lc)
			e.Context = cb
			e.Dispatcher = disp
			e.PromptCounter = &fakeTokenizer{}
			e.ModelWindowLookup = func(string) int { return 200_000 }

			var m harness.ContextMeasure
			for range 3 {
				if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
					t.Fatal(err)
				}
				got, ok := e.MeasureContext(sid, app.model)
				if !ok {
					t.Fatal("a session that ran a turn is measured")
				}
				m = got
				appendUserMsg(t, sess, sid, "and the warehouse?")
			}
			for wait := 0; !m.Parts.Exact && wait < 200; wait++ {
				time.Sleep(5 * time.Millisecond)
				m, _ = e.MeasureContext(sid, app.model)
			}
			p := m.Parts
			t.Logf("total %d: instructions %d, tools %d (%d tools), summary %d, recalls %d, user %d (last %d), assistant %d, tool calls %d, tool results %d, media %d, framing %d (measured %v), exact %v",
				m.Total, p.Instructions, p.Tools, len(p.ToolList), p.Summary, p.Recalls, p.User, p.LastUser, p.Assistant, p.ToolCalls, p.ToolResults, p.Media, p.Framing, p.FramingMeasured, p.Exact)
			sum := p.Instructions + p.Tools + p.Summary + p.Recalls + p.User + p.Assistant + p.ToolCalls + p.ToolResults + p.Media + p.Framing
			if sum != m.Total || p.Total != m.Total {
				t.Fatalf("the parts add up to %d, the request is %d", sum, m.Total)
			}
			if p.Instructions != m.System || p.Tools != m.Tools {
				t.Fatalf("instructions %d and tools %d are not the measure's %d and %d", p.Instructions, p.Tools, m.System, m.Tools)
			}
			listed := 0
			for _, tl := range p.ToolList {
				if tl.Name == "" || strings.Contains(tl.Name, "\n") || tl.Tokens <= 0 {
					t.Fatalf("a tool is listed without its name or its weight: %+v", tl)
				}
				listed += tl.Tokens
			}
			if len(p.ToolList) == 0 || listed != p.Tools {
				t.Fatalf("the %d tools listed weigh %d, the tools part is %d", len(p.ToolList), listed, p.Tools)
			}
			if p.User <= 0 || p.LastUser <= 0 || p.LastUser > p.User || p.Assistant <= 0 || p.ToolCalls <= 0 || p.ToolResults <= 0 {
				t.Fatalf("a conversation with tool calls has every kind of message: %+v", p)
			}
			if !p.Exact || !p.FramingMeasured {
				t.Fatalf("once every piece is counted, by the engine or by the provider, the parts are exact and the framing is the provider's: exact %v, framing measured %v", p.Exact, p.FramingMeasured)
			}
		})
	}
}

func seedToolExchange(t *testing.T, sess *projectingSessions, sid string) {
	t.Helper()
	add := func(ev sessionstore.Event) {
		ev.SessionID, ev.AppID, ev.UserID = sid, "rt3-app", "u"
		if _, err := sess.AppendDurable(context.Background(), ev); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	add(sessionstore.Event{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{
		Role: "user", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: "ask the warehouse about order 4417"}}}})
	add(sessionstore.Event{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{
		Role: "assistant", Parts: []sessionstore.MessagePart{
			{Type: sessionstore.PartTypeText, Text: "I am asking the warehouse now."},
			{Type: sessionstore.PartTypeToolCall, ToolCall: &sessionstore.ToolCallSpec{ID: "c1", Name: "warehouse.status", Args: map[string]any{"order": 4417, "detail": "full"}}},
		}}})
	add(sessionstore.Event{Type: sessionstore.EventToolResult, Tool: &sessionstore.ToolPayload{
		CallID: "c1", Name: "warehouse.status",
		Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: strings.Repeat("order 4417 left the Lyon warehouse on Monday with 12 parcels ", 20)}}}})
}
