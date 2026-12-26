package app

import (
	"bytes"
	"net/http"
	"testing"
	"time"
)

func slowStream(d time.Duration, text string) func(http.ResponseWriter, map[string]any) {
	chunks := sse(textChunk("chatcmpl-1", text), finishChunk("chatcmpl-1", 3, 1))
	return func(w http.ResponseWriter, b map[string]any) {
		time.Sleep(d)
		chunks(w, b)
	}
}

func TestRouting_AStreamRacesTheNextRouteWhenThePrimaryIsSlowToItsFirstToken(t *testing.T) {
	slow, fast := newUpstream(t), newUpstream(t)
	g := newGateway(t, nil)
	g.route(slow, "m1", "up-model")
	g.routeExtra(fast, "m1", "up-model", 2)
	g.categorize("fake1openaicompat", map[string]any{"auto_race": true, "race_after_ms": 200})
	slow.reply, fast.reply = slowStream(3*time.Second, "slow"), slowStream(0, "fast")

	body := chatOf("hi")
	body["stream"] = true
	got := g.timed(body)
	if got.code != 200 || !bytes.Contains(got.body, []byte("fast")) || bytes.Contains(got.body, []byte("slow")) {
		t.Fatalf("%d %s", got.code, got.body)
	}
	if got.took < 200*time.Millisecond || got.took > 1500*time.Millisecond {
		t.Fatalf("answered after %s, want about the 200ms race delay", got.took)
	}
	if got.attempts != "2" || got.provider != "fake2openaicompat" {
		t.Fatalf("attempts %q provider %q, want 2 and fake2openaicompat", got.attempts, got.provider)
	}
}

func TestRouting_AStreamDoesNotRaceWhenThePrimaryAnswersInTime(t *testing.T) {
	quick, other := newUpstream(t), newUpstream(t)
	g := newGateway(t, nil)
	g.route(quick, "m1", "up-model")
	g.routeExtra(other, "m1", "up-model", 2)
	g.categorize("fake1openaicompat", map[string]any{"auto_race": true, "race_after_ms": 2000})
	quick.reply, other.reply = slowStream(0, "primary"), slowStream(0, "other")

	body := chatOf("hi")
	body["stream"] = true
	got := g.timed(body)
	if got.code != 200 || !bytes.Contains(got.body, []byte("primary")) || other.count() != 0 || got.attempts != "1" {
		t.Fatalf("%d attempts %q %s (other got %d)", got.code, got.attempts, got.body, other.count())
	}
}

func TestRouting_AStreamRaceHandsOverAtOnceWhenThePrimaryFails(t *testing.T) {
	broken, good := newUpstream(t), newUpstream(t)
	g := newGateway(t, nil)
	g.route(broken, "m1", "up-model")
	g.routeExtra(good, "m1", "up-model", 2)
	g.categorize("fake1openaicompat", map[string]any{"auto_race": true, "race_after_ms": 5000})
	broken.reply = func(w http.ResponseWriter, _ map[string]any) {
		http.Error(w, `{"error":{"message":"down"}}`, http.StatusServiceUnavailable)
	}
	good.reply = slowStream(0, "saved")

	body := chatOf("hi")
	body["stream"] = true
	got := g.timed(body)
	if got.code != 200 || !bytes.Contains(got.body, []byte("saved")) || got.took > 3*time.Second {
		t.Fatalf("%d after %s: %s", got.code, got.took, got.body)
	}
}
