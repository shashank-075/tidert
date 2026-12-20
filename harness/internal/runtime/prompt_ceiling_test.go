package runtime_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/tokencount"
)

// countTokens is what the model of these tests counts: the same as the engine, which is exact for it.
func countTokens(s string) int { return tokencount.NearestCount(s, "gpt-4o-mini") }

// closedModelApp runs a model whose maker publishes no tokenizer: only its provider can count for it.
func closedModelApp() *appmgr.RuntimeApp {
	app := realDispatchApp()
	app.Definition.Agents[0].Brain.Model = "claude-sonnet-5-5"
	return app
}

type fakeTokenizer struct{ calls atomic.Int32 }

func (f *fakeTokenizer) CountTexts(_ context.Context, _, _, _ string, texts []string) ([]int, error) {
	f.calls.Add(1)
	out := make([]int, len(texts))
	for i, t := range texts {
		out[i] = countTokens(t)
	}
	return out, nil
}

type ceilingLLM struct {
	mu        sync.Mutex
	sizes     []int
	withNote  int
	withAsk   int
	lastAsk   string
	maxOutput []int
}

func requestSize(req *llm.ChatRequest) int {
	n := 0
	for _, m := range req.Messages {
		n += 6 + countTokens(m.Content)
		for _, p := range m.Parts {
			n += countTokens(p.Text)
		}
		for _, tc := range m.ToolCalls {
			raw, _ := json.Marshal(tc.Arguments)
			n += countTokens(tc.Name) + countTokens(string(raw))
		}
	}
	for _, t := range req.Tools {
		raw, _ := json.Marshal(t.Parameters)
		n += countTokens(t.Name) + countTokens(t.Description) + countTokens(string(raw))
	}
	return n
}

func (c *ceilingLLM) Chat(_ context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	size := requestSize(req)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sizes = append(c.sizes, size)
	if req.MaxTokens != nil {
		c.maxOutput = append(c.maxOutput, *req.MaxTokens)
	}
	for _, m := range req.Messages {
		text := m.Content
		for _, p := range m.Parts {
			text += p.Text
		}
		if strings.Contains(text, "outside this view") {
			c.withNote++
		}
		if strings.Contains(text, c.lastAsk) {
			c.withAsk++
		}
	}
	return &llm.ChatResponse{Content: "done", Usage: llm.Usage{PromptTokens: size}}, nil
}

func seedLongConversation(t *testing.T, sess *projectingSessions, sid string, pairs int, ask string) {
	t.Helper()
	add := func(ev sessionstore.Event) {
		ev.SessionID, ev.AppID, ev.UserID = sid, "rt3-app", "u"
		if _, err := sess.AppendDurable(context.Background(), ev); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	body := strings.Repeat("the client confirmed the delivery address and the invoice amount ", 16)
	for i := range pairs {
		add(sessionstore.Event{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{
			Role: "user", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: fmt.Sprintf("note %d: %s", i, body)}}}})
		add(sessionstore.Event{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{
			Role: "assistant", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: fmt.Sprintf("noted %d: %s", i, body)}}}})
	}
	add(sessionstore.Event{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{
		Role: "user", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: ask}}}})
}

func TestPromptCeiling_ARequestNeverExceedsTheModelLimit(t *testing.T) {
	const window = 40_000
	limit := window - 4096
	sid := "sess-ceiling"
	sess := newProjectingSessions(sid)
	ask := "which invoice did we agree on last week?"
	seedLongConversation(t, sess, sid, 300, ask)

	lc := &ceilingLLM{lastAsk: ask}
	counter := &fakeTokenizer{}
	e := newEngine(t, &stubApps{app: realDispatchApp()}, sess, lc)
	e.ModelWindowLookup = func(string) int { return window }
	e.PromptCounter = counter

	for turn := range 3 {
		if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
			t.Fatalf("turn %d: %v", turn, err)
		}
	}
	if len(lc.sizes) == 0 {
		t.Fatal("the model was never called")
	}
	for i, n := range lc.sizes {
		if n > limit {
			t.Fatalf("call %d sent %d tokens, above the model limit of %d", i, n, limit)
		}
		if n < limit/2 {
			t.Fatalf("call %d sent %d tokens: fitting threw away far more than needed (limit %d)", i, n, limit)
		}
	}
	if lc.withNote != len(lc.sizes) {
		t.Fatalf("%d of %d calls told the model that older messages are out of view", lc.withNote, len(lc.sizes))
	}
	if lc.withAsk < len(lc.sizes) {
		t.Fatalf("the user's request was missing from %d calls", len(lc.sizes)-lc.withAsk)
	}
	for i, out := range lc.maxOutput {
		if out+lc.sizes[i] > window {
			t.Fatalf("call %d asked for %d output tokens on top of %d input in a %d window", i, out, lc.sizes[i], window)
		}
	}
	if n := counter.calls.Load(); n != 0 {
		t.Fatalf("a model with a public tokenizer is counted in the process, the provider's counter was asked %d times", n)
	}
}

func TestPromptCeiling_AConversationThatFitsIsSentWhole(t *testing.T) {
	sid := "sess-fits"
	sess := newProjectingSessions(sid)
	ask := "and the second one?"
	seedLongConversation(t, sess, sid, 3, ask)

	lc := &ceilingLLM{lastAsk: ask}
	e := newEngine(t, &stubApps{app: realDispatchApp()}, sess, lc)
	e.ModelWindowLookup = func(string) int { return 200_000 }
	e.PromptCounter = &fakeTokenizer{}
	if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
		t.Fatal(err)
	}
	if lc.withNote != 0 {
		t.Fatal("nothing must be put out of view when the conversation fits")
	}
}

func TestPromptCeiling_WithoutAnExactCounterTheBoundStillHolds(t *testing.T) {
	const window = 40_000
	limit := window - 4096
	sid := "sess-bound"
	sess := newProjectingSessions(sid)
	ask := "what did we decide about the deposit?"
	seedLongConversation(t, sess, sid, 300, ask)

	lc := &ceilingLLM{lastAsk: ask}
	e := newEngine(t, &stubApps{app: closedModelApp()}, sess, lc)
	e.ModelWindowLookup = func(string) int { return window }
	if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
		t.Fatal(err)
	}
	for i, n := range lc.sizes {
		if n > limit {
			t.Fatalf("call %d sent %d tokens, above the model limit of %d", i, n, limit)
		}
	}
	if lc.withAsk < len(lc.sizes) {
		t.Fatal("the user's request must always be sent")
	}
}

// Production 15/12: a DeepSeek request of 68,919 tokens counted by the provider was measured at 256,041 by the runtime,
// which counted a byte for a token where it had no tokenizer, compacted and cut the running turn. The provider's own
// count of the last request is the measure now: a conversation that fits is sent whole, without a tokenizer.
func TestPromptCeiling_TheProvidersCountIsTheMeasure(t *testing.T) {
	const window = 40_000
	sid := "sess-real"
	sess := newProjectingSessions(sid)
	ask := "and the deposit?"
	seedLongConversation(t, sess, sid, 30, "earlier question")
	lc := &ceilingLLM{lastAsk: ask}
	var real int
	st, _ := sess.State(sid)
	for _, m := range st.Snapshot().Messages {
		for _, part := range m.Parts {
			real += 6 + countTokens(part.Text)
		}
	}
	if bytes := 4 * real; bytes < window || real > window/2 {
		t.Fatalf("the conversation must fit for real (%d tokens) and not when a byte is a token (%d)", real, bytes)
	}
	if _, err := sess.AppendDurable(context.Background(), sessionstore.Event{Type: sessionstore.EventTokenUsage, SessionID: sid, AppID: "rt3-app", UserID: "u",
		Cost: &sessionstore.CostPayload{TokensIn: int64(real), ContextTokens: int64(real + 50)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.AppendDurable(context.Background(), sessionstore.Event{Type: sessionstore.EventUserMessage, SessionID: sid, AppID: "rt3-app", UserID: "u",
		Message: &sessionstore.MessagePayload{Role: "user", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: ask}}}}); err != nil {
		t.Fatal(err)
	}
	e := newEngine(t, &stubApps{app: realDispatchApp()}, sess, lc)
	e.ModelWindowLookup = func(string) int { return window }
	if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
		t.Fatal(err)
	}
	if lc.withNote > 0 {
		t.Fatal("a conversation that fits must be sent whole: nothing out of view")
	}
	if len(lc.sizes) == 0 || lc.sizes[0] < real {
		t.Fatalf("the whole conversation must be sent: %v, real %d", lc.sizes, real)
	}
}
