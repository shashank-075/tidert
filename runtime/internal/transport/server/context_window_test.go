package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/contextsvc"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func windowApp(appID string) *appmgr.RuntimeApp {
	return &appmgr.RuntimeApp{
		Meta: &appmgr.App{AppID: appID, Enabled: true},
		Definition: &schema.AppDefinition{
			App: schema.AppMeta{AppID: appID, Name: appID, Version: "1.0"},
			Agents: []schema.Agent{
				{ID: "main", Role: "assistant", Brain: schema.Brain{
					Provider: "openai", Model: "deepseek-v4-flash", Kind: "chat",
					Context: &schema.ContextConfig{MaxTokens: 1000000},
				}},
			},
			Runtime: &schema.RuntimeBlock{EntryAgent: "main"},
		},
	}
}

func setGatewayWindows(t *testing.T, m map[string]int) {
	t.Helper()
	gwCatalog.mu.Lock()
	gwCatalog.windows, gwCatalog.at = m, time.Now()
	gwCatalog.mu.Unlock()
	t.Cleanup(func() {
		gwCatalog.mu.Lock()
		gwCatalog.windows, gwCatalog.kinds, gwCatalog.at = nil, nil, time.Time{}
		gwCatalog.mu.Unlock()
	})
}

func TestSessionWindowBrain_FollowsSelectedModelAndGatewayWindow(t *testing.T) {
	const app = "win-app"
	d := &Daemon{appMgr: &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{app: windowApp(app)}}}
	snap := sessionstore.SessionSnapshot{
		AppID:          app,
		EntryAgent:     "main",
		ModelOverrides: map[string]string{"main": "mimo-v2.5"},
	}

	setGatewayWindows(t, nil)
	b := d.sessionWindowBrain(snap)
	if b.Model != "mimo-v2.5" {
		t.Fatalf("selected model not applied: got %q", b.Model)
	}
	if b.Context != nil && b.Context.MaxTokens != 0 {
		t.Fatalf("stale yaml window must not stick under unknown override, got %+v", b.Context)
	}
	if got := contextsvc.Resolve(snap, b).Window; got != 0 {
		t.Fatalf("unknown override without gateway → window 0, got %d", got)
	}

	setGatewayWindows(t, map[string]int{"mimo-v2.5": 262144})
	b = d.sessionWindowBrain(snap)
	if b.Context == nil || b.Context.MaxTokens != 262144 {
		t.Fatalf("gateway window did not win: %+v", b.Context)
	}
	if got := contextsvc.Resolve(snap, b).Window; got != 262144 {
		t.Fatalf("Resolve window = %d, want 262144", got)
	}
}

func TestSessionWindowBrain_NoOverrideKeepsConfiguredWindow(t *testing.T) {
	const app = "win-app2"
	d := &Daemon{appMgr: &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{app: windowApp(app)}}}
	snap := sessionstore.SessionSnapshot{AppID: app, EntryAgent: "main"}
	setGatewayWindows(t, nil)
	b := d.sessionWindowBrain(snap)
	if b.Model != "deepseek-v4-flash" {
		t.Fatalf("entry model wrong: %q", b.Model)
	}
	if b.Context == nil || b.Context.MaxTokens != 1000000 {
		t.Fatalf("configured window wrong: %+v", b.Context)
	}
}

func TestEnsureSessionModelWindow_PersistsGatewayWindow(t *testing.T) {
	const app = "win-bind"
	bus := newCompactorTestBus(t)
	d := &Daemon{
		appMgr:       &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{app: windowAppNoYAMLMax(app)}},
		sessionStore: bus,
		logger:       discardLog(),
	}
	sid := "s-bind"
	if _, err := bus.AppendDurable(context.Background(), sessionstore.Event{
		Type: sessionstore.EventSessionStarted, SessionID: sid, AppID: app, UserID: "u",
		Meta: &sessionstore.MetaPayload{EntryAgent: "main"},
	}); err != nil {
		t.Fatal(err)
	}
	setGatewayWindows(t, map[string]int{"deepseek-v4-flash": 262144})
	d.ensureSessionModelWindow(context.Background(), "u", app, sid, "")
	st, err := bus.State(sid)
	if err != nil || st == nil {
		t.Fatal(err)
	}
	if got := st.Snapshot().EntryModelWindow; got != 262144 {
		t.Fatalf("EntryModelWindow = %d, want 262144", got)
	}
	d.ensureSessionModelWindow(context.Background(), "u", app, sid, "")
	st, err = bus.State(sid)
	if err != nil || st == nil {
		t.Fatal(err)
	}
	if got := st.Snapshot().EntryModelWindow; got != 262144 {
		t.Fatalf("re-bind changed window: %d", got)
	}
}

func TestContextMessageBudget_UsesGatewayNotDefault(t *testing.T) {
	snap := sessionstore.SessionSnapshot{EntryModelWindow: 0}
	brain := schema.Brain{Model: "deepseek-v4-flash"}
	got := contextMessageBudget(nil, brain, snap, func(m string) int {
		if m == "deepseek-v4-flash" {
			return 262144
		}
		return 0
	})
	if got < 70000 || got > 80000 {
		t.Fatalf("budget follows the gateway window: 30%% of 262144 minus reserves ≈ 75k, got %d (a 32k default would give ~6.5k)", got)
	}
	unknown := contextMessageBudget(nil, brain, snap, func(string) int { return 0 })
	if unknown < 250000 {
		t.Fatalf("an unknown window must not fall back to an aggressive 32k budget, got %d", unknown)
	}
}

func windowAppNoYAMLMax(appID string) *appmgr.RuntimeApp {
	return &appmgr.RuntimeApp{
		Meta: &appmgr.App{AppID: appID, Enabled: true},
		Definition: &schema.AppDefinition{
			App: schema.AppMeta{AppID: appID, Name: appID, Version: "1.0"},
			Agents: []schema.Agent{
				{ID: "main", Role: "assistant", Brain: schema.Brain{
					Provider: "openai", Model: "deepseek-v4-flash", Kind: "chat",
				}},
			},
			Runtime: &schema.RuntimeBlock{EntryAgent: "main"},
		},
	}
}

// The bug this guards: a daemon whose gateway catalogue is cold knows no
// window for a gateway-served model, and the join path used to answer with
// silence. The client kept its zeroed baseline and told the user their
// context was empty on a session that was nearly full — it only healed once
// something else happened to warm the catalogue.
func TestWarmModelWindowFor_SaysUnknownRatherThanZero(t *testing.T) {
	d := &Daemon{}

	setGatewayWindows(t, nil)
	// No credential to ask with: unknown, and it must not claim otherwise.
	if d.warmModelWindowFor("", "mimo-v2.5") {
		t.Fatal("no user: must report unknown")
	}
	if d.warmModelWindowFor("anonymous", "mimo-v2.5") {
		t.Fatal("anonymous: must report unknown")
	}
	if d.warmModelWindowFor("u1", "") {
		t.Fatal("no model: must report unknown")
	}

	// Already in the catalogue: answered from cache, no credential needed and
	// no call made.
	setGatewayWindows(t, map[string]int{"mimo-v2.5": 262144})
	if !d.warmModelWindowFor("", "mimo-v2.5") {
		t.Fatal("known window must be reported without asking anyone")
	}
}

func TestContextTokensPayload_CarriesWindowKnown(t *testing.T) {
	// `window_known` is what lets a client tell "this window is 0" from "we
	// could not resolve it". It must survive the wire, including when false —
	// which is precisely the case worth transmitting.
	p := sessionstore.ContextTokensPayload{Total: 42_000}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(b), `"window_known":false`) {
		t.Fatalf("window_known dropped from the payload: %s", b)
	}
}

func TestResolve_UnknownGatewayWindowIsNotZeroPressure(t *testing.T) {
	const app = "win-app2"
	d := &Daemon{appMgr: &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{app: windowApp(app)}}}
	snap := sessionstore.SessionSnapshot{
		AppID:          app,
		EntryAgent:     "main",
		ModelOverrides: map[string]string{"main": "some-gateway-model"},
		ContextTokens:  120_000,
	}
	setGatewayWindows(t, nil)

	view := contextsvc.Resolve(snap, d.sessionWindowBrain(snap))
	if view.WindowKnown {
		t.Fatal("a window nobody could resolve must not be reported as known")
	}
	if view.Window != 0 {
		t.Fatalf("no window must stay 0, not a fabricated default: got %d", view.Window)
	}
	// The tokens are real even when the ceiling is not: the client needs them
	// to say "120k used, limit unknown" instead of drawing an empty gauge.
	if view.TokensUsed != 120_000 {
		t.Fatalf("token total lost: got %d", view.TokensUsed)
	}
}

// The catalogue is process-wide, so one warm serves every reader. What must
// hold is that a reader facing an unknown window asks rather than settling for
// zero — the emitters used to read the cache and never fill it.
func TestWarmModelWindowFor_IsIdempotentAndCheap(t *testing.T) {
	d := &Daemon{}
	setGatewayWindows(t, map[string]int{"m1": 128_000})

	for i := 0; i < 100; i++ {
		if !d.warmModelWindowFor("u1", "m1") {
			t.Fatal("a cached window must answer from cache, every time")
		}
	}
	// An unknown model with no credential must stay unknown rather than
	// borrow another model's window.
	if d.warmModelWindowFor("", "m2") {
		t.Fatal("m2 is not in the catalogue: must report unknown")
	}
}

func TestCompactionTriggerPoint_KeepsHeadroomOffTheCeiling(t *testing.T) {
	// Not a plain ratio: with the default ratio, a fixed buffer of 13,000 tokens, or a tenth of a smaller window, bites
	// first below 260k. A ratio an app declares is kept. A client recomputing "threshold × max" drifts on both sides.
	if got := contextsvc.CompactionTriggerPoint(1_000_000, 0.95); got != 950_000 {
		t.Fatalf("1M at 0.95: got %d want 950000", got)
	}
	if got := contextsvc.CompactionTriggerPoint(200_000, 0.95); got != 187_000 {
		t.Fatalf("200k at 0.95: got %d want 187000 (buffer wins)", got)
	}
	if got := contextsvc.CompactionTriggerPoint(48_000, 0.95); got != 43_200 {
		t.Fatalf("48k at 0.95: got %d want 43200 (a tenth of the window)", got)
	}
	if got := contextsvc.CompactionTriggerPoint(100_000, 0.8); got != 80_000 {
		t.Fatalf("100k at a declared 0.8: got %d want 80000", got)
	}
	if got := contextsvc.CompactionTriggerPoint(0, 0.95); got != 0 {
		t.Fatalf("no window: got %d want 0", got)
	}
	if got := contextsvc.CompactionTriggerPoint(1_000_000, 0); got != 0 {
		t.Fatalf("compaction off: got %d want 0", got)
	}
}
