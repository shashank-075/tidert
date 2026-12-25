package runtime_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	dgruntime "github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

type scriptedLLM struct {
	mu      sync.Mutex
	calls   int
	seen    []string
	onFirst func()
}

func (s *scriptedLLM) Chat(_ context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	s.mu.Lock()
	s.calls++
	n := s.calls
	var b strings.Builder
	for _, m := range req.Messages {
		b.WriteString(m.Content)
		for _, p := range m.Parts {
			b.WriteString(p.Text)
		}
		b.WriteString("\n")
	}
	s.seen = append(s.seen, b.String())
	first := s.onFirst
	s.onFirst = nil
	s.mu.Unlock()
	if first != nil {
		first()
	}
	return &llm.ChatResponse{Content: fmt.Sprintf("ANSWER-%d", n), Model: "m", Usage: llm.Usage{PromptTokens: 5, CompletionTokens: 1, TotalTokens: 6}}, nil
}

func TestRunSubAgent_AMessageThatArrivesAfterItsLastStepIsStillRead(t *testing.T) {
	app := secApp("ma-app", &schema.CapabilitiesConfig{DefaultPolicy: schema.CapAuto}, nil)
	sess := newMultiProjecting()
	var (
		mu      sync.Mutex
		pending []string
		subSID  string
		drains  int
	)
	lc := &scriptedLLM{}
	lc.onFirst = func() {
		mu.Lock()
		pending = append(pending, "WARMER_TONE_PLEASE")
		mu.Unlock()
	}
	e := newEngine(t, &stubApps{app: app}, sess, lc)
	e.DrainMidTurnInject = func(ctx context.Context, sid, appID string) bool {
		mu.Lock()
		drains++
		if sid != subSID || len(pending) == 0 {
			mu.Unlock()
			return false
		}
		msgs := pending
		pending = nil
		mu.Unlock()
		for _, text := range msgs {
			if _, err := sess.AppendDurable(ctx, sessionstore.Event{
				Type: sessionstore.EventUserMessage, SessionID: sid, AppID: appID, UserID: "u",
				Message: &sessionstore.MessagePayload{Role: "user", Content: text},
			}); err != nil {
				t.Error(err)
			}
		}
		return true
	}
	sessHook := func(sid string) {
		mu.Lock()
		subSID = sid
		mu.Unlock()
	}
	runID := "main#0123456789abcdef"
	sessHook("parent-sess::agent::" + runID)

	res, err := e.RunSubAgent(context.Background(), dgruntime.SubAgentSpec{
		AppID: "ma-app", ParentSession: "parent-sess", UserID: "u", AgentID: "main", RunID: runID,
		Task: "draft the reply to Lena",
	})
	if err != nil {
		t.Fatalf("RunSubAgent: %v", err)
	}
	if res.Session != subSID {
		t.Fatalf("the run's session is %q, the test expected %q", res.Session, subSID)
	}
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if lc.calls != 2 {
		t.Fatalf("the model was called %d times, want 2: the run ended without reading the message that came after its last step", lc.calls)
	}
	if !strings.Contains(lc.seen[1], "WARMER_TONE_PLEASE") {
		t.Fatalf("the second step did not see the message:\n%s", lc.seen[1])
	}
	if res.Content != "ANSWER-2" || res.Status != "completed" {
		t.Fatalf("the run's result is %q (%s), want the answer that read the message, ANSWER-2", res.Content, res.Status)
	}
	st, _ := sess.State(subSID)
	var users []string
	for _, m := range st.Snapshot().Messages {
		if m.Role == "user" {
			users = append(users, m.Content)
		}
	}
	if len(users) != 2 || !strings.Contains(users[1], "WARMER_TONE_PLEASE") {
		t.Fatalf("the run's conversation holds the user messages %q, want the task then the message", users)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(pending) != 0 {
		t.Fatalf("messages left unread: %q", pending)
	}
}

func TestRunSubAgent_WithNothingToReadItRunsOneTurn(t *testing.T) {
	app := secApp("ma-app", &schema.CapabilitiesConfig{DefaultPolicy: schema.CapAuto}, nil)
	sess := newMultiProjecting()
	lc := &scriptedLLM{}
	e := newEngine(t, &stubApps{app: app}, sess, lc)
	asked := 0
	e.DrainMidTurnInject = func(context.Context, string, string) bool { asked++; return false }
	res, err := e.RunSubAgent(context.Background(), dgruntime.SubAgentSpec{
		AppID: "ma-app", ParentSession: "parent-sess", UserID: "u", AgentID: "main", Task: "draft",
	})
	if err != nil {
		t.Fatal(err)
	}
	if lc.calls != 1 || res.Content != "ANSWER-1" {
		t.Fatalf("calls=%d content=%q, want one turn", lc.calls, res.Content)
	}
	if asked < 2 {
		t.Fatalf("the inbox was checked %d times, want at least at the step and once after the turn", asked)
	}
}
