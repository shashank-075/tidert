package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1Approval_ChoicesAndFormsAreAnsweredWithTheirOwnJSONShape(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)
	_, minted := x.do(t, "POST", "/v1/users/claire/token", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	auth := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}
	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "claire")
	owner := embedUserPrefix + u.ID
	sid := "conv-answer-shapes"
	multi := map[string]any{"choices": []any{"Paris, France", "Lyon", "Nice"}, "allow_multiple": true, "allow_custom": false, "max_select": 2}
	form := map[string]any{"response_type": "answer", "form": []any{
		map[string]any{"name": "email", "type": "email", "required": true},
		map[string]any{"name": "seats", "type": "number"},
	}}
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventSessionStarted},
		{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "ap-multi", Kind: "question", Status: "pending", Reason: "Where?", Payload: multi}},
		{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "ap-form", Kind: "question", Status: "pending", Reason: "Book", Payload: form}},
		{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "ap-text", Kind: "question", Status: "pending", Reason: "Name?"}},
	} {
		ev.SessionID, ev.AppID, ev.UserID = sid, "shop", owner
		if _, err := bus.AppendDurable(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	forwarded := map[string]string{}
	inner := chi.NewRouter()
	inner.Post("/api/apps/shop/approve", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		id, _ := body["approval_id"].(string)
		reason, _ := body["reason"].(string)
		forwarded[id] = reason
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	x.d.v1Handler = inner
	url := "/v1/conversations/" + sid + "/approvals/"

	refused := []struct{ id, body, field string }{
		{"ap-multi", `{"answer":["Paris, France","Lyon","Nice"]}`, "answer"},
		{"ap-multi", `{"answer":["Marseille"]}`, "answer"},
		{"ap-multi", `{"answer":[1,2]}`, "answer"},
		{"ap-text", `{"answer":["a"]}`, "answer"},
		{"ap-text", `{"answer":{"a":1}}`, "answer"},
		{"ap-text", `{"answer":42}`, "answer"},
		{"ap-form", `{"answer":{"seats":2}}`, "answer.email"},
	}
	for _, c := range refused {
		rec, out := x.do(t, "POST", url+c.id, auth, c.body)
		fields, _ := out["error"].(map[string]any)["fields"].(map[string]any)
		if rec.Code != http.StatusUnprocessableEntity || fields[c.field] == nil {
			t.Fatalf("%s %s: want 422 on %s, got %d %v", c.id, c.body, c.field, rec.Code, out)
		}
	}
	if len(forwarded) != 0 {
		t.Fatalf("a refused answer reached the agent: %v", forwarded)
	}
	for id, body := range map[string]string{
		"ap-multi": `{"answer":["Paris, France","Lyon"]}`,
		"ap-form":  `{"answer":{"email":"c@example.com","seats":2}}`,
		"ap-text":  `{"answer":"Claire"}`,
	} {
		if rec, out := x.do(t, "POST", url+id, auth, body); rec.Code >= 300 {
			t.Fatalf("%s %s refused: %d %v", id, body, rec.Code, out)
		}
	}
	var picks []string
	if json.Unmarshal([]byte(forwarded["ap-multi"]), &picks) != nil || len(picks) != 2 || picks[0] != "Paris, France" {
		t.Errorf("the picks do not reach the agent whole: %q", forwarded["ap-multi"])
	}
	var filled map[string]any
	if json.Unmarshal([]byte(forwarded["ap-form"]), &filled) != nil || filled["email"] != "c@example.com" || filled["seats"] != float64(2) {
		t.Errorf("the form does not reach the agent as its object: %q", forwarded["ap-form"])
	}
	if forwarded["ap-text"] != "Claire" {
		t.Errorf("a text answer changed: %q", forwarded["ap-text"])
	}
}
