package server

import (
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
	link := map[string]any{"sender": "33612345678", "user": "u_123", "conversation": "conv-chat-1", "context": map[string]any{"city": "Lyon"}}
	ops := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path[strings.Index(r.URL.Path, "/channels/shop.chat/")+len("/channels/shop.chat/"):]
		switch r.Method + " " + path {
		case "PUT link", "GET link":
			writeJSON(w, http.StatusOK, link)
		case "DELETE link":
			writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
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
}
