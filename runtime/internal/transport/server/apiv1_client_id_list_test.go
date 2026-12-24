package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1_AListedMessageKeepsTheIDTheInterfaceGaveIt(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)
	a := map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "claire"}
	x.do(t, "PUT", "/v1/users/claire", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "claire")
	owner := embedUserPrefix + u.ID
	ctx := context.Background()
	add := func(ev sessionstore.Event) {
		ev.SessionID, ev.AppID, ev.UserID = "conv-cid", "shop", owner
		if _, err := bus.AppendDurable(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	add(sessionstore.Event{Type: sessionstore.EventSessionStarted})
	add(sessionstore.Event{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: "rice?", ClientMessageID: "bubble-7"}})
	add(sessionstore.Event{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant", Content: "Yes."}})

	for _, path := range []string{"/v1/conversations/conv-cid/messages", "/v1/conversations/conv-cid/messages?include=parts"} {
		rec, out := x.do(t, "GET", path, a, "")
		data, _ := out["data"].([]any)
		if rec.Code != http.StatusOK || len(data) != 2 {
			t.Fatalf("%s: %d %v", path, rec.Code, out)
		}
		user, _ := data[0].(map[string]any)
		answer, _ := data[1].(map[string]any)
		if user["client_message_id"] != "bubble-7" || answer["client_message_id"] != nil {
			t.Errorf("%s: the user's message carries the id the interface gave it, and only it: %v / %v", path, user, answer)
		}
	}
}
