package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/background/store"
)

func TestOps_ADisabledAppsTriggersStopAndComeBackAsTheyWere(t *testing.T) {
	st := opsStore(t)
	ctx := context.Background()
	cfg := func(p string) string {
		return `{"app_id":"app","provider":"` + p + `","adapter":"cron","schedule":"* * * * *","activation":{"Agent":"main","Session":"per_event"}}`
	}
	_ = st.UpsertTrigger(ctx, &store.Trigger{ID: "daily", AppID: "app", Provider: "daily", Adapter: "cron", Enabled: true, ConfigJSON: cfg("daily")})
	_ = st.UpsertTrigger(ctx, &store.Trigger{ID: "weekly", AppID: "app", Provider: "weekly", Adapter: "cron", Enabled: false, ConfigJSON: cfg("weekly")})
	_ = st.UpsertTrigger(ctx, &store.Trigger{ID: "other", AppID: "other", Provider: "x", Adapter: "cron", Enabled: true, ConfigJSON: cfg("x")})

	var disarmed, rearmed []string
	disarm := func(_ context.Context, tr store.Trigger) (bool, error) {
		disarmed = append(disarmed, tr.ID)
		return true, nil
	}
	rearm := func(_ context.Context, req CreateTriggerRequest) (store.Trigger, error) {
		rearmed = append(rearmed, req.Provider)
		return store.Trigger{}, nil
	}
	srv := httptest.NewServer(http.StripPrefix("/ops", opsRoutes(st, OpsConfig{Rearm: rearm, Disarm: disarm})))
	t.Cleanup(srv.Close)

	if code, body := post(t, srv.URL+"/ops/triggers/pause?app=app", ""); code != 200 {
		t.Fatalf("pause: %d %v", code, body)
	}
	if len(disarmed) != 1 || disarmed[0] != "daily" {
		t.Fatalf("only the app's running trigger stops: %v", disarmed)
	}
	if _, body := get(t, srv.URL+"/ops/triggers?app=app", ""); !viewPaused(body, "daily") {
		t.Fatalf("the listing says the app paused it: %v", body)
	}
	live, _ := st.AllTriggers(ctx, "", true)
	if len(live) != 1 || live[0].ID != "other" {
		t.Fatalf("a restart of the service must not arm a paused app's triggers again: %+v", live)
	}

	if code, body := post(t, srv.URL+"/ops/triggers/resume?app=app", ""); code != 200 {
		t.Fatalf("resume: %d %v", code, body)
	}
	if len(rearmed) != 1 || rearmed[0] != "daily" {
		t.Fatalf("the trigger the user paused stays paused, the other comes back: %v", rearmed)
	}
	live, _ = st.AllTriggers(ctx, "app", true)
	if len(live) != 1 || live[0].ID != "daily" {
		t.Fatalf("after resume: %+v", live)
	}
}

func viewPaused(body map[string]any, id string) bool {
	list, _ := body["triggers"].([]any)
	for _, x := range list {
		v, _ := x.(map[string]any)
		if v["id"] == id {
			return v["app_paused"] == true
		}
	}
	return false
}
