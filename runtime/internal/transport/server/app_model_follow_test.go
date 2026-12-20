package server

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func followApp(appID, model string, follows bool) *appmgr.RuntimeApp {
	a := windowAppNoYAMLMax(appID)
	a.Definition.Agents[0].Brain.Model = model
	a.Definition.Runtime = &schema.RuntimeBlock{EntryAgent: "main", ModelFollowsApp: follows}
	return a
}

func pinnedSession(t *testing.T, bus *sessionstore.Bus, sid, appID, model string) {
	t.Helper()
	ctx := context.Background()
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventSessionStarted, SessionID: sid, AppID: appID, UserID: "u", Meta: &sessionstore.MetaPayload{EntryAgent: "main"}},
		{Type: sessionstore.EventModelChanged, SessionID: sid, AppID: appID, UserID: "u", Meta: &sessionstore.MetaPayload{Model: model, AgentID: "main", MaxContextTokens: 128000, MaxOutputTokens: 4000}},
	} {
		if _, err := bus.AppendDurable(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFollowAppModel_ASessionPinnedToAnOldModelRunsOnTheAppsModel(t *testing.T) {
	bus := newCompactorTestBus(t)
	d := &Daemon{appMgr: &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"acme": followApp("acme", "kimi-k2.7-code", true)}}, sessionStore: bus, logger: discardLog()}
	setGatewayWindows(t, map[string]int{"kimi-k2.7-code": 262144, "kimi-k2.6": 256000})
	pinnedSession(t, bus, "s1", "acme", "kimi-k2.6")

	d.followAppModel(context.Background(), "u", "acme", "s1", "")
	d.ensureSessionModelWindow(context.Background(), "u", "acme", "s1", "")

	st, _ := bus.State("s1")
	snap := st.Snapshot()
	if snap.ModelOverrides["main"] != "" || snap.OutputTokenOverrides["main"] != 0 {
		t.Fatalf("the old model is gone, the session runs on the app's model: %v %v", snap.ModelOverrides, snap.OutputTokenOverrides)
	}
	if snap.EntryModelWindow != 262144 {
		t.Fatalf("the window is the app model's: %d", snap.EntryModelWindow)
	}
	seq := st.Snapshot().LastSeq
	d.followAppModel(context.Background(), "u", "acme", "s1", "")
	if st2, _ := bus.State("s1"); st2.Snapshot().LastSeq != seq {
		t.Fatal("once on the app's model, nothing more is written")
	}
}

// A message posted in a session that started on an earlier model runs on the app's model. A product with one long
// session per user moves to a new model at each user's next message, and never waits for a new session.
func TestFollowAppModel_AMessageInAnOldSessionRunsOnTheAppsModel(t *testing.T) {
	for _, tc := range []struct {
		name    string
		follows bool
		want    string
	}{
		{"the app asks to follow its model", true, ""},
		{"the app keeps each session's own model", false, "kimi-k2.6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAPIHarness(t)
			app := followApp("app-1", "kimi-k2.7-code", tc.follows)
			app.Meta = &appmgr.App{AppID: "app-1", Enabled: true, OwnerUserID: "user-A", LegacyPublic: true}
			h.daemon.appMgr = &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"app-1": app}}
			setGatewayWindows(t, map[string]int{"kimi-k2.7-code": 262144, "kimi-k2.6": 256000})
			runner := newFakeRunner()
			h.daemon.engine = runner

			_, body := h.do(t, "POST", "/api/apps/app-1/sessions", "user-A", `{}`)
			var created map[string]any
			decodeBody(t, body, &created)
			sid := created["session_id"].(string)
			if _, err := h.daemon.sessionStore.AppendDurable(context.Background(), sessionstore.Event{
				Type: sessionstore.EventModelChanged, SessionID: sid, AppID: "app-1", UserID: "user-A",
				Meta: &sessionstore.MetaPayload{Model: "kimi-k2.6", AgentID: "main", MaxContextTokens: 256000},
			}); err != nil {
				t.Fatal(err)
			}

			if code, body := h.do(t, "POST", "/api/apps/app-1/sessions/"+sid+"/messages", "user-A", `{"content":"hello"}`); code != http.StatusCreated {
				t.Fatalf("post: %d %s", code, body)
			}
			runner.waitCalled(t, 2*time.Second)
			st, err := h.daemon.sessionStore.State(sid)
			if err != nil {
				t.Fatal(err)
			}
			if got := st.Snapshot().ModelOverrides["main"]; got != tc.want {
				t.Fatalf("the turn ran with the session's model set to %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFollowAppModel_AppsWithoutTheSettingAreUntouched(t *testing.T) {
	bus := newCompactorTestBus(t)
	app := followApp("studio", "deepseek-v4-flash", false)
	noRuntime := followApp("bare", "deepseek-v4-flash", false)
	noRuntime.Definition.Runtime = nil
	d := &Daemon{appMgr: &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"studio": app, "bare": noRuntime}}, sessionStore: bus, logger: discardLog()}
	setGatewayWindows(t, map[string]int{"deepseek-v4-flash": 262144, "gpt-x": 128000})
	pinnedSession(t, bus, "s2", "studio", "gpt-x")
	pinnedSession(t, bus, "s3", "bare", "gpt-x")
	before, _ := bus.State("s2")
	seq := before.Snapshot().LastSeq

	d.followAppModel(context.Background(), "u", "studio", "s2", "")
	d.followAppModel(context.Background(), "u", "bare", "s3", "")

	st, _ := bus.State("s2")
	if st.Snapshot().LastSeq != seq || st.Snapshot().ModelOverrides["main"] != "gpt-x" {
		t.Fatal("a model the user chose stays exactly as it was when the app does not ask to follow its model")
	}
	if st3, _ := bus.State("s3"); st3.Snapshot().ModelOverrides["main"] != "gpt-x" {
		t.Fatal("an app with no runtime block is untouched and never panics")
	}
}

// Recording a session's context window must never pin its model: an app that changes its model, without
// model_follows_app, still moves every session that never chose a model (a product with one long session per user
// stayed on its old model: every turn after the switch ran on the previous one).
func TestEnsureSessionModelWindow_RecordingTheWindowDoesNotPinTheModel(t *testing.T) {
	bus := newCompactorTestBus(t)
	app := followApp("acme", "model-a", false)
	d := &Daemon{appMgr: &fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"acme": app}}, sessionStore: bus, logger: discardLog()}
	setGatewayWindows(t, map[string]int{"model-a": 128000, "model-b": 256000})
	if _, err := bus.AppendDurable(context.Background(), sessionstore.Event{Type: sessionstore.EventSessionStarted, SessionID: "s1", AppID: "acme", UserID: "u", Meta: &sessionstore.MetaPayload{EntryAgent: "main"}}); err != nil {
		t.Fatal(err)
	}

	d.ensureSessionModelWindow(context.Background(), "u", "acme", "s1", "")
	st, _ := bus.State("s1")
	if snap := st.Snapshot(); snap.EntryModelWindow != 128000 || snap.ModelOverrides["main"] != "" {
		t.Fatalf("the window is recorded and no model is pinned: window %d, overrides %v", snap.EntryModelWindow, snap.ModelOverrides)
	}

	app.Definition.Agents[0].Brain.Model = "model-b"
	_, brain := resolveEntryAgent(app.Definition, "main")
	if got := st.Snapshot().ModelOverrides["main"]; got != "" || brain.Model != "model-b" {
		t.Fatalf("the session runs on the app's new model: override %q, app model %q", got, brain.Model)
	}
}
