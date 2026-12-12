package server

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

type recordingLLM struct {
	mu   sync.Mutex
	reqs []llm.ChatRequest
}

func (r *recordingLLM) Chat(_ context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, *req)
	r.mu.Unlock()
	return &llm.ChatResponse{Content: "KEY FACTS: summary of the range."}, nil
}

func appsWithSummaryBrain() *fakeApps {
	return &fakeApps{app: &appmgr.RuntimeApp{Definition: &schema.AppDefinition{
		Agents: []schema.Agent{{Brain: schema.Brain{Provider: "fake", Model: "expensive-model",
			Context: &schema.ContextConfig{SummaryBrain: &schema.Brain{Provider: "fake", Model: "cheap-summary-model"}}}}},
	}}}
}

func TestSummaryRequests_UseTheSummaryBrainAndAreNeverCached(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "summary-requests"
	for i := 1; i <= 12; i++ {
		role, typ := "user", sessionstore.EventUserMessage
		if i%2 == 0 {
			role, typ = "assistant", sessionstore.EventAssistantMessage
		}
		if _, err := bus.AppendDurable(context.Background(), sessionstore.Event{Type: typ, SessionID: sid, AppID: "app1",
			Message: &sessionstore.MessagePayload{Role: role, Content: strings.Repeat("the order ships on Tuesday from gate B. ", 50)}}); err != nil {
			t.Fatal(err)
		}
	}
	rec := &recordingLLM{}
	c := newContextCompactor(bus, appsWithSummaryBrain(), rec, discardLog())
	c.modelWindow = func(string) int { return 10_000 }
	d := &Daemon{sessionStore: bus, logger: discardLog(), compactor: c}
	if _, _, err := d.treeSummarize(context.Background(), sid, "", "system", "user", 200); err != nil {
		t.Fatal(err)
	}
	if err := c.CompactSession(context.Background(), sid, "summarize", 2); err != nil {
		t.Fatal(err)
	}
	if len(rec.reqs) != 2 {
		t.Fatalf("%d model calls, want 2 (a tree node, a compaction summary)", len(rec.reqs))
	}
	for i, req := range rec.reqs {
		if req.Model != "cheap-summary-model" {
			t.Errorf("call %d used %q; summaries and tree nodes must use the app's summary_brain", i, req.Model)
		}
		if !req.OneShot {
			t.Errorf("call %d may be written to the prompt cache, although it is read only once", i)
		}
	}
}
