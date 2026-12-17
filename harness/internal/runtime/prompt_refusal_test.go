package runtime_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/contextcompact"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
)

type strictLLM struct {
	mu    sync.Mutex
	limit int
	sizes []int
	// vague refuses without saying what the model takes.
	vague bool
	// tools is how many tool calls the model makes before it answers.
	tools int
	last  *llm.ChatRequest
}

func (s *strictLLM) Chat(_ context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := requestSize(req) * 2
	s.sizes = append(s.sizes, n)
	s.last = req
	if n > s.limit && s.vague {
		return nil, errors.New("prompt is too long")
	}
	if n > s.limit {
		return nil, fmt.Errorf("This model's maximum context length is %d tokens. However, your messages resulted in %d tokens.", s.limit, n)
	}
	if s.tools > 0 {
		s.tools--
		return &llm.ChatResponse{ToolCalls: []llm.ChatToolCall{{ID: fmt.Sprintf("c%d", s.tools), Name: "none.such"}}, Usage: llm.Usage{PromptTokens: n}}, nil
	}
	return &llm.ChatResponse{Content: "done", Usage: llm.Usage{PromptTokens: n}}, nil
}

func (s *strictLLM) refused() int {
	n := 0
	for _, size := range s.sizes {
		if size > s.limit {
			n++
		}
	}
	return n
}

type strategyCompactor struct {
	recordingCompactor
	strategies []string
}

func (c *strategyCompactor) CompactSession(ctx context.Context, sid, strategy string, keep int) error {
	c.strategies = append(c.strategies, strategy)
	return c.recordingCompactor.CompactSession(ctx, sid, strategy, keep)
}

func TestPromptRefusal_ARequestTheProviderRefusesIsSummarizedAndSentAgain(t *testing.T) {
	const window = 40_000
	sid := "sess-refused"
	sess := newProjectingSessions(sid)
	seedLongConversation(t, sess, sid, 100, "and then?")
	lc := &strictLLM{limit: window}
	e := newEngine(t, &stubApps{app: closedModelApp()}, sess, lc)
	e.ModelWindowLookup = func(string) int { return window }
	comp := &strategyCompactor{recordingCompactor: recordingCompactor{sess: sess}}
	e.Compactor = comp

	if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
		t.Fatalf("the turn failed instead of recovering: %v (requests of %v tokens)", err, lc.sizes)
	}
	t.Logf("requests: %v, strategies: %v", lc.sizes, comp.strategies)
	if len(lc.sizes) != 2 || lc.sizes[0] <= window || lc.sizes[1] > window {
		t.Fatalf("one request refused, then one accepted, got requests of %v tokens", lc.sizes)
	}
	cause := comp.causes[len(comp.causes)-1]
	if cause.Reason != contextcompact.CauseProviderRefused || cause.Provider != lc.sizes[0] || cause.Measured <= 0 || cause.Limit != window-4096 {
		t.Fatalf("the compaction says the provider refused %d tokens under a limit of %d: %+v", lc.sizes[0], window-4096, cause)
	}
	for _, c := range comp.causes[:len(comp.causes)-1] {
		if c.Reason != contextcompact.CauseThreshold || c.Measured < c.Trigger || c.Trigger <= 0 {
			t.Fatalf("a compaction during a turn fires at the compaction point: %+v", c)
		}
	}
	last := comp.strategies[len(comp.strategies)-1]
	if last != contextcompact.StrategySummarize {
		t.Fatalf("a refused conversation must be compacted with the app's strategy, got %q", last)
	}
}

func TestPromptRefusal_TheProvidersCountWinsOverTheEstimate(t *testing.T) {
	const window = 40_000
	sid := "sess-dense"
	sess := newProjectingSessions(sid)
	seedLongConversation(t, sess, sid, 30, "and then?")
	lc := &strictLLM{limit: window}
	e := newEngine(t, &stubApps{app: closedModelApp()}, sess, lc)
	e.ModelWindowLookup = func(string) int { return window }
	run := func() {
		t.Helper()
		if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
			t.Fatalf("%v (requests of %v tokens)", err, lc.sizes)
		}
	}
	run()
	seedLongConversation(t, sess, sid, 8, "and the deposit?")
	run()
	t.Logf("requests: %v", lc.sizes)
	if len(lc.sizes) != 2 {
		t.Fatalf("the provider's count shows the request is too long before it is sent, got requests of %v tokens", lc.sizes)
	}
}

type idleCompactor struct{ err error }

func (c idleCompactor) CompactSession(context.Context, string, string, int) error { return c.err }

func TestPromptRefusal_AConversationThatCannotBeSummarizedStillGetsAnAnswer(t *testing.T) {
	for name, compactor := range map[string]idleCompactor{"nothing to compact": {}, "the compaction fails": {err: errors.New("no summary")}} {
		for _, vague := range []bool{false, true} {
			sid := "sess-stuck"
			sess := newProjectingSessions(sid)
			seedLongConversation(t, sess, sid, 100, "and then?")
			lc := &strictLLM{limit: 40_000, vague: vague}
			e := newEngine(t, &stubApps{app: closedModelApp()}, sess, lc)
			e.Compactor = compactor
			if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
				t.Errorf("%s (vague=%v): the turn failed: %v, requests of %v tokens", name, vague, err, lc.sizes)
			}
			t.Logf("%s (vague=%v): %v", name, vague, lc.sizes)
		}
	}
}

func TestPromptRefusal_TheWindowTheProviderStatesHoldsForTheNextTurns(t *testing.T) {
	sid := "sess-wrong-catalog"
	sess := newProjectingSessions(sid)
	seedLongConversation(t, sess, sid, 100, "and then?")
	lc := &strictLLM{limit: 40_000}
	e := newEngine(t, &stubApps{app: closedModelApp()}, sess, lc)
	e.ModelWindowLookup = func(string) int { return 200_000 }
	e.Compactor = idleCompactor{}
	for range 3 {
		if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
			t.Fatalf("%v, requests of %v tokens", err, lc.sizes)
		}
	}
	if lc.refused() != 1 {
		t.Fatalf("the provider said once that the model takes 40000 tokens and was asked again for more: %v", lc.sizes)
	}
}

func TestPromptRefusal_ALongTurnRecoversEveryTime(t *testing.T) {
	sid := "sess-long-turn"
	sess := newProjectingSessions(sid)
	seedLongConversation(t, sess, sid, 100, "and then?")
	lc := &shrinkingLLM{strictLLM: strictLLM{limit: 40_000, tools: 2}}
	e := newEngine(t, &stubApps{app: closedModelApp()}, sess, lc)
	e.Compactor = idleCompactor{}
	if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
		t.Fatalf("the turn recovered once and failed the next time: %v, requests of %v tokens", err, lc.sizes)
	}
	t.Logf("requests: %v", lc.sizes)
}

type shrinkingLLM struct{ strictLLM }

func (s *shrinkingLLM) Chat(ctx context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	resp, err := s.strictLLM.Chat(ctx, req)
	if err == nil {
		s.limit = s.limit * 2 / 3
	}
	return resp, err
}

func TestPromptRefusal_ASecretStaysMaskedInTheRequestSentAgain(t *testing.T) {
	sid := "sess-masked"
	sess := newProjectingSessions(sid)
	seedUser(t, sess, "mw-refused", sid, "my password=hunter2 please help")
	lc := &strictLLM{limit: 0, vague: true}
	e := newEngine(t, &stubApps{app: mwApp("mw-refused", []schema.MiddlewareEntry{{Name: "mask_secrets"}})}, sess, lc)
	e.Compactor = idleCompactor{}
	_, _ = e.Run(context.Background(), runtime.TurnInput{AppID: "mw-refused", SessionID: sid, UserID: "u"})
	if len(lc.sizes) < 2 {
		t.Fatalf("the request was not sent again: %v", lc.sizes)
	}
	for _, m := range lc.last.Messages {
		if strings.Contains(m.Content, "hunter2") {
			t.Fatalf("the secret reached the model after a refusal: %q", m.Content)
		}
	}
}

// A name can hide another vocabulary than the one the engine counts with. Once the provider has refused a request the
// engine measured as fitting, or counted much more than the engine, its counts weigh as the provider's.
func TestPromptRefusal_AProviderThatCountsMoreThanTheEngineIsRefusedOnlyOnceOrTwice(t *testing.T) {
	sid := "sess-drift"
	sess := newProjectingSessions(sid)
	seedLongConversation(t, sess, sid, 100, "and then?")
	lc := &strictLLM{limit: 40_000}
	e := newEngine(t, &stubApps{app: realDispatchApp()}, sess, lc)
	e.ModelWindowLookup = func(string) int { return 40_000 }
	e.Compactor = idleCompactor{}
	for range 4 {
		if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
			t.Fatalf("%v, requests of %v tokens", err, lc.sizes)
		}
	}
	if n := lc.refused(); n > 2 {
		t.Fatalf("%d requests refused: %v", n, lc.sizes)
	}
	if last := lc.sizes[len(lc.sizes)-1]; last > 40_000 || last < 20_000 {
		t.Fatalf("the window must be used without going over it, the last request holds %d tokens: %v", last, lc.sizes)
	}
	t.Logf("requests: %v", lc.sizes)
}
