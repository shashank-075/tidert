package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1ConversationOps_AnswerWhatTheSpecSays(t *testing.T) {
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
	ctx := context.Background()
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventSessionStarted, SessionID: "conv-ops", AppID: "shop", UserID: owner},
		{Type: sessionstore.EventSessionStarted, SessionID: "conv-ops-copy", AppID: "shop", UserID: owner},
		{Type: sessionstore.EventMemoryRemember, SessionID: "conv-ops", Memory: &sessionstore.MemoryPayload{Key: "city", Value: "Lyon"}},
		{Type: sessionstore.EventMemoryFactAdded, SessionID: "conv-ops", Memory: &sessionstore.MemoryPayload{Fact: "Prefers trains"}},
		{Type: sessionstore.EventMessageQueued, SessionID: "conv-ops", Queue: &sessionstore.QueuePayload{ID: "q-1", Message: "and the return?"}},
		{Type: sessionstore.EventBackgroundTask, SessionID: "conv-ops", Background: &sessionstore.BackgroundTaskPayload{TaskID: "task-1", Tool: "bash", Label: "npm test", State: "running"}},
	} {
		if _, err := bus.AppendDurable(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}

	inner := chi.NewRouter()
	inner.Delete("/api/apps/shop/sessions/conv-ops/queue/q-1", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "removed"})
	})
	inner.Post("/api/apps/shop/sessions/conv-ops/tasks/task-1/cancel", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "cancelled"})
	})
	inner.Get("/api/apps/shop/sessions/conv-ops/export", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"content": "# Trip", "format": "markdown", "filename": "shop_convops.md", "turns": 1, "message_count": 2})
	})
	inner.Post("/api/apps/shop/sessions/conv-ops/compact", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"session_id": "conv-ops", "context_compacted": false})
	})
	inner.Post("/api/apps/shop/sessions/conv-ops/fork", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"new_session_id": "conv-ops-copy"})
	})
	inner.Patch("/api/apps/shop/sessions/conv-ops-copy", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	inner.Post("/api/apps/shop/sessions/conv-ops/voice/room", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusCreated, map[string]any{"url": "wss://voice.example.com", "token": "room-token", "room": "conv-ops", "agent": "agent", "topic": "events", "expires_in": 600})
	})
	x.d.v1Handler = inner

	rec, out := x.do(t, "GET", "/v1/conversations/conv-ops/memory", auth, "")
	if entries, _ := out["entries"].(map[string]any); rec.Code != http.StatusOK || entries["city"] != "Lyon" {
		t.Fatalf("memory: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "GET", "/v1/conversations/conv-ops/queue", auth, "")
	if data, _ := out["data"].([]any); rec.Code != http.StatusOK || len(data) != 1 {
		t.Fatalf("queue: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "DELETE", "/v1/conversations/conv-ops/queue/q-1", auth, "")
	if rec.Code != http.StatusOK || out["id"] != "q-1" || out["deleted"] != true {
		t.Fatalf("queue entry: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "GET", "/v1/conversations/conv-ops/tasks", auth, "")
	if data, _ := out["data"].([]any); rec.Code != http.StatusOK || len(data) != 1 || data[0].(map[string]any)["status"] != "running" {
		t.Fatalf("tasks: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "POST", "/v1/conversations/conv-ops/tasks/task-1/cancel", auth, "")
	if rec.Code != http.StatusOK || out["cancelled"] != true {
		t.Fatalf("task cancel: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "GET", "/v1/conversations/conv-ops/export", auth, "")
	if rec.Code != http.StatusOK || out["id"] != "conv-ops" || out["agent"] != "shop" || out["content"] != "# Trip" {
		t.Fatalf("export: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "POST", "/v1/conversations/conv-ops/compact", auth, "")
	if rec.Code != http.StatusOK || out["compacted"] != false || out["id"] != "conv-ops" {
		t.Fatalf("compact: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "POST", "/v1/conversations/conv-ops/fork", auth, `{"title":"Plan B"}`)
	if rec.Code != http.StatusCreated || out["id"] != "conv-ops-copy" || out["forked_from"] != "conv-ops" {
		t.Fatalf("fork: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "POST", "/v1/conversations/conv-ops/voice", auth, "")
	if rec.Code != http.StatusOK || out["room"] != "conv-ops" {
		t.Fatalf("voice: %d %v", rec.Code, out)
	}
	rec, _ = x.do(t, "GET", "/v1/conversations/conv-ops/events?until=now", auth, "")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") || !strings.Contains(rec.Body.String(), "id: ") {
		t.Fatalf("events: %d %q", rec.Code, rec.Body.String())
	}
}
