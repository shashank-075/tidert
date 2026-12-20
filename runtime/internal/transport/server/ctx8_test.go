package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

type fakeLLM struct {
	calls       int32
	reply       string
	err         error
	sleep       time.Duration
	panicOnCall bool
}

func (f *fakeLLM) Chat(ctx context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	atomic.AddInt32(&f.calls, 1)
	if f.panicOnCall {
		panic("CTX-8 VIOLATION: the summary LLM was called on the turn loop")
	}
	if f.sleep > 0 {
		select {
		case <-time.After(f.sleep):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.err != nil {
		return nil, f.err
	}
	return &llm.ChatResponse{Content: f.reply}, nil
}

func (f *fakeLLM) callCount() int32 { return atomic.LoadInt32(&f.calls) }

type fakeApps struct {
	appmgr.Manager
	app *appmgr.RuntimeApp
}

func (f *fakeApps) Get(context.Context, string) (*appmgr.RuntimeApp, error) { return f.app, nil }

func appsWithBrain() *fakeApps {
	return &fakeApps{app: &appmgr.RuntimeApp{
		Definition: &schema.AppDefinition{
			Agents: []schema.Agent{{Brain: schema.Brain{Provider: "fake", Model: "fake-1"}}},
		},
	}}
}

// appsNearCompaction is appsWithBrain with a window the seeded sessions sit
// close to, so the background maintainer prepares their summary.
func appsNearCompaction() *fakeApps {
	return &fakeApps{app: &appmgr.RuntimeApp{
		Definition: &schema.AppDefinition{
			Agents: []schema.Agent{{Brain: schema.Brain{Provider: "fake", Model: "fake-1", Context: &schema.ContextConfig{MaxTokens: ctx8MessageTokens}}}},
		},
	}}
}

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

const ctx8MessageTokens = 120000

func seedWithApp(t *testing.T, bus *sessionstore.Bus, sid, appID string, n int) {
	t.Helper()
	ctx := context.Background()
	var seqs []uint64
	for i := 1; i <= n; i++ {
		role := "user"
		if i%2 == 0 {
			role = "assistant"
		}
		seq, err := bus.AppendDurable(ctx, sessionstore.Event{
			Type:      sessionstore.EventUserMessage,
			SessionID: sid,
			AppID:     appID,
			Message:   &sessionstore.MessagePayload{Role: role, Content: fmt.Sprintf("message number %d body text", i)},
		})
		if err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
		seqs = append(seqs, seq)
	}
	for _, seq := range seqs {
		if _, err := bus.AppendDurable(ctx, sessionstore.Event{
			Type:      sessionstore.EventMessageTokens,
			SessionID: sid,
			MsgTokens: &sessionstore.MessageTokensPayload{Seq: seq, Tokens: ctx8MessageTokens},
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func injectPrepared(t *testing.T, bus *sessionstore.Bus, sid, summary string, coversSeq uint64) {
	t.Helper()
	if _, err := bus.AppendDurable(context.Background(), sessionstore.Event{
		Type:       sessionstore.EventContextSummaryPrepared,
		SessionID:  sid,
		CtxSummary: &sessionstore.ContextSummaryPayload{Summary: summary, CoversSeq: coversSeq},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCTX8_GateSummarizesInlineWhenNoPrepared(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "ctx8-inline"
	seedWithApp(t, bus, sid, "app1", 12)

	llm := &fakeLLM{reply: "INLINE-SUMMARY"}
	c := newContextCompactor(bus, appsWithBrain(), llm, discardLog())
	c.nonBlocking = true

	if err := c.CompactSession(context.Background(), sid, "summarize", 2); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	if n := llm.callCount(); n != 1 {
		t.Fatalf("summary LLM called %d times — want exactly 1 (inline summarize when no prepared summary)", n)
	}
	snap := mustSnap(t, bus, sid)
	if snap.ContextCompaction == nil {
		t.Fatal("no compaction marker — gate did not compact")
	}
	if snap.ContextCompaction.Strategy != "summarize" {
		t.Errorf("strategy = %q, want summarize (inline, facts preserved — never a lossy truncate)", snap.ContextCompaction.Strategy)
	}
}

func TestCTX8_AppliesPreparedSummaryInstantly(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "ctx8-prep"
	seedWithApp(t, bus, sid, "app1", 12)
	injectPrepared(t, bus, sid, "PREPARED-HIGH-FIDELITY", 8)

	llm := &fakeLLM{panicOnCall: true}
	c := newContextCompactor(bus, nil, llm, discardLog())
	c.nonBlocking = true

	if err := c.CompactSession(context.Background(), sid, "summarize", 2); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	if n := llm.callCount(); n != 0 {
		t.Fatalf("LLM called %d times — applying a prepared summary must not call it", n)
	}
	snap := mustSnap(t, bus, sid)
	if snap.ContextCompaction == nil {
		t.Fatal("no compaction marker")
	}
	if snap.ContextCompaction.Strategy != "summarize" {
		t.Errorf("strategy = %q, want summarize (prepared applied)", snap.ContextCompaction.Strategy)
	}
	if snap.ContextCompaction.CutoffSeq != 8 {
		t.Errorf("cutoff = %d, want 8 (prepared CoversSeq)", snap.ContextCompaction.CutoffSeq)
	}
	if snap.ContextCompaction.Summary != "PREPARED-HIGH-FIDELITY" {
		t.Errorf("summary = %q, want the prepared high-fidelity one", snap.ContextCompaction.Summary)
	}
	if snap.PreparedSummary != nil {
		t.Errorf("prepared summary not cleared after consume: %+v", snap.PreparedSummary)
	}
}

func TestCTX8_FlagOffCallsLLMLegacy(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "ctx8-legacy"
	seedWithApp(t, bus, sid, "app1", 12)

	llm := &fakeLLM{reply: "LEGACY-SUMMARY"}
	c := newContextCompactor(bus, appsWithBrain(), llm, discardLog())
	c.nonBlocking = false

	if err := c.CompactSession(context.Background(), sid, "summarize", 2); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	if llm.callCount() == 0 {
		t.Fatal("legacy mode (flag off) must call the summary LLM inline")
	}
	snap := mustSnap(t, bus, sid)
	if snap.ContextCompaction == nil || snap.ContextCompaction.Strategy != "summarize" {
		t.Errorf("legacy summarize did not record a summarize marker: %+v", snap.ContextCompaction)
	}
}

func TestCTX8_PromotesKeyFactsToWorkingMemory(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "ctx8-promote"
	seedWithApp(t, bus, sid, "app1", 12)

	llm := &fakeLLM{reply: "KEY FACTS:\n- Codename: ORCHID-9\n- Rate limit: 47 rpm\n\nMISSION: build it."}
	c := newContextCompactor(bus, appsWithBrain(), llm, discardLog())

	if err := c.CompactSession(context.Background(), sid, "summarize", 2); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	facts := strings.Join(mustSnap(t, bus, sid).Facts, " | ")
	if !strings.Contains(facts, "ORCHID-9") || !strings.Contains(facts, "47") {
		t.Errorf("KEY FACTS were not promoted to working memory (snap.Facts): %q", facts)
	}
}

func TestCTX8_MaintainerPreparesRealSummary(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "ctx8-maint"
	seedWithApp(t, bus, sid, "app1", 12)

	llm := &fakeLLM{reply: "BG-SUMMARY-TEXT"}
	c := newContextCompactor(bus, appsNearCompaction(), llm, discardLog())
	m := newSummaryMaintainer(bus, c, llm, discardLog())

	m.prepare(sid)

	if llm.callCount() == 0 {
		t.Fatal("maintainer must call the LLM to produce the summary (off the loop)")
	}
	snap := mustSnap(t, bus, sid)
	if snap.PreparedSummary == nil {
		t.Fatal("no prepared summary after maintainer.prepare")
	}
	if !strings.Contains(snap.PreparedSummary.Summary, "BG-SUMMARY-TEXT") {
		t.Errorf("prepared summary = %q, want it to contain the LLM output", snap.PreparedSummary.Summary)
	}
	if snap.PreparedSummary.CoversSeq == 0 {
		t.Error("prepared CoversSeq not set")
	}
}

func TestCTX8_MaintainerNoPrepareOnLLMFailure(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "ctx8-maint-fail"
	seedWithApp(t, bus, sid, "app1", 12)

	llm := &fakeLLM{err: errors.New("provider down")}
	c := newContextCompactor(bus, appsNearCompaction(), llm, discardLog())
	m := newSummaryMaintainer(bus, c, llm, discardLog())

	m.prepare(sid)
	if snap := mustSnap(t, bus, sid); snap.PreparedSummary != nil {
		t.Errorf("LLM failure must not prepare a candidate, got %+v", snap.PreparedSummary)
	}
}

func TestCTX8_MaintainerHysteresis(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "ctx8-hyst"
	seedWithApp(t, bus, sid, "app1", 12)

	llm := &fakeLLM{reply: "S"}
	c := newContextCompactor(bus, appsNearCompaction(), llm, discardLog())
	m := newSummaryMaintainer(bus, c, llm, discardLog())

	m.prepare(sid)
	first := llm.callCount()
	if first == 0 {
		t.Fatal("first prepare did not call the LLM")
	}
	m.prepare(sid)
	if got := llm.callCount(); got != first {
		t.Errorf("maintainer re-summarised the same region (no hysteresis): %d → %d calls", first, got)
	}
}

func TestCTX8_EndToEndPrepareThenApply(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "ctx8-e2e"
	seedWithApp(t, bus, sid, "app1", 14)

	llm := &fakeLLM{reply: "E2E-SUMMARY"}
	c := newContextCompactor(bus, appsNearCompaction(), llm, discardLog())
	c.nonBlocking = true
	m := newSummaryMaintainer(bus, c, llm, discardLog())

	m.prepare(sid)
	afterPrepare := llm.callCount()

	if err := c.CompactSession(context.Background(), sid, "summarize", 4); err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	if got := llm.callCount(); got != afterPrepare {
		t.Errorf("the gate made an extra LLM call (%d → %d) — it must apply the prepared one", afterPrepare, got)
	}
	snap := mustSnap(t, bus, sid)
	if snap.ContextCompaction == nil || snap.ContextCompaction.Strategy != "summarize" {
		t.Fatalf("gate did not apply the prepared summary: %+v", snap.ContextCompaction)
	}
	if !strings.Contains(snap.ContextCompaction.Summary, "E2E-SUMMARY") {
		t.Errorf("applied summary = %q, want the prepared high-fidelity one", snap.ContextCompaction.Summary)
	}
}

func TestCTX8_MaintainerWaitsUntilCompactionIsNear(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "ctx8-far"
	seedWithApp(t, bus, sid, "app1", 12)

	far := &fakeApps{app: &appmgr.RuntimeApp{Definition: &schema.AppDefinition{
		Agents: []schema.Agent{{Brain: schema.Brain{Provider: "fake", Model: "fake-1", Context: &schema.ContextConfig{MaxTokens: 100 * 12 * ctx8MessageTokens}}}},
	}}}
	llm := &fakeLLM{reply: "S"}
	c := newContextCompactor(bus, far, llm, discardLog())
	newSummaryMaintainer(bus, c, llm, discardLog()).prepare(sid)
	if n := llm.callCount(); n != 0 {
		t.Errorf("a context far from its compaction point costs no summary call, got %d", n)
	}

	unknown := newContextCompactor(bus, appsWithBrain(), llm, discardLog())
	newSummaryMaintainer(bus, unknown, llm, discardLog()).prepare(sid)
	if n := llm.callCount(); n != 0 {
		t.Errorf("with no known window nothing is prepared, got %d calls", n)
	}
}

// Production 15/12: summaries were prepared after almost every turn, because the runtime's own estimate of the context
// (a byte for a token where it had no tokenizer) said it was near its compaction point. The provider's count decides.
func TestCTX8_TheProvidersCountDecidesWhetherCompactionIsNear(t *testing.T) {
	bus := newCompactorTestBus(t)
	sid := "ctx8-provider"
	seedWithApp(t, bus, sid, "app1", 12)
	window := 100 * 12 * ctx8MessageTokens
	add := func(ev sessionstore.Event) {
		ev.SessionID, ev.AppID, ev.UserID = sid, "app1", "u"
		if _, err := bus.AppendDurable(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	add(sessionstore.Event{Type: sessionstore.EventTokenUsage, Cost: &sessionstore.CostPayload{TokensIn: int64(window / 10), ContextTokens: int64(window / 10)}})
	add(sessionstore.Event{Type: sessionstore.EventContextTokens, CtxTokens: &sessionstore.ContextTokensPayload{Total: window}})
	apps := &fakeApps{app: &appmgr.RuntimeApp{Definition: &schema.AppDefinition{
		Agents: []schema.Agent{{Brain: schema.Brain{Provider: "fake", Model: "fake-1", Context: &schema.ContextConfig{MaxTokens: window}}}},
	}}}
	llm := &fakeLLM{reply: "S"}
	m := newSummaryMaintainer(bus, newContextCompactor(bus, apps, llm, discardLog()), llm, discardLog())
	if m.near(sid) {
		t.Fatal("the provider counted a tenth of the window: compaction is not near")
	}
	m.prepare(sid)
	if n := llm.callCount(); n != 0 {
		t.Errorf("no summary is prepared far from compaction, got %d calls", n)
	}
}
