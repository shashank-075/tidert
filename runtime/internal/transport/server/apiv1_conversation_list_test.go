package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1Conversations_AreListedNewestFirstPageByPageAndDeleted(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths
	x.d.appMgr = skillApps{&fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"shop": {Definition: &schema.AppDefinition{}}}}}

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)
	_, minted := x.do(t, "POST", "/v1/users/claire/token", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	auth := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}
	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "claire")
	owner := embedUserPrefix + u.ID
	for _, sid := range []string{"conv-list-old", "conv-list-new"} {
		if _, err := bus.AppendDurable(context.Background(), sessionstore.Event{Type: sessionstore.EventSessionStarted, SessionID: sid, AppID: "shop", UserID: owner}); err != nil {
			t.Fatal(err)
		}
	}
	sessions := []map[string]any{
		{"session_id": "conv-list-old", "title": "Opening hours", "updated_at": "2026-12-01T10:00:00Z"},
		{"session_id": "conv-list-new", "title": "Friday night", "updated_at": "2026-12-20T10:00:00Z"},
	}
	deleted := ""
	inner := chi.NewRouter()
	inner.Get("/api/apps", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"apps": []map[string]any{{"app_id": "shop", "name": "Shop", "enabled": true}}})
	})
	inner.Get("/api/apps/shop/sessions", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
	})
	inner.Get("/api/apps/shop/sessions/search", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"results": []map[string]any{}})
	})
	inner.Delete("/api/apps/shop/sessions/{sid}", func(w http.ResponseWriter, r *http.Request) {
		deleted = chi.URLParam(r, "sid")
		writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
	})
	x.d.v1Handler = inner

	rec, page := x.do(t, "GET", "/v1/conversations?limit=1", auth, "")
	data, _ := page["data"].([]any)
	if rec.Code != http.StatusOK || len(data) != 1 || data[0].(map[string]any)["id"] != "conv-list-new" || page["next_cursor"] != "1" {
		t.Fatalf("first page: %d %v", rec.Code, page)
	}
	first := data[0].(map[string]any)
	if first["agent"] != "shop" || first["title"] != "Friday night" || first["status"] != "idle" || first["updated_at"] != "2026-12-20T10:00:00Z" {
		t.Errorf("a row says less than the docs promise: %v", first)
	}
	_, page = x.do(t, "GET", "/v1/conversations?limit=1&cursor=1", auth, "")
	data, _ = page["data"].([]any)
	if len(data) != 1 || data[0].(map[string]any)["id"] != "conv-list-old" || page["next_cursor"] != nil {
		t.Fatalf("last page: %v", page)
	}
	_, page = x.do(t, "GET", "/v1/conversations?q=OPENING&agent=shop", auth, "")
	if data, _ = page["data"].([]any); len(data) != 1 || data[0].(map[string]any)["id"] != "conv-list-old" {
		t.Fatalf("a title search, case ignored: %v", page)
	}
	if rec, out := x.do(t, "GET", "/v1/conversations?limit=500", auth, ""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a limit above 100: %d %v", rec.Code, out)
	}

	rec, out := x.do(t, "DELETE", "/v1/conversations/conv-list-old", auth, "")
	if rec.Code != http.StatusOK || out["id"] != "conv-list-old" || out["deleted"] != true || deleted != "conv-list-old" {
		t.Fatalf("delete: %d %v (reached %q)", rec.Code, out, deleted)
	}
}
