package server

import (
	"context"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/contextsvc"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

type measuringEngine struct {
	m     harness.ContextMeasure
	model string
}

func (measuringEngine) Run(context.Context, harness.TurnInput) (*harness.TurnResult, error) {
	return nil, nil
}

func (e *measuringEngine) MeasureContext(_, model string) (harness.ContextMeasure, bool) {
	e.model = model
	return e.m, true
}

// The context of a session is the engine's measure of its next request: the gauge shows it and the compaction at rest
// reads it, whatever the background count or the provider's count of an older request say.
func TestContextMeasure_TheEnginesMeasureIsTheGaugeAndTheTrigger(t *testing.T) {
	const window = 100_000
	for _, tc := range []struct {
		name     string
		measure  int
		compacts bool
	}{
		{"far below the trigger, the provider's older count far above", 20_000, false},
		{"above the trigger, the background count far below", 90_000, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bus := newCompactorTestBus(t)
			sid := "measure-" + tc.name[:3]
			seedWithApp(t, bus, sid, "app1", 12)
			if _, err := bus.AppendDurable(context.Background(), sessionstore.Event{Type: sessionstore.EventTokenUsage, SessionID: sid, AppID: "app1", UserID: "u",
				Cost: &sessionstore.CostPayload{TokensIn: 95_000, ContextTokens: 95_000}}); err != nil {
				t.Fatal(err)
			}
			apps := &fakeApps{app: &appmgr.RuntimeApp{Definition: &schema.AppDefinition{
				Agents: []schema.Agent{{Brain: schema.Brain{Provider: "fake", Model: "deepseek-chat", Context: &schema.ContextConfig{MaxTokens: window}}}},
			}}}
			eng := &measuringEngine{m: harness.ContextMeasure{Total: tc.measure, System: 1_000, Tools: 2_000, Messages: tc.measure - 3_000, Exact: true}}
			d := &Daemon{sessionStore: bus, logger: discardLog(), appMgr: apps, engine: eng,
				compactor: newContextCompactor(bus, apps, &fakeLLM{reply: "S"}, discardLog())}
			d.onContextRecomputed(contextsvc.Result{SessionID: sid, Total: 500, Model: "deepseek-chat"})
			if eng.model != "deepseek-chat" {
				t.Fatalf("the engine was asked for model %q", eng.model)
			}
			deadline := time.Now().Add(3 * time.Second)
			snap := mustSnap(t, bus, sid)
			for tc.compacts && snap.ContextCompaction == nil && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
				snap = mustSnap(t, bus, sid)
			}
			if !tc.compacts {
				time.Sleep(200 * time.Millisecond)
				snap = mustSnap(t, bus, sid)
				if snap.ContextTokens != tc.measure || !snap.ContextMeasured || snap.ContextSystemTokens != 1_000 || snap.ContextToolsTokens != 2_000 {
					t.Fatalf("the gauge is %d (measured %v, system %d, tools %d), want the engine's %d", snap.ContextTokens, snap.ContextMeasured, snap.ContextSystemTokens, snap.ContextToolsTokens, tc.measure)
				}
			}
			if got := snap.ContextCompaction != nil; got != tc.compacts {
				t.Fatalf("compacted %v, want %v", got, tc.compacts)
			}
		})
	}
}
