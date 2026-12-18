package server

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/contextsvc"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

// What a context is made of reaches the session, the view and the public stream as the engine measured it. The tool
// list stays out of the session's journal, and out of reach of a visitor or of anyone when the app hides its work.
func TestContextBreakdown_FromTheEnginesMeasureToEveryClient(t *testing.T) {
	parts := harness.ContextParts{
		Instructions: 1_000, Tools: 2_000, Summary: 400, Recalls: 300, User: 1_500, LastUser: 200, Assistant: 1_200,
		ToolCalls: 150, ToolResults: 3_000, Media: 85, Framing: 65, FramingMeasured: true, Exact: true,
		ToolList: []harness.ToolTokens{{Name: "crm.search", Tokens: 500}, {Name: "files.read", Tokens: 1_500}},
	}
	total := 1_000 + 2_000 + 400 + 300 + 1_500 + 1_200 + 150 + 3_000 + 85 + 65
	parts.Total = total
	for _, hides := range []bool{false, true} {
		bus := newCompactorTestBus(t)
		sid := "breakdown-shown"
		if hides {
			sid = "breakdown-hidden"
		}
		seedWithApp(t, bus, sid, "app1", 4)
		def := &schema.AppDefinition{Agents: []schema.Agent{{Brain: schema.Brain{Provider: "fake", Model: "deepseek-chat", Context: &schema.ContextConfig{MaxTokens: 100_000}}}}}
		if hides {
			def.UI = &schema.UIBlock{Features: map[string]bool{"show_work": false}}
		}
		apps := &fakeApps{app: &appmgr.RuntimeApp{Definition: def}}
		eng := &measuringEngine{m: harness.ContextMeasure{Total: total, System: 1_000, Tools: 2_000, Messages: total - 3_000, Exact: true, Parts: parts}}
		d := &Daemon{sessionStore: bus, logger: discardLog(), appMgr: apps, engine: eng, contextTracker: contextsvc.NewTracker()}
		d.onContextRecomputed(contextsvc.Result{SessionID: sid, Total: 500, Model: "deepseek-chat"})

		snap := mustSnap(t, bus, sid)
		b := snap.ContextBreakdown
		if b == nil || b.Instructions != 1_000 || b.Summary != 400 || b.Recalls != 300 || b.LastUser != 200 || b.ToolResults != 3_000 || b.Framing != 65 || !b.FramingMeasured || !b.Exact {
			t.Fatalf("the session keeps the engine's parts: %+v", b)
		}
		sum := b.Instructions + b.Tools + b.Summary + b.Recalls + b.User + b.Assistant + b.ToolCalls + b.ToolResults + b.Media + b.Framing
		if sum != snap.ContextTokens || b.Total != sum {
			t.Fatalf("the parts add up to %d, the context is %d", sum, snap.ContextTokens)
		}

		view, ok := d.contextTracker.Get(sid)
		if !ok || view.Breakdown == nil || len(view.Breakdown.ToolList) != 2 || view.Breakdown.ToolList[0].Name != "files.read" {
			t.Fatalf("the view lists every tool, heaviest first: %+v", view.Breakdown)
		}

		got := d.contextBreakdown(httptest.NewRequest("GET", "/", nil), snap)
		if got == nil || got.Tools != 2_000 {
			t.Fatalf("a session's context payload has its breakdown: %+v", got)
		}
		if hides != (len(got.ToolList) == 0) {
			t.Fatalf("hides its work %v, tools listed %d", hides, len(got.ToolList))
		}
		visitor := httptest.NewRequest("GET", "/", nil)
		visitor = visitor.WithContext(withClaims(context.Background(), &VerifierClaims{UserID: "eu_1", Raw: map[string]any{"token_use": "embed_user", "owner": "owner-1", "app": "app1"}}))
		if v := d.contextBreakdown(visitor, snap); v == nil || len(v.ToolList) != 0 || v.Tools != 2_000 {
			t.Fatalf("a visitor sees the parts and never the tools by name: %+v", v)
		}
	}
}

// The public stream sends a new measure as a context event, with what the context is made of.
func TestContextBreakdown_ThePublicStreamSendsEveryMeasure(t *testing.T) {
	bus := newCompactorTestBus(t)
	seedWithApp(t, bus, "stream-1", "app1", 2)
	apps := &fakeApps{app: &appmgr.RuntimeApp{Definition: &schema.AppDefinition{Agents: []schema.Agent{{Brain: schema.Brain{Provider: "fake", Model: "deepseek-chat", Context: &schema.ContextConfig{MaxTokens: 100_000}}}}}}}
	eng := &measuringEngine{m: harness.ContextMeasure{Total: 5_000, System: 1_000, Tools: 1_000, Messages: 3_000, Exact: true,
		Parts: harness.ContextParts{Instructions: 1_000, Tools: 1_000, User: 1_000, Assistant: 1_900, Framing: 100, Exact: true}}}
	d := &Daemon{sessionStore: bus, logger: discardLog(), appMgr: apps, engine: eng}
	seen := make(chan sessionstore.Event, 16)
	sub, err := bus.Subscribe("stream-1", func(ev sessionstore.Event) { seen <- ev })
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Cancel()
	d.onContextRecomputed(contextsvc.Result{SessionID: "stream-1", Total: 500, Model: "deepseek-chat"})

	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-seen:
			name, body, ok := v1PublicEvent(ev)
			if !ok || name != "context" {
				continue
			}
			if body["tokens"] != 5_000 || body["breakdown"] == nil {
				t.Fatalf("the context event carries the size and the parts: %v", body)
			}
			return
		case <-deadline:
			t.Fatal("no context event in the public stream")
		}
	}
}
