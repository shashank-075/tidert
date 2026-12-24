package server

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/tidert/tidert/runtime/internal/application/blobstore"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1_APhotoAloneIsAMessage(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths
	x.d.blobStore = blobstore.New(t.TempDir())

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)
	_, minted := x.do(t, "POST", "/v1/users/claire/token", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	auth := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}

	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "claire")
	owner := embedUserPrefix + u.ID
	ctx := context.Background()

	var mu sync.Mutex
	posted := map[string]map[string]any{}
	inner := chi.NewRouter()
	inner.Post("/api/apps/shop/sessions", func(w http.ResponseWriter, r *http.Request) {
		_, _ = bus.AppendDurable(ctx, sessionstore.Event{Type: sessionstore.EventSessionStarted, SessionID: "conv-photo-new", AppID: "shop", UserID: owner})
		writeJSON(w, http.StatusCreated, map[string]any{"session_id": "conv-photo-new"})
	})
	inner.Post("/api/apps/shop/sessions/{sid}/messages", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sid := chi.URLParam(r, "sid")
		mu.Lock()
		posted[sid] = body
		mu.Unlock()
		var refs []sessionstore.BlobRef
		raw, _ := json.Marshal(body["attachments"])
		_ = json.Unmarshal(raw, &refs)
		seq, _ := bus.AppendDurable(ctx, sessionstore.Event{Type: sessionstore.EventUserMessage, SessionID: sid, AppID: "shop", UserID: owner,
			Message: &sessionstore.MessagePayload{Role: "user", ClientMessageID: body["client_message_id"].(string), Attachments: refs}})
		writeJSON(w, http.StatusAccepted, map[string]any{"seq": seq, "status": "accepted"})
	})
	x.d.v1Handler = inner

	up, file := x.upload(t, auth, "photo.jpg", "image/jpeg", "\xff\xd8\xff jpeg bytes")
	if up != http.StatusCreated {
		t.Fatalf("upload: %d %v", up, file)
	}
	photo := `[{"hash":"` + file["hash"].(string) + `","name":"photo.jpg"}]`

	_, _ = bus.AppendDurable(ctx, sessionstore.Event{Type: sessionstore.EventSessionStarted, SessionID: "conv-photo-1", AppID: "shop", UserID: owner})
	if rec, out := x.do(t, "POST", "/v1/conversations/conv-photo-1/messages", auth, `{"attachments":`+photo+`}`); rec.Code != http.StatusOK {
		t.Fatalf("a photo sent without text was refused: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "POST", "/v1/conversations", auth, `{"agent":"shop","attachments":`+photo+`}`); rec.Code != http.StatusCreated {
		t.Fatalf("open with a photo: %d %v", rec.Code, out)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, sid := range []string{"conv-photo-1", "conv-photo-new"} {
		atts, _ := posted[sid]["attachments"].([]any)
		if len(atts) != 1 {
			t.Fatalf("%s: the photo never reached the agent: %v", sid, posted[sid])
		}
	}
	_, listed := x.do(t, "GET", "/v1/conversations/conv-photo-1/messages", auth, "")
	data, _ := listed["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("the photo message must be listed: %v", listed)
	}
	atts, _ := data[0].(map[string]any)["attachments"].([]any)
	if len(atts) != 1 || atts[0].(map[string]any)["name"] != "photo.jpg" || atts[0].(map[string]any)["hash"] != file["hash"] {
		t.Fatalf("a listed message must carry its attachments: %v", data[0])
	}
	if atts[0].(map[string]any)["mime"] != "image/jpeg" {
		t.Fatalf("a photo attached without its mime must still read as an image, or the model never sees it: %v", atts[0])
	}
	if rec, out := x.do(t, "POST", "/v1/conversations/conv-photo-1/messages", auth, `{}`); rec.Code != http.StatusUnprocessableEntity || fieldsOf(out)["message"] == nil {
		t.Fatalf("a message with neither text nor files must name message: %d %v", rec.Code, out)
	}
}

func (x *v1Harness) upload(t *testing.T, auth map[string]string, name, mime, body string) (int, map[string]any) {
	t.Helper()
	h := map[string]string{"Content-Type": mime}
	for k, v := range auth {
		h[k] = v
	}
	rec, out := x.do(t, "POST", "/v1/files?name="+name, h, body)
	return rec.Code, out
}
