package app

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"
)

func silent(stop <-chan struct{}) func(http.ResponseWriter, map[string]any) {
	return func(http.ResponseWriter, map[string]any) {
		select {
		case <-stop:
		case <-time.After(time.Minute):
		}
	}
}

func silentAfterHeaders(stop <-chan struct{}) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-stop:
		case <-time.After(time.Minute):
		}
	}
}

func slowJSON(d time.Duration, text string) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, body map[string]any) {
		time.Sleep(d)
		jsonReply(text)(w, body)
	}
}

func (g *gateway) categorize(providerSlug string, policy map[string]any) {
	g.t.Helper()
	slug := "c" + providerSlug
	body := map[string]any{"slug": slug, "name": slug}
	for k, v := range policy {
		body[k] = v
	}
	g.admin("POST", "/admin/credential-categories", body)
	_, out := g.do("GET", "/admin/credentials", nil, g.adminAuth...)
	var list struct {
		Rows []map[string]any `json:"rows"`
	}
	_ = json.Unmarshal(out, &list)
	for _, c := range list.Rows {
		if c["provider_slug"] == providerSlug {
			g.admin("PATCH", "/admin/credentials/"+c["id"].(string), map[string]any{"category": slug})
			return
		}
	}
	g.t.Fatalf("no credential for %s", providerSlug)
}

type timedResponse struct {
	code     int
	body     []byte
	took     time.Duration
	attempts string
	provider string
}

func (g *gateway) timed(body map[string]any) timedResponse {
	g.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", g.url+"/v1/chat/completions", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 20 * time.Second}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		g.t.Fatalf("no answer after %s: %v", time.Since(start), err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return timedResponse{resp.StatusCode, out, time.Since(start), resp.Header.Get("X-Runtime-Attempts"), resp.Header.Get("X-Runtime-Provider")}
}

func TestRouting_ASilentProviderHandsOverOnceItsResponseTimeoutPasses(t *testing.T) {
	stop := make(chan struct{})
	defer close(stop)
	mute, good := newUpstream(t), newUpstream(t)
	g := newGateway(t, nil)
	g.route(mute, "m1", "up-model")
	g.routeExtra(good, "m1", "up-model", 2)
	g.categorize("fake1openaicompat", map[string]any{"response_timeout_ms": 1000})
	mute.reply, good.reply = silent(stop), jsonReply("saved")

	got := g.timed(chatOf("hi"))
	if got.code != 200 || good.count() != 1 {
		t.Fatalf("%d %s (good got %d)", got.code, got.body, good.count())
	}
	if got.took < time.Second || got.took > 3*time.Second {
		t.Fatalf("answered after %s, want just over the 1s response timeout", got.took)
	}
	if got.attempts != "2" {
		t.Fatalf("X-Runtime-Attempts = %q, want 2", got.attempts)
	}
}

func TestRouting_AStreamWithNoFirstTokenHandsOverToTheNextRoute(t *testing.T) {
	for name, mutePlay := range map[string]func(<-chan struct{}) func(http.ResponseWriter, map[string]any){
		"no headers":         silent,
		"headers, no tokens": silentAfterHeaders,
	} {
		t.Run(name, func(t *testing.T) {
			stop := make(chan struct{})
			defer close(stop)
			mute, good := newUpstream(t), newUpstream(t)
			g := newGateway(t, nil)
			g.route(mute, "m1", "up-model")
			g.routeExtra(good, "m1", "up-model", 2)
			g.categorize("fake1openaicompat", map[string]any{"first_token_timeout_ms": 500})
			mute.reply = mutePlay(stop)
			good.reply = sse(textChunk("chatcmpl-1", "saved"), finishChunk("chatcmpl-1", 3, 1))

			body := chatOf("hi")
			body["stream"] = true
			got := g.timed(body)
			if got.code != 200 || good.count() != 1 || !bytes.Contains(got.body, []byte("saved")) {
				t.Fatalf("%d %s (good got %d)", got.code, got.body, good.count())
			}
			if got.took < 500*time.Millisecond || got.took > 3*time.Second {
				t.Fatalf("answered after %s, want just over the 500ms first-token timeout", got.took)
			}
			if got.attempts != "2" || got.provider != "fake2openaicompat" {
				t.Fatalf("attempts %q provider %q, want 2 and fake2openaicompat", got.attempts, got.provider)
			}
		})
	}
}

func TestRouting_TheLastRouteIsNeverCutByTheFirstTokenTimeout(t *testing.T) {
	slow := newUpstream(t)
	g := newGateway(t, nil)
	g.route(slow, "m1", "up-model")
	g.categorize("fake1openaicompat", map[string]any{"first_token_timeout_ms": 200})
	chunks := sse(textChunk("chatcmpl-1", "late but here"), finishChunk("chatcmpl-1", 3, 1))
	slow.reply = func(w http.ResponseWriter, b map[string]any) {
		time.Sleep(700 * time.Millisecond)
		chunks(w, b)
	}
	body := chatOf("hi")
	body["stream"] = true
	got := g.timed(body)
	if got.code != 200 || !bytes.Contains(got.body, []byte("late but here")) || got.attempts != "1" {
		t.Fatalf("%d attempts %q %s", got.code, got.attempts, got.body)
	}
}

func TestRouting_ARaceStartsTheNextRouteWhenThePrimaryIsSlow(t *testing.T) {
	slow, fast := newUpstream(t), newUpstream(t)
	g := newGateway(t, nil)
	g.route(slow, "m1", "up-model")
	g.routeExtra(fast, "m1", "up-model", 2)
	g.categorize("fake1openaicompat", map[string]any{"auto_race": true, "race_after_ms": 200})
	slow.reply, fast.reply = slowJSON(3*time.Second, "slow"), jsonReply("fast")

	got := g.timed(chatOf("hi"))
	if got.code != 200 || !bytes.Contains(got.body, []byte("fast")) {
		t.Fatalf("%d %s", got.code, got.body)
	}
	if got.took < 200*time.Millisecond || got.took > 1500*time.Millisecond {
		t.Fatalf("answered after %s, want about the 200ms race delay", got.took)
	}
	if got.attempts != "2" {
		t.Fatalf("X-Runtime-Attempts = %q, want 2", got.attempts)
	}
}

func TestRouting_ARaceDoesNotStartWhenThePrimaryAnswersInTime(t *testing.T) {
	quick, other := newUpstream(t), newUpstream(t)
	g := newGateway(t, nil)
	g.route(quick, "m1", "up-model")
	g.routeExtra(other, "m1", "up-model", 2)
	g.categorize("fake1openaicompat", map[string]any{"auto_race": true, "race_after_ms": 2000})
	quick.reply, other.reply = jsonReply("primary"), jsonReply("other")

	got := g.timed(chatOf("hi"))
	if got.code != 200 || !bytes.Contains(got.body, []byte("primary")) || other.count() != 0 || got.attempts != "1" {
		t.Fatalf("%d attempts %q %s (other got %d)", got.code, got.attempts, got.body, other.count())
	}
}

func TestRouting_ARouteAtItsLimitOfCallsAtOnceSpillsToTheNext(t *testing.T) {
	stop := make(chan struct{})
	defer close(stop)
	busy, spare := newUpstream(t), newUpstream(t)
	g := newGateway(t, nil)
	g.route(busy, "m1", "up-model")
	g.routeExtra(spare, "m1", "up-model", 2)
	g.categorize("fake1openaicompat", map[string]any{"max_inflight": 1, "response_timeout_ms": 30000})
	busy.reply, spare.reply = silent(stop), jsonReply("spare")

	go func() {
		b, _ := json.Marshal(chatOf("first"))
		resp, err := http.Post(g.url+"/v1/chat/completions", "application/json", bytes.NewReader(b))
		if err == nil {
			resp.Body.Close()
		}
	}()
	eventually(t, "the first call reaches the busy route", func() bool { return busy.count() == 1 })

	got := g.timed(chatOf("second"))
	if got.code != 200 || !bytes.Contains(got.body, []byte("spare")) || busy.count() != 1 {
		t.Fatalf("%d %s (busy got %d)", got.code, got.body, busy.count())
	}
	if got.took > time.Second {
		t.Fatalf("answered after %s, the busy route was waited for", got.took)
	}
}

func TestRouting_ACategoryRefusesATimeoutBeyondTheProviderTimeout(t *testing.T) {
	g := newGateway(t, nil)
	code, out := g.do("POST", "/admin/credential-categories", map[string]any{"slug": "x", "name": "x", "response_timeout_ms": 400000})
	if code != http.StatusBadRequest || !bytes.Contains(out, []byte("TIDE_GATEWAY_PROVIDER_TIMEOUT_S")) {
		t.Fatalf("%d %s", code, out)
	}
}

func TestFailover_ThePrimaryIsCalledOnceAndCountedOnce(t *testing.T) {
	for _, stream := range []bool{false, true} {
		bad, good := newUpstream(t), newUpstream(t)
		g := newGateway(t, nil)
		g.route(bad, "m1", "up-model")
		g.routeExtra(good, "m1", "up-model", 2)
		bad.reply = status(500, `{"error":{"message":"boom","type":"server_error"}}`)
		good.reply = jsonReply("saved")
		body := chatOf("hi")
		if stream {
			good.reply = sse(textChunk("chatcmpl-1", "saved"), finishChunk("chatcmpl-1", 3, 1))
			body["stream"] = true
		}
		got := g.timed(body)
		if got.code != 200 || bad.count() != 1 || good.count() != 1 || got.attempts != "2" || got.provider != "fake2openaicompat" {
			t.Fatalf("stream=%v: %d attempts %q provider %q (bad got %d, good got %d)", stream, got.code, got.attempts, got.provider, bad.count(), good.count())
		}
	}
}
