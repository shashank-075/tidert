package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRouting_AProviderHostThatNeverAcceptsHandsOverAtTheConnectTimeout(t *testing.T) {
	t.Setenv("TIDE_GATEWAY_PROVIDER_CONNECT_TIMEOUT_MS", "300")
	unreachable := &upstream{srv: &httptest.Server{URL: "http://192.0.2.1:81"}}
	good := newUpstream(t)
	g := newGateway(t, nil)
	g.route(unreachable, "m1", "up-model")
	g.routeExtra(good, "m1", "up-model", 2)
	good.reply = jsonReply("saved")

	b, _ := json.Marshal(chatOf("hi"))
	client := &http.Client{Timeout: 20 * time.Second}
	start := time.Now()
	resp, err := client.Post(g.url+"/v1/chat/completions", "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatalf("no answer after %s: %v", time.Since(start), err)
	}
	defer resp.Body.Close()
	took := time.Since(start)
	if resp.StatusCode != 200 || good.count() != 1 {
		t.Fatalf("%d (good got %d)", resp.StatusCode, good.count())
	}
	if took > 3*time.Second {
		t.Fatalf("answered after %s, want about the 300ms connect timeout", took)
	}
}
