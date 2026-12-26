package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/feature"
)

func TestV1Channels_RoutesAnswerWhatTheBackgroundServiceSends(t *testing.T) {
	if _, err := feature.Configure(map[string]bool{"channel_plugins": true}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = feature.Configure(map[string]bool{"channel_plugins": false}) })
	x := newV1Harness(t)
	link := map[string]any{"sender": "33612345678", "user": "u_123", "conversation": "conv-chat-1", "context": map[string]any{"city": "Lyon"}, "paused": false}
	account := map[string]any{"id": "ana", "user": "u_123", "key": "106540352242922", "status": "open"}
	ops := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path[strings.Index(r.URL.Path, "/channels/shop.chat/")+len("/channels/shop.chat/"):]
		switch r.Method + " " + path {
		case "PUT link", "GET link", "GET ana/link":
			writeJSON(w, http.StatusOK, link)
		case "PUT pause":
			held := map[string]any{"sender": "33612345678", "user": "u_123", "paused": true}
			if r.URL.Query().Get("seconds") == "3600" {
				held["paused_until"] = "2026-12-26T12:00:00Z"
			}
			writeJSON(w, http.StatusOK, held)
		case "DELETE pause":
			writeJSON(w, http.StatusOK, link)
		case "DELETE link":
			writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
		case "PUT accounts/ana", "GET accounts/ana":
			writeJSON(w, http.StatusOK, account)
		case "DELETE accounts/ana":
			writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
		case "POST connect-links":
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in["account"] != "ana" || in["return_url"] != "https://app.example.com/done" {
				http.Error(w, "an account's name is wrong", http.StatusUnprocessableEntity)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"url": "https://agents.example.com/channels/shop.chat/connect#t", "expires_in": 900})
		case "PUT accounts/taken":
			http.Error(w, "this account is already connected", http.StatusConflict)
		case "PUT accounts/wrong":
			http.Error(w, "the account was refused: this access token does not open the number 1", http.StatusUnprocessableEntity)
		case "GET accounts/nobody":
			http.Error(w, "no such account", http.StatusNotFound)
		case "GET accounts":
			writeJSON(w, http.StatusOK, map[string]any{"data": []any{account}, "next_cursor": ""})
		case "GET links":
			writeJSON(w, http.StatusOK, map[string]any{"data": []any{link}, "next_cursor": ""})
		case "POST link-codes":
			writeJSON(w, http.StatusOK, map[string]any{"code": "LINK-4821", "expires_in": 900})
		case "POST messages", "GET messages":
			writeJSON(w, http.StatusOK, map[string]any{"id": r.URL.Query().Get("id"), "sender": "33612345678", "status": "sent"})
		case "POST turns":
			writeJSON(w, http.StatusOK, map[string]string{"id": r.URL.Query().Get("id"), "sender": "33612345678"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ops.Close()
	x.d.cfg.Background.OpsURL = ops.URL
	_, sk, _ := x.project(t, `{"enabled":true}`)
	server := map[string]string{"Authorization": "Bearer " + sk}

	want := func(method, path, body string, check func(map[string]any) bool) {
		t.Helper()
		rec, out := x.do(t, method, path, server, body)
		if rec.Code != http.StatusOK || !check(out) {
			t.Fatalf("%s %s: %d %v", method, path, rec.Code, out)
		}
	}
	want("PUT", "/v1/channels/shop.chat/links/33612345678", `{"user":"u_123","context":{"city":"Lyon"}}`, func(o map[string]any) bool { return o["user"] == "u_123" })
	want("GET", "/v1/channels/shop.chat/links/33612345678", "", func(o map[string]any) bool { return o["conversation"] == "conv-chat-1" })
	want("PUT", "/v1/channels/shop.chat/links/33612345678/pause", `{"seconds":3600}`, func(o map[string]any) bool { return o["paused_until"] != nil })
	want("PUT", "/v1/channels/shop.chat/links/33612345678/pause", `{}`, func(o map[string]any) bool { return o["paused"] == true && o["paused_until"] == nil })
	want("DELETE", "/v1/channels/shop.chat/links/33612345678/pause", "", func(o map[string]any) bool { return o["paused"] == false })
	if rec, out := x.do(t, "PUT", "/v1/channels/shop.chat/links/33612345678/pause", server, `{"seconds":0}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a pause of 0 seconds: %d %v", rec.Code, out)
	}
	want("GET", "/v1/channels/shop.chat%2Fana/links/33612345678", "", func(o map[string]any) bool { return o["user"] == "u_123" })
	want("GET", "/v1/channels/shop.chat/links?user=u_123", "", func(o map[string]any) bool { return len(o["data"].([]any)) == 1 && o["next_cursor"] == "" })
	want("POST", "/v1/channels/shop.chat/link-codes", `{"user":"u_123"}`, func(o map[string]any) bool { return o["code"] == "LINK-4821" })
	want("POST", "/v1/channels/shop.chat/messages", `{"user":"u_123","text":"Your order has shipped."}`, func(o map[string]any) bool {
		return strings.HasPrefix(o["id"].(string), "msg_") && o["status"] == "sent"
	})
	want("GET", "/v1/channels/shop.chat/messages/order-981", "", func(o map[string]any) bool { return o["id"] == "order-981" })
	want("POST", "/v1/channels/shop.chat/turns", `{"user":"u_123","text":"Confirm tomorrow at 10:00."}`, func(o map[string]any) bool {
		return strings.HasPrefix(o["id"].(string), "turn_")
	})
	want("DELETE", "/v1/channels/shop.chat/links/33612345678", "", func(o map[string]any) bool { return o["deleted"] == true })
	want("POST", "/v1/channels/shop.chat/connect-links", `{"account":"ana","user":"u_9","name":"Bo Lee","return_url":"https://app.example.com/done"}`, func(o map[string]any) bool {
		return strings.HasSuffix(o["url"].(string), "/connect#t")
	})
	want("GET", "/v1/users/u_9", "", func(o map[string]any) bool { return o["name"] == "Bo Lee" })
	for _, body := range []string{`{"account":"a/b","user":"u_9"}`, `{"account":"ana","user":"u_9","return_url":"javascript:alert(1)"}`} {
		if rec, out := x.do(t, "POST", "/v1/channels/shop.chat/connect-links", server, body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %v", body, rec.Code, out)
		}
	}
	const settings = `"settings":{"phone_number_id":"106540352242922","access_token":"t"}`
	want("PUT", "/v1/channels/shop.chat/accounts/ana", `{"user":"u_123","name":"Ana Silva","email":"ana@example.com",`+settings+`}`, func(o map[string]any) bool { return o["status"] == "open" })
	want("GET", "/v1/channels/shop.chat/accounts/ana", "", func(o map[string]any) bool { return o["user"] == "u_123" })
	want("GET", "/v1/channels/shop.chat/accounts?user=u_123", "", func(o map[string]any) bool { return len(o["data"].([]any)) == 1 })
	want("GET", "/v1/users/u_123", "", func(o map[string]any) bool { return o["name"] == "Ana Silva" && o["email"] == "ana@example.com" })
	want("DELETE", "/v1/channels/shop.chat/accounts/ana", "", func(o map[string]any) bool { return o["deleted"] == true })
	for _, c := range []struct {
		method, path, body, code string
		status                   int
	}{
		{"PUT", "taken", `{"user":"u_123",` + settings + `}`, "account_taken", http.StatusConflict},
		{"PUT", "wrong", `{"user":"u_123",` + settings + `}`, "invalid_request", http.StatusUnprocessableEntity},
		{"PUT", "ana", `{"user":"u_123"}`, "invalid_request", http.StatusUnprocessableEntity},
		{"GET", "nobody", "", "account_not_found", http.StatusNotFound},
	} {
		rec, out := x.do(t, c.method, "/v1/channels/shop.chat/accounts/"+c.path, server, c.body)
		if e, _ := out["error"].(map[string]any); rec.Code != c.status || e["code"] != c.code {
			t.Errorf("%s %s: %d %v, want %d %s", c.method, c.path, rec.Code, out, c.status, c.code)
		}
	}
}
