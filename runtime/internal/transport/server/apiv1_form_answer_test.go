package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1FormAnswer_EveryRuleOfAFieldIsChecked(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)
	_, minted := x.do(t, "POST", "/v1/users/awa/token", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	auth := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}
	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "awa")
	owner := embedUserPrefix + u.ID
	sid := "conv-form-rules"

	form := []any{
		map[string]any{"name": "seats", "type": "number", "min": 1, "max": 8},
		map[string]any{"name": "year", "type": "integer", "min": 1900},
		map[string]any{"name": "stars", "type": "rating", "max": 5},
		map[string]any{"name": "vip", "type": "boolean"},
		map[string]any{"name": "city", "type": "select", "options": []any{"Abidjan", "Dakar"}, "allow_custom": false},
		map[string]any{"name": "size", "type": "select", "options": []any{"S", "M"}},
		map[string]any{"name": "tags", "type": "multiselect", "options": []any{"a", "b"}, "allow_custom": false, "required": true},
		map[string]any{"name": "email", "type": "email"},
		map[string]any{"name": "site", "type": "url"},
		map[string]any{"name": "day", "type": "date"},
		map[string]any{"name": "at", "type": "time"},
		map[string]any{"name": "code", "type": "text", "min_length": 3, "max_length": 5, "pattern": "[A-Z]+"},
		map[string]any{"name": "note", "type": "textarea"},
		map[string]any{"name": "loose", "type": "text", "pattern": "(?=x)"},
		map[string]any{"name": "phone", "type": "phone"},
	}
	ids := []string{}
	add := func(id string) {
		ev := sessionstore.Event{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: id, Kind: "question", Status: "pending", Reason: "Book", Payload: map[string]any{"response_type": "answer", "form": form}}}
		ev.SessionID, ev.AppID, ev.UserID = sid, "shop", owner
		if _, err := bus.AppendDurable(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	start := sessionstore.Event{Type: sessionstore.EventSessionStarted, SessionID: sid, AppID: "shop", UserID: owner}
	if _, err := bus.AppendDurable(context.Background(), start); err != nil {
		t.Fatal(err)
	}
	add("ap-refusals")
	add("ap-strings")
	add("ap-native")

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

	base := `"tags":["a"]`
	refused := []struct{ answer, field, why string }{
		{`"seats":"many"`, "seats", "a number"},
		{`"seats":0`, "seats", "at least 1"},
		{`"seats":"9"`, "seats", "at most 8"},
		{`"seats":true`, "seats", "a number"},
		{`"seats":"NaN"`, "seats", "a number"},
		{`"year":2019.5`, "year", "a whole number"},
		{`"year":1800`, "year", "at least 1900"},
		{`"stars":6`, "stars", "at most 5"},
		{`"vip":"maybe"`, "vip", "true or false"},
		{`"vip":2`, "vip", "true or false"},
		{`"city":"Paris"`, "city", `"Paris" is not one of the options`},
		{`"city":1`, "city", "one of the options, as a string"},
		{`"tags":["a","z"]`, "tags", `"z" is not one of the options`},
		{`"tags":"a"`, "tags", "an array of strings"},
		{`"tags":[1]`, "tags", "an array of strings"},
		{`"tags":[]`, "tags", "required"},
		{`"email":"awa"`, "email", "an email address"},
		{`"email":"Awa <awa@example.com>"`, "email", "an email address"},
		{`"site":"example.com"`, "site", "an absolute URL"},
		{`"day":"25/12/2026"`, "day", "a date as YYYY-MM-DD"},
		{`"at":"9h"`, "at", "a time as HH:MM or HH:MM:SS"},
		{`"code":"AB"`, "code", "at least 3 characters"},
		{`"code":"ABCDEF"`, "code", "at most 5 characters"},
		{`"code":"abc"`, "code", "must match the pattern [A-Z]+"},
		{`"note":42`, "note", "a string"},
	}
	for _, c := range refused {
		body := `{"answer":{` + base + `,` + c.answer + `}}`
		if c.field == "tags" {
			body = `{"answer":{` + c.answer + `}}`
		}
		rec, out := x.do(t, "POST", url+"ap-refusals", auth, body)
		e, _ := out["error"].(map[string]any)
		fields, _ := e["fields"].(map[string]any)
		got, _ := fields["answer."+c.field].(string)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(got, c.why) {
			t.Errorf("%s: want 422 on answer.%s saying %q, got %d %v", body, c.field, c.why, rec.Code, out)
		}
	}
	if len(forwarded) != 0 {
		t.Fatalf("a refused answer reached the agent: %v", forwarded)
	}

	accepted := map[string]string{
		"ap-strings": `{"answer":{"tags":["a","b"],"seats":"2","year":"2019","stars":"4.5","vip":"yes","size":"XL","email":"awa@example.com","site":"https://example.com/shop","day":"2026-12-25","at":"09:30","code":"ABC","loose":"anything","phone":"+225 07 00 00 00","note":""}}`,
		"ap-native":  `{"answer":{"tags":["b"],"seats":8,"year":2019,"vip":false,"city":"Dakar","at":"09:30:15","site":"mailto:awa@example.com","seats_extra":"kept"}}`,
	}
	for id, body := range accepted {
		if rec, out := x.do(t, "POST", url+id, auth, body); rec.Code >= 300 {
			t.Errorf("%s %s refused: %d %v", id, body, rec.Code, out)
		}
	}
	var filled map[string]any
	if json.Unmarshal([]byte(forwarded["ap-native"]), &filled) != nil || filled["city"] != "Dakar" || filled["seats_extra"] != "kept" {
		t.Errorf("an accepted form does not reach the agent as sent: %q", forwarded["ap-native"])
	}
}
