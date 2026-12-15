package runtime_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

type heldTokenizer struct {
	fakeTokenizer
	release chan struct{}
	done    chan struct{}
}

func (h *heldTokenizer) CountTexts(ctx context.Context, sid, provider, model string, texts []string) ([]int, error) {
	select {
	case <-h.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	out, err := h.fakeTokenizer.CountTexts(ctx, sid, provider, model, texts)
	select {
	case h.done <- struct{}{}:
	default:
	}
	return out, err
}

func TestPromptCeiling_ATurnNeverWaitsForACountAndTheNextOneIsExact(t *testing.T) {
	const window = 40_000
	limit := window - 4096
	sid := "sess-no-wait"
	sess := newProjectingSessions(sid)
	ask := "which invoice did we agree on last week?"
	seedLongConversation(t, sess, sid, 300, ask)

	lc := &ceilingLLM{lastAsk: ask}
	counter := &heldTokenizer{release: make(chan struct{}), done: make(chan struct{}, 1)}
	e := newEngine(t, &stubApps{app: realDispatchApp()}, sess, lc)
	e.ModelWindowLookup = func(string) int { return window }
	e.PromptCounter = counter

	ended := make(chan error, 1)
	go func() {
		_, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"})
		ended <- err
	}()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		close(counter.release)
		t.Fatal("the turn waits for the token counter")
	}
	first := len(lc.sizes)
	if first == 0 || lc.sizes[0] > limit {
		t.Fatalf("the uncounted request must be sent under the limit of %d: %v", limit, lc.sizes)
	}

	close(counter.release)
	select {
	case <-counter.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the pieces were never counted in the background")
	}
	for range 3 {
		time.Sleep(100 * time.Millisecond)
		if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
			t.Fatal(err)
		}
	}
	for i, n := range lc.sizes {
		if n > limit {
			t.Fatalf("call %d sent %d tokens, above the limit of %d", i, n, limit)
		}
	}
	if next := lc.sizes[first]; next < limit/2 {
		t.Fatalf("once counted, the next request must fill the window again: %d of %d", next, limit)
	}
}

func TestPromptCeiling_ALargeUncountedMessageNeverFailsTheTurn(t *testing.T) {
	const window = 128_000
	sid := "sess-large-message"
	sess := newProjectingSessions(sid)
	seedLongConversation(t, sess, sid, 165, "and then?")
	lc := &ceilingLLM{lastAsk: "and then?"}
	counter := &heldTokenizer{release: make(chan struct{}), done: make(chan struct{}, 1)}
	e := newEngine(t, &stubApps{app: realDispatchApp()}, sess, lc)
	e.ModelWindowLookup = func(string) int { return window }
	e.PromptCounter = counter
	run := func() {
		t.Helper()
		if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
			t.Fatal(err)
		}
		if n := lc.sizes[len(lc.sizes)-1]; n > window-4096 {
			t.Fatalf("the request has %d tokens, above the limit of %d", n, window-4096)
		}
	}
	run()
	run()
	close(counter.release)
	time.Sleep(300 * time.Millisecond)
	run()
	run()
	if _, err := sess.AppendDurable(context.Background(), sessionstore.Event{
		Type: sessionstore.EventUserMessage, SessionID: sid, AppID: "rt3-app", UserID: "u",
		Message: &sessionstore.MessagePayload{Role: "user", Parts: []sessionstore.MessagePart{{
			Type: sessionstore.PartTypeText, Text: strings.Repeat("big tool ", 7000)}}},
	}); err != nil {
		t.Fatal(err)
	}
	run()
}
