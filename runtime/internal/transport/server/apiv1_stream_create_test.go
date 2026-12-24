package server

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func TestV1StreamFromStart_OneRequestCarriesTheConversationThenItsTurn(t *testing.T) {
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	d := signingTestDaemon()
	d.sessionStore, d.sessionPaths = bus, paths
	d.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	add := func(ev sessionstore.Event) {
		ev.SessionID, ev.AppID, ev.UserID = "conv-new", "shop", "ada"
		if _, err := bus.Append(ctx, ev); err != nil {
			t.Error(err)
		}
	}
	start := func() (map[string]any, map[string]any) {
		add(sessionstore.Event{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: "hello"}})
		go func() {
			add(sessionstore.Event{Type: sessionstore.EventTurnStarted, Turn: &sessionstore.TurnPayload{TurnID: "t"}})
			add(sessionstore.Event{Type: sessionstore.EventAssistantDelta, Message: &sessionstore.MessagePayload{Role: "assistant", Parts: []sessionstore.MessagePart{{Type: "text", Text: "Hi"}}}})
			add(sessionstore.Event{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant", Content: "Hi there"}})
			add(sessionstore.Event{Type: sessionstore.EventTurnEnded, Turn: &sessionstore.TurnPayload{TurnID: "t", Status: "completed"}})
		}()
		return map[string]any{"message": map[string]any{"id": "1", "client_message_id": "c1", "role": "user", "queued": false}}, nil
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.v1StreamFromStart(w, r, "conv-new", map[string]any{"id": "conv-new", "agent": "shop", "status": "idle"}, start)
	}))
	defer srv.Close()
	res, err := http.Post(srv.URL, "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	var kinds []string
	var first map[string]any
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(res.Body)
		for sc.Scan() {
			line := sc.Text()
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				kinds = append(kinds, v)
			}
			if v, ok := strings.CutPrefix(line, "data: "); ok && first == nil {
				_ = json.Unmarshal([]byte(v), &first)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("the stream did not end after the turn: %v", kinds)
	}
	if want := "conversation message turn.started text.delta message turn.ended"; strings.Join(kinds, " ") != want {
		t.Fatalf("got %v, want %s", kinds, want)
	}
	if first["id"] != "conv-new" {
		t.Fatalf("the first event names the conversation: %v", first)
	}
	if m, _ := first["message"].(map[string]any); first["status"] != "running" || m["id"] != "1" || m["client_message_id"] != "c1" {
		t.Fatalf("the first event says the turn runs and names the message sent, as on a follow-up: %v", first)
	}
}

func TestV1StreamFromStart_AMessageThatCannotBeSentEndsTheStreamWithItsError(t *testing.T) {
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	d := signingTestDaemon()
	d.sessionStore, d.sessionPaths = bus, paths
	d.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.v1StreamFromStart(w, r, "conv-x", map[string]any{"id": "conv-x"}, func() (map[string]any, map[string]any) {
			return nil, map[string]any{"code": "busy", "message": "the agent is busy"}
		})
	}))
	defer srv.Close()
	res, err := http.Post(srv.URL, "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "event: conversation") || !strings.Contains(string(body), "event: error") || !strings.Contains(string(body), "the agent is busy") {
		t.Fatalf("stream: %s", body)
	}
}

func TestV1_StreamNeedsAMessageAndNoWait(t *testing.T) {
	x := newV1Harness(t)
	_, sk, _ := x.project(t, `{"enabled":true}`)
	a := map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "cust-1"}
	if rec, out := x.do(t, "POST", "/v1/conversations", a, `{"agent":"support","stream":true}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a stream without a message: %d %v", rec.Code, out)
	}
	if rec, out := x.do(t, "POST", "/v1/conversations", a, `{"agent":"support","message":"hi","stream":true,"wait":5}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a stream with wait: %d %v", rec.Code, out)
	}
}

func TestCreationNeedsDisk_OnlyWhenNoMessageFollowsInTheSameRequest(t *testing.T) {
	if !creationNeedsDisk(context.Background()) {
		t.Fatal("a conversation created on its own is written to disk before the answer")
	}
	if creationNeedsDisk(withFirstMessageFollowing(context.Background())) {
		t.Fatal("a creation followed by its first message waits for the disk twice")
	}
	if !creationNeedsDisk(context.WithValue(context.Background(), struct{}{}, true)) {
		t.Fatal("only the server's own key skips the wait")
	}
}
