package processor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/background/adapter"
	"github.com/tidert/tidert/runtime/internal/application/background/adapter/webhook"
	"github.com/tidert/tidert/runtime/internal/application/background/channels"
	"github.com/tidert/tidert/runtime/internal/application/background/daemonclient"
)

func TestManager_WebhookIngress(t *testing.T) {
	st := newStore(t)
	fd := &fakeDaemon{}
	client := daemonclient.New(fd.server(t).URL, "")

	wh := webhook.New([]webhook.Provider{{Name: "wh", Path: "/hook/x", Auth: "none"}})
	reg := adapter.NewRegistry()
	reg.Register(wh)
	mgr := NewManager(st, reg)

	if _, err := mgr.Arm(context.Background(), TriggerSpec{
		AppID: "demo", Provider: "wh", Adapter: "webhook", DefaultAgent: "main",
		Activation: channels.ActivationConfig{Message: "from {{event.payload.who}}", Session: channels.SessionPerEvent},
		Config:     map[string]any{"inbound_path": "/hook/x"},
	}); err != nil {
		t.Fatalf("arm: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = mgr.Start(ctx) }()

	h := mgr.Handler()
	if h == nil {
		t.Fatal("manager should expose an HTTP handler (webhook registered)")
	}

	var code int
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/hook/x", strings.NewReader(`{"who":"alice"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Delivery-Id", "d-1")
		h.ServeHTTP(rr, req)
		code = rr.Code
		if code == http.StatusAccepted {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if code != http.StatusAccepted {
		t.Fatalf("webhook ingress code = %d", code)
	}

	jobs, err := st.Claim(context.Background(), 1, 30_000_000_000)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("claim: %v n=%d", err, len(jobs))
	}
	if jobs[0].TriggerID == "" || jobs[0].AppID != "demo" {
		t.Fatalf("job not routed to trigger: %+v", jobs[0])
	}

	p := New(st, client, reg, nil, discard())
	if err := p.Process(context.Background(), jobs[0]); err != nil {
		t.Fatalf("process: %v", err)
	}
	if fd.creates != 1 {
		t.Fatalf("expected 1 daemon create, got %d", fd.creates)
	}
}

func TestManager_WebhookSameProviderNameDifferentPaths(t *testing.T) {
	st := newStore(t)
	wh := webhook.New(nil)
	reg := adapter.NewRegistry()
	reg.Register(wh)
	mgr := NewManager(st, reg)

	if _, err := mgr.Arm(context.Background(), TriggerSpec{
		AppID: "lead-triage", Provider: "inbox", Adapter: "webhook",
		Config:     map[string]any{"inbound_path": "/hook/leads"},
		Activation: channels.ActivationConfig{Message: "lead", Session: channels.SessionPerEvent},
	}); err != nil {
		t.Fatalf("arm lead: %v", err)
	}
	if _, err := mgr.Arm(context.Background(), TriggerSpec{
		AppID: "other-app", Provider: "inbox", Adapter: "webhook",
		Config:     map[string]any{"inbound_path": "/hook/support"},
		Activation: channels.ActivationConfig{Message: "case", Session: channels.SessionPerEvent},
	}); err != nil {
		t.Fatalf("arm support: %v", err)
	}

	// Register HTTP paths on the webhook adapter (Arm on manager does not
	// automatically wire adapter paths in this unit test).
	_ = wh.Arm(webhook.Provider{Name: "inbox", Path: "/hook/leads", Auth: "none"})
	_ = wh.Arm(webhook.Provider{Name: "inbox", Path: "/hook/support", Auth: "none"})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = mgr.Start(ctx) }()

	h := mgr.Handler()
	deadline := time.Now().Add(2 * time.Second)
	var code int
	for time.Now().Before(deadline) {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/hook/leads", strings.NewReader(`{"id":"L1"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Delivery-Id", "d-lead-1")
		h.ServeHTTP(rr, req)
		code = rr.Code
		if code == http.StatusAccepted {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if code != http.StatusAccepted {
		t.Fatalf("leads webhook code = %d", code)
	}

	jobs, err := st.Claim(context.Background(), 1, 30_000_000_000)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("claim: %v n=%d", err, len(jobs))
	}
	if jobs[0].AppID != "lead-triage" {
		t.Fatalf("expected lead-triage, got app_id=%q (provider-name collision regression)", jobs[0].AppID)
	}
}

func TestManager_UnknownProviderRejected(t *testing.T) {
	st := newStore(t)
	mgr := NewManager(st, adapter.NewRegistry())
	err := mgr.Sink()(context.Background(), adapter.Event{Provider: "ghost", DedupKey: "x"})
	if err == nil {
		t.Fatal("event for an unarmed provider must be rejected")
	}
}

func TestManager_ArmTestOnly_PersistsEnabledAndRoutable(t *testing.T) {
	st := newStore(t)
	mgr := NewManager(st, adapter.NewRegistry())

	id, err := mgr.ArmTestOnly(context.Background(), TriggerSpec{
		AppID: "demo", Provider: "morning-scan", Adapter: "cron",
		Activation: channels.ActivationConfig{Message: "go", Session: channels.SessionPerEvent},
	})
	if err != nil {
		t.Fatalf("ArmTestOnly: %v", err)
	}

	tr, err := st.GetTrigger(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTrigger: %v", err)
	}
	if !tr.Enabled {
		t.Fatal("a test-only trigger must persist Enabled:true - it arms for real, same as production")
	}
	if !tr.TestOnly {
		t.Fatal("a test-only trigger must persist TestOnly:true")
	}

	// Routing must still work so a manual fire can resolve app/trigger.
	if err := mgr.Sink()(context.Background(), adapter.Event{AppID: "demo", Provider: "morning-scan", DedupKey: "manual-1"}); err != nil {
		t.Fatalf("a test-only trigger must still route a manually fired event: %v", err)
	}
}

// ArmTestOnly must persist the row as enabled+test-only — it arms for real
// (same cron tick, same webhook route, same polling as production) so that
// testing an app actually proves something about how it'll behave once
// published; TestOnly is only a label for the UI's debug badge, never a
// behavior gate — while still binding the intake route so a manual fire can
// resolve it.
func TestManager_ArmTestOnly(t *testing.T) {
	st := newStore(t)
	mgr := NewManager(st, adapter.NewRegistry())

	id, err := mgr.ArmTestOnly(context.Background(), TriggerSpec{
		AppID: "demo", Provider: "cron-1", Adapter: "cron",
		Activation: channels.ActivationConfig{Message: "hi", Session: channels.SessionPerEvent},
	})
	if err != nil {
		t.Fatalf("ArmTestOnly: %v", err)
	}

	tr, err := st.GetTrigger(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTrigger: %v", err)
	}
	if !tr.Enabled {
		t.Fatal("a test-only trigger must be persisted enabled - it runs for real")
	}
	if !tr.TestOnly {
		t.Fatal("a test-only trigger must be flagged TestOnly")
	}

	// The intake route must still resolve: fireTrigger's manual path relies
	// on the trigger row existing, but any adapter delivering through the
	// Sink (e.g. a webhook replay) must also find the right app/trigger.
	if err := mgr.Sink()(context.Background(), adapter.Event{AppID: "demo", Provider: "cron-1", DedupKey: "d1"}); err != nil {
		t.Fatalf("sink should route to the test-only trigger's app: %v", err)
	}
}

func TestManager_NonWebhookSameProviderNameDifferentApps(t *testing.T) {
	st := newStore(t)
	mgr := NewManager(st, adapter.NewRegistry())

	if _, err := mgr.Arm(context.Background(), TriggerSpec{
		AppID: "app-a", Provider: "main", Adapter: "cron",
		Activation: channels.ActivationConfig{Message: "a", Session: channels.SessionPerEvent},
	}); err != nil {
		t.Fatalf("arm app-a: %v", err)
	}
	if _, err := mgr.Arm(context.Background(), TriggerSpec{
		AppID: "app-b", Provider: "main", Adapter: "cron",
		Activation: channels.ActivationConfig{Message: "b", Session: channels.SessionPerEvent},
	}); err != nil {
		t.Fatalf("arm app-b: %v", err)
	}

	if err := mgr.Sink()(context.Background(), adapter.Event{AppID: "app-a", Provider: "main", Adapter: "cron", DedupKey: "e1"}); err != nil {
		t.Fatalf("sink app-a: %v", err)
	}
	if err := mgr.Sink()(context.Background(), adapter.Event{AppID: "app-b", Provider: "main", Adapter: "cron", DedupKey: "e2"}); err != nil {
		t.Fatalf("sink app-b: %v", err)
	}

	jobs, err := st.Claim(context.Background(), 2, 30_000_000_000)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("claim: %v n=%d", err, len(jobs))
	}
	apps := map[string]bool{jobs[0].AppID: true, jobs[1].AppID: true}
	if !apps["app-a"] || !apps["app-b"] {
		t.Fatalf("two apps naming their cron provider identically must not steal each other's events, got %+v", jobs)
	}
}

// Re-arming (a redeploy or Studio's autosave pushing the app's YAML again)
// must not silently resurrect a trigger the user explicitly paused - only
// SetTriggerEnabled(true) (the actual "resume" action) may do that.
func TestManager_ReArmDoesNotResurrectAPausedTrigger(t *testing.T) {
	st := newStore(t)
	reg := adapter.NewRegistry()
	mgr := NewManager(st, reg)
	ctx := context.Background()

	spec := TriggerSpec{
		AppID: "demo", Provider: "daily", Adapter: "cron",
		Schedule:   "0 9 * * *",
		Activation: channels.ActivationConfig{Message: "go", Session: channels.SessionPerEvent},
	}

	id, err := mgr.Arm(ctx, spec)
	if err != nil {
		t.Fatalf("initial arm: %v", err)
	}
	tr, err := st.GetTrigger(ctx, id)
	if err != nil || !tr.Enabled {
		t.Fatalf("fresh trigger must start enabled: enabled=%v err=%v", tr.Enabled, err)
	}

	// User pauses it from the UI - exactly what SetTriggerEnabled(false) does.
	if _, err := st.SetTriggerEnabled(ctx, id, false); err != nil {
		t.Fatalf("pause: %v", err)
	}

	// A redeploy/autosave re-pushes the same trigger config.
	if _, err := mgr.Arm(ctx, spec); err != nil {
		t.Fatalf("re-arm: %v", err)
	}
	tr, err = st.GetTrigger(ctx, id)
	if err != nil {
		t.Fatalf("get after re-arm: %v", err)
	}
	if tr.Enabled {
		t.Fatalf("re-arming a paused trigger's config must not resurrect it, but Enabled=true")
	}

	// The explicit resume action still works.
	if _, err := st.SetTriggerEnabled(ctx, id, true); err != nil {
		t.Fatalf("resume: %v", err)
	}
	tr, err = st.GetTrigger(ctx, id)
	if err != nil || !tr.Enabled {
		t.Fatalf("explicit resume must re-enable: enabled=%v err=%v", tr.Enabled, err)
	}
}

func TestManager_ReArmKeepsADisabledAppsTriggersPaused(t *testing.T) {
	st := newStore(t)
	mgr := NewManager(st, adapter.NewRegistry())
	ctx := context.Background()
	spec := TriggerSpec{
		AppID: "demo", Provider: "daily", Adapter: "cron", Schedule: "0 9 * * *",
		Activation: channels.ActivationConfig{Message: "go", Session: channels.SessionPerEvent},
	}
	id, err := mgr.Arm(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetAppPaused(ctx, "demo", true); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Arm(ctx, spec); err != nil {
		t.Fatal(err)
	}
	tr, _ := st.GetTrigger(ctx, id)
	if !tr.AppPaused || !tr.Enabled {
		t.Fatalf("a redeploy of a disabled app keeps its trigger paused, and the user's own switch on: %+v", tr)
	}
}
