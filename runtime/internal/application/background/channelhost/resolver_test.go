package channelhost

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestATurnOutlivesTheTokenItStartedWith(t *testing.T) {
	t.Parallel()
	var renewed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Runtime-User") != "" {
			t.Error("a call with the user's token also named a user")
		}
		switch r.Header.Get("Authorization") {
		case "Bearer new":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "replies": []map[string]string{{"content": "done"}}})
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer srv.Close()
	a := NewAPI(srv.URL, func(string) string { return "project-key" })
	next := "new"
	a.Renew = func(context.Context, string, Person) (string, error) { renewed.Add(1); return next, nil }
	turn := Turn{Instance: "one", MessageID: "m", Text: "hi", Person: Person{UserID: "u", Conversation: "c", Token: "old"}}
	if got, err := a.Run(context.Background(), turn); err != nil || got.Text != "done" || renewed.Load() != 1 {
		t.Fatalf("got %q, %v after %d renewals", got.Text, err, renewed.Load())
	}
	next = "refused too"
	if _, err := a.Run(context.Background(), turn); err == nil || renewed.Load() != 2 {
		t.Fatalf("a refused token must not be renewed for ever: %v, %d renewals", err, renewed.Load())
	}
}
