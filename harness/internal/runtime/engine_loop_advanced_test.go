package runtime_test

import (
	"context"
	"errors"
	"fmt"
	goruntime "runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	runtimepkg "github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/decision"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

type recordingDispatcher struct {
	mu           sync.Mutex
	calls        []runtimepkg.ToolInvocation
	outcome      runtimepkg.ToolOutcome
	delay        time.Duration
	beforeReturn func(call runtimepkg.ToolInvocation)
}

func (r *recordingDispatcher) Dispatch(ctx context.Context, call runtimepkg.ToolInvocation) runtimepkg.ToolOutcome {
	r.mu.Lock()
	r.calls = append(r.calls, call)
	r.mu.Unlock()
	if r.delay > 0 {
		select {
		case <-time.After(r.delay):
		case <-ctx.Done():
			return runtimepkg.ToolOutcome{Status: "errored", Error: ctx.Err().Error()}
		}
	}
	if r.beforeReturn != nil {
		r.beforeReturn(call)
	}
	out := r.outcome
	if out.Status == "" {
		out.Status = "completed"
	}
	if len(out.Parts) == 0 {
		out.Parts = []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: "ok"}}
	}
	return out
}

func (r *recordingDispatcher) snapshot() []runtimepkg.ToolInvocation {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := make([]runtimepkg.ToolInvocation, len(r.calls))
	copy(cp, r.calls)
	return cp
}

type recordingProjectingSessions struct {
	*projectingSessions
	failOn      sessionstore.EventType
	failOnCount int
	failErr     error
	countSeen   int
}

func newRecordingSessions(sid string) *recordingProjectingSessions {
	return &recordingProjectingSessions{projectingSessions: newProjectingSessions(sid)}
}

func (r *recordingProjectingSessions) AppendDurable(ctx context.Context, ev sessionstore.Event) (uint64, error) {
	if r.failOn != "" && ev.Type == r.failOn {
		r.countSeen++
		if r.countSeen > r.failOnCount {
			return 0, r.failErr
		}
	}
	return r.projectingSessions.AppendDurable(ctx, ev)
}

func (r *recordingProjectingSessions) Append(ctx context.Context, ev sessionstore.Event) (uint64, error) {
	return r.recordingProjectingSessionsAppend(ctx, ev)
}

func (r *recordingProjectingSessions) recordingProjectingSessionsAppend(ctx context.Context, ev sessionstore.Event) (uint64, error) {
	if r.failOn != "" && ev.Type == r.failOn {
		r.countSeen++
		if r.countSeen > r.failOnCount {
			return 0, r.failErr
		}
	}
	return r.projectingSessions.Append(ctx, ev)
}

// These tests exercise the tool loop, not tool declaration. The runtime
// refuses a tool an app never declared, so they need a catalogue.
func loopTools() *runtimepkg.StaticToolCatalog {
	names := []string{"t", "t1", "t2", "t3", "t4", "t5", "t6", "a", "b", "c"}
	specs := make([]llm.ToolSpec, 0, len(names))
	for _, n := range names {
		specs = append(specs, llm.ToolSpec{Name: n})
	}
	return &runtimepkg.StaticToolCatalog{Tools: specs}
}

func TestAdvanced_EventOrderInvariant_PerTurn(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{
		responses: []*llm.ChatResponse{

			{ToolCalls: []llm.ChatToolCall{
				{ID: "r1-a", Name: "t1"},
				{ID: "r1-b", Name: "t2"},
			}},

			{ToolCalls: []llm.ChatToolCall{
				{ID: "r2-a", Name: "t3"},
			}},

			{ToolCalls: []llm.ChatToolCall{
				{ID: "r3-a", Name: "t4"},
				{ID: "r3-b", Name: "t5"},
				{ID: "r3-c", Name: "t6"},
			}},

			{Content: "done"},
		},
	}
	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = &recordingDispatcher{outcome: runtimepkg.ToolOutcome{Status: "completed"}}
	e.Tools = loopTools()

	if _, err := e.Run(context.Background(), runtimepkg.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	var lifecycle []sessionstore.EventType
	pendingResults := map[string]bool{}
	for _, ev := range sess.events {
		switch ev.Type {
		case sessionstore.EventAssistantMessage, sessionstore.EventToolCall, sessionstore.EventToolResult:
			lifecycle = append(lifecycle, ev.Type)
			if ev.Type == sessionstore.EventToolCall {
				pendingResults[ev.Tool.CallID] = true
			}
			if ev.Type == sessionstore.EventToolResult {
				if !pendingResults[ev.Tool.CallID] {
					t.Fatalf("tool_result for %q emitted with no preceding tool_call",
						ev.Tool.CallID)
				}
				delete(pendingResults, ev.Tool.CallID)
			}
		}
	}
	if len(pendingResults) > 0 {
		t.Fatalf("tool_calls without results : %v", pendingResults)
	}

	expected := []sessionstore.EventType{
		"assistant_message",
		"tool_call", "tool_call",
		"tool_result", "tool_result",
		"assistant_message",
		"tool_call",
		"tool_result",
		"assistant_message",
		"tool_call", "tool_call", "tool_call",
		"tool_result", "tool_result", "tool_result",
		"assistant_message",
	}
	if len(lifecycle) != len(expected) {
		t.Fatalf("lifecycle length : got %d want %d\nactual: %v", len(lifecycle), len(expected), lifecycle)
	}
	for i := range lifecycle {
		if lifecycle[i] != expected[i] {
			t.Fatalf("lifecycle[%d] : got %q want %q\nfull: %v", i, lifecycle[i], expected[i], lifecycle)
		}
	}
}

func TestAdvanced_CallID_RoundTrip(t *testing.T) {
	const rounds = 5
	const callsPerRound = 10

	var responses []*llm.ChatResponse
	for r := 0; r < rounds; r++ {
		var calls []llm.ChatToolCall
		for c := 0; c < callsPerRound; c++ {
			// Distinct arguments: these tests are about dispatch, not about the
			// guard that refuses the same call repeated within a turn.
			calls = append(calls, llm.ChatToolCall{
				ID:        fmt.Sprintf("r%d-c%d", r, c),
				Name:      "t",
				Arguments: map[string]any{"n": r*callsPerRound + c},
			})
		}
		responses = append(responses, &llm.ChatResponse{ToolCalls: calls})
	}
	responses = append(responses, &llm.ChatResponse{Content: "done"})

	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{responses: responses}
	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = &recordingDispatcher{outcome: runtimepkg.ToolOutcome{Status: "completed"}}
	e.Tools = loopTools()
	e.MaxToolIterations = rounds + 1

	if _, err := e.Run(context.Background(), runtimepkg.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	calls := map[string]int{}
	results := map[string]int{}
	for _, ev := range sess.events {
		if ev.Type == sessionstore.EventToolCall {
			calls[ev.Tool.CallID]++
		}
		if ev.Type == sessionstore.EventToolResult {
			results[ev.Tool.CallID]++
		}
	}
	totalExpected := rounds * callsPerRound
	if len(calls) != totalExpected {
		t.Fatalf("distinct call_ids in calls : %d want %d", len(calls), totalExpected)
	}
	if len(results) != totalExpected {
		t.Fatalf("distinct call_ids in results : %d want %d", len(results), totalExpected)
	}
	for id, n := range calls {
		if n != 1 {
			t.Errorf("call_id %q emitted %d EventToolCall (want 1)", id, n)
		}
		if results[id] != 1 {
			t.Errorf("call_id %q has %d EventToolResult (want 1)", id, results[id])
		}
	}

	if len(sess.state.ToolCalls) != totalExpected {
		t.Fatalf("state.ToolCalls : %d entries want %d", len(sess.state.ToolCalls), totalExpected)
	}
	for id, tc := range sess.state.ToolCalls {
		if tc.Status != "completed" {
			t.Errorf("state.ToolCalls[%q].Status = %q want completed", id, tc.Status)
		}
	}
}

func TestAdvanced_LLMSeesAllPriorToolResults(t *testing.T) {
	const rounds = 4

	var responses []*llm.ChatResponse
	for r := 0; r < rounds; r++ {
		responses = append(responses, &llm.ChatResponse{
			Content: fmt.Sprintf("round %d", r+1),
			ToolCalls: []llm.ChatToolCall{
				{ID: fmt.Sprintf("c%d", r+1), Name: "t"},
			},
		})
	}
	responses = append(responses, &llm.ChatResponse{Content: "final"})

	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{responses: responses}
	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = &recordingDispatcher{outcome: runtimepkg.ToolOutcome{
		Status: "completed",
		Parts:  []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: "ok"}},
	}}
	e.MaxToolIterations = rounds + 1

	if _, err := e.Run(context.Background(), runtimepkg.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	for i, req := range lc.allGots {
		k := i + 1
		toolMsgs := 0
		for _, m := range req.Messages {
			if m.Role == "tool" {
				toolMsgs++
			}
		}
		want := k - 1
		if toolMsgs != want {
			t.Errorf("iteration %d : got %d tool messages, want %d (full msgs=%+v)",
				k, toolMsgs, want, req.Messages)
		}
	}
}

func TestAdvanced_AToolCanEndTheTurn(t *testing.T) {
	ends := runtimepkg.ToolOutcome{Status: "completed", Metadata: map[string]any{"ends_turn": true}}
	for name, c := range map[string]struct {
		beside runtimepkg.ToolOutcome
		calls  int
	}{
		"the agent is not called again":             {runtimepkg.ToolOutcome{Status: "completed"}, 1},
		"unless a tool called beside it has failed": {runtimepkg.ToolOutcome{Status: "errored", Error: "down"}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			sess := newProjectingSessions("sess-1")
			lc := &stubLLM{responses: []*llm.ChatResponse{
				{ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "look"}, {ID: "c2", Name: "no_reply"}}},
				{Content: "Nothing to say."},
			}}
			e := newEngine(t, &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}, sess, lc)
			e.Dispatcher = outcomesByName{"look": c.beside, "no_reply": ends}
			if _, err := e.Run(context.Background(), runtimepkg.TurnInput{AppID: "app-1", SessionID: "sess-1", UserID: "u"}); err != nil {
				t.Fatal(err)
			}
			if len(lc.allGots) != c.calls {
				t.Fatalf("the model was called %d times, want %d", len(lc.allGots), c.calls)
			}
		})
	}
}

type outcomesByName map[string]runtimepkg.ToolOutcome

func (o outcomesByName) Dispatch(_ context.Context, call runtimepkg.ToolInvocation) runtimepkg.ToolOutcome {
	return o[call.Name]
}

func TestAdvanced_DispatcherCarriesAppAndUser(t *testing.T) {
	const N = 30
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")

	var calls []llm.ChatToolCall
	for i := 0; i < N; i++ {
		calls = append(calls, llm.ChatToolCall{ID: fmt.Sprintf("c%d", i), Name: "t", Arguments: map[string]any{"n": i}})
	}
	lc := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: calls},
		{Content: "done"},
	}}
	disp := &recordingDispatcher{outcome: runtimepkg.ToolOutcome{Status: "completed"}}
	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = disp
	e.Tools = loopTools()

	if _, err := e.Run(context.Background(), runtimepkg.TurnInput{
		AppID: "tagged-app", SessionID: "sess-1", UserID: "tagged-user",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	got := disp.snapshot()
	if len(got) != N {
		t.Fatalf("dispatch count : got %d want %d", len(got), N)
	}
	for _, inv := range got {
		if inv.AppID != "tagged-app" {
			t.Errorf("Dispatch AppID = %q want tagged-app (call=%s)", inv.AppID, inv.CallID)
		}
		if inv.UserID != "tagged-user" {
			t.Errorf("Dispatch UserID = %q want tagged-user (call=%s)", inv.UserID, inv.CallID)
		}
	}
}

type callerDispatcher struct{ from []decision.Caller }

func (d *callerDispatcher) Dispatch(ctx context.Context, _ runtimepkg.ToolInvocation) runtimepkg.ToolOutcome {
	d.from = append(d.from, decision.CallerFrom(ctx))
	return runtimepkg.ToolOutcome{Status: "completed"}
}

// A tool search asks the decision model from inside a tool call: the call must know whose turn it is.
func TestAdvanced_AToolCallKnowsTheTurnItsDecisionsAreFor(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	lc := &stubLLM{responses: []*llm.ChatResponse{{ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "t"}}}, {Content: "done"}}}
	disp := &callerDispatcher{}
	e := newEngine(t, apps, newProjectingSessions("sess-1"), lc)
	e.Dispatcher = disp
	e.Tools = loopTools()
	if _, err := e.Run(context.Background(), runtimepkg.TurnInput{AppID: "shop", SessionID: "sess-1", UserID: "u"}); err != nil {
		t.Fatal(err)
	}
	if len(disp.from) != 1 {
		t.Fatalf("%d calls, want 1", len(disp.from))
	}
	if c := disp.from[0]; c.AppID != "shop" || c.SessionID != "sess-1" || c.AgentID == "" {
		t.Fatalf("caller = %+v", c)
	}
}

func TestAdvanced_CtxCancel_PropagatesToDispatcher(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{ID: "slow-c", Name: "slow"}}},
		{Content: "(unreached)"},
	}}

	disp := &recordingDispatcher{
		delay:   1 * time.Second,
		outcome: runtimepkg.ToolOutcome{Status: "completed"},
	}
	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = disp
	e.Tools = loopTools()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	t0 := time.Now()
	_, err := e.Run(ctx, runtimepkg.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	})
	dur := time.Since(t0)

	if dur > 500*time.Millisecond {
		t.Fatalf("ctx cancel didn't propagate : Run took %v (dispatcher delay 1s)", dur)
	}

	if err != nil {
		t.Logf("Run returned (expected) error after %v : %v", dur, err)
	} else {
		ev := sess.find(sessionstore.EventToolResult)
		if ev == nil || ev.Tool == nil || ev.Tool.Status != "errored" {
			t.Fatalf("ctx cancel : no error from Run AND no errored tool_result (ev=%+v)", ev)
		}
		if !strings.Contains(ev.Tool.Error, "context") {
			t.Fatalf("tool error should mention context : %q", ev.Tool.Error)
		}
	}
}

func TestAdvanced_PersistenceFailure_MidLoop_AbortsCleanly(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newRecordingSessions("sess-1")
	sess.failOn = sessionstore.EventToolResult
	sess.failErr = errors.New("disk full")

	lc := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "t", Arguments: map[string]any{"id": "c1"}}}},
		{Content: "(unreached)"},
	}}
	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = &recordingDispatcher{outcome: runtimepkg.ToolOutcome{Status: "completed"}}
	e.Tools = loopTools()

	_, err := e.Run(context.Background(), runtimepkg.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	})
	if err == nil {
		t.Fatal("expected error on persistence failure, got nil")
	}
	if !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("error should wrap underlying : %v", err)
	}
}

func TestAdvanced_AdversarialLLM_100CallsInOneRound(t *testing.T) {
	if testing.Short() {
		t.Skip("100-call round bench-y ; skipped in -short")
	}
	const N = 100
	var calls []llm.ChatToolCall
	for i := 0; i < N; i++ {
		calls = append(calls, llm.ChatToolCall{ID: fmt.Sprintf("c%d", i), Name: "t", Arguments: map[string]any{"n": i}})
	}
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: calls},
		{Content: "done"},
	}}
	disp := &latencyDispatcher{delay: 20 * time.Millisecond, status: "completed"}
	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = disp
	e.Tools = loopTools()

	t0 := time.Now()
	if _, err := e.Run(context.Background(), runtimepkg.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	dur := time.Since(t0)

	if got := disp.maxInFlight.Load(); got < int32(N/2) {
		t.Fatalf("parallelism : maxInFlight=%d want at least N/2=%d (full parallel would be %d)",
			got, N/2, N)
	}
	if got := sess.count(sessionstore.EventToolResult); got != N {
		t.Fatalf("expected %d tool_results, got %d", N, got)
	}

	if dur > 500*time.Millisecond {
		t.Fatalf("100 parallel calls took %v (should be < 500ms ; serial would be ~2s)", dur)
	}
	t.Logf("100 parallel calls : wall=%v maxInFlight=%d", dur, disp.maxInFlight.Load())
}

func TestAdvanced_AdversarialLLM_NilMidLoop(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "t", Arguments: map[string]any{"id": "c1"}}}},
		nil,
	}}
	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = &recordingDispatcher{outcome: runtimepkg.ToolOutcome{Status: "completed"}}
	e.Tools = loopTools()

	_, err := e.Run(context.Background(), runtimepkg.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	})
	if err == nil {
		t.Fatal("expected error for nil response, got nil")
	}
	if !strings.Contains(err.Error(), "nil") {
		t.Fatalf("error should mention nil : %v", err)
	}
}

func TestAdvanced_AdversarialDispatcher_EmptyOutcome(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "t", Arguments: map[string]any{"id": "c1"}}}},
		{Content: "done"},
	}}

	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = &runtimepkg.StaticToolDispatcher{
		Outcomes: map[string]runtimepkg.ToolOutcome{"t": {}},
	}

	if _, err := e.Run(context.Background(), runtimepkg.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run failed on empty outcome : %v", err)
	}
	ev := sess.find(sessionstore.EventToolResult)
	if ev == nil || ev.Tool == nil {
		t.Fatal("no tool_result event")
	}
	if ev.Tool.Status == "" {
		t.Fatalf("engine should default Status when dispatcher leaves blank")
	}
	if ev.Tool.Status != "completed" && ev.Tool.Status != "errored" {
		t.Fatalf("Status must be completed|errored, got %q", ev.Tool.Status)
	}
}

func TestAdvanced_SeqMonotonicity_AcrossWholeTurn(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")

	var responses []*llm.ChatResponse
	for r := 0; r < 3; r++ {
		var calls []llm.ChatToolCall
		for c := 0; c < 3; c++ {
			calls = append(calls, llm.ChatToolCall{
				ID: fmt.Sprintf("r%d-c%d", r, c), Name: "t",
			})
		}
		responses = append(responses, &llm.ChatResponse{ToolCalls: calls})
	}
	responses = append(responses, &llm.ChatResponse{Content: "done"})
	lc := &stubLLM{responses: responses}
	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = &recordingDispatcher{outcome: runtimepkg.ToolOutcome{Status: "completed"}}
	e.Tools = loopTools()
	e.MaxToolIterations = 5

	if _, err := e.Run(context.Background(), runtimepkg.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if len(sess.events) == 0 {
		t.Fatal("no events")
	}

	for i, ev := range sess.events {
		want := uint64(i + 1)
		if ev.Seq != want {
			t.Fatalf("events[%d] (%s) Seq=%d want %d",
				i, ev.Type, ev.Seq, want)
		}
	}
}

func TestAdvanced_NoGoroutineLeak_SequentialTurns(t *testing.T) {
	if testing.Short() {
		t.Skip("goroutine leak test runs 200 turns ; skipped in -short")
	}

	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	disp := &recordingDispatcher{outcome: runtimepkg.ToolOutcome{Status: "completed"}}

	{
		sess := newProjectingSessions("warm")
		lc := &stubLLM{responses: []*llm.ChatResponse{
			{ToolCalls: []llm.ChatToolCall{{ID: "w", Name: "t", Arguments: map[string]any{"id": "w"}}}},
			{Content: "done"},
		}}
		e := newEngine(t, apps, sess, lc)
		e.Dispatcher = disp
		e.Tools = loopTools()
		if _, err := e.Run(context.Background(), runtimepkg.TurnInput{
			AppID: "app-1", SessionID: "warm", UserID: "u",
		}); err != nil {
			t.Fatal(err)
		}
	}
	goruntime.GC()
	time.Sleep(50 * time.Millisecond)
	base := goruntime.NumGoroutine()

	const N = 200
	for i := 0; i < N; i++ {
		sess := newProjectingSessions(fmt.Sprintf("s-%d", i))
		lc := &stubLLM{responses: []*llm.ChatResponse{
			{ToolCalls: []llm.ChatToolCall{
				{ID: "a", Name: "t", Arguments: map[string]any{"id": "a"}},
				{ID: "b", Name: "t", Arguments: map[string]any{"id": "b"}},
				{ID: "c", Name: "t", Arguments: map[string]any{"id": "c"}},
			}},
			{Content: "done"},
		}}
		e := newEngine(t, apps, sess, lc)
		e.Dispatcher = disp
		e.Tools = loopTools()
		if _, err := e.Run(context.Background(), runtimepkg.TurnInput{
			AppID: "app-1", SessionID: fmt.Sprintf("s-%d", i), UserID: "u",
		}); err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
	}
	goruntime.GC()
	time.Sleep(100 * time.Millisecond)
	after := goruntime.NumGoroutine()

	delta := after - base
	t.Logf("goroutines : base=%d after %d turns=%d (delta=%+d)", base, N, after, delta)

	if delta > 10 {
		t.Fatalf("goroutine leak suspected : +%d after %d turns", delta, N)
	}
}

func TestAdvanced_ConcurrentStress_RaceClean(t *testing.T) {
	if testing.Short() {
		t.Skip("concurrent stress test ; skipped in -short")
	}
	const N = 500
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	disp := &recordingDispatcher{outcome: runtimepkg.ToolOutcome{Status: "completed"}}

	var wg sync.WaitGroup
	wg.Add(N)
	errs := make(chan error, N)
	for i := 0; i < N; i++ {
		go func(i int) {
			defer wg.Done()
			sess := newProjectingSessions(fmt.Sprintf("s-%d", i))
			lc := &stubLLM{responses: []*llm.ChatResponse{
				{ToolCalls: []llm.ChatToolCall{
					{ID: "a", Name: "t", Arguments: map[string]any{"id": "a"}}, {ID: "b", Name: "t", Arguments: map[string]any{"id": "b"}}, {ID: "c", Name: "t", Arguments: map[string]any{"id": "c"}},
				}},
				{ToolCalls: []llm.ChatToolCall{
					{ID: "d", Name: "t", Arguments: map[string]any{"id": "d"}}, {ID: "e", Name: "t", Arguments: map[string]any{"id": "e"}},
				}},
				{ToolCalls: []llm.ChatToolCall{
					{ID: "f", Name: "t", Arguments: map[string]any{"id": "f"}},
				}},
				{Content: "done"},
			}}
			e := newEngine(t, apps, sess, lc)
			e.Dispatcher = disp
			e.Tools = loopTools()
			e.MaxToolIterations = 5
			if _, err := e.Run(context.Background(), runtimepkg.TurnInput{
				AppID: "app-1", SessionID: fmt.Sprintf("s-%d", i), UserID: fmt.Sprintf("u-%d", i%50),
			}); err != nil {
				errs <- fmt.Errorf("turn %d: %w", i, err)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	if got := len(disp.snapshot()); got != N*6 {
		t.Fatalf("dispatch count : got %d want %d", got, N*6)
	}
}

func TestAdvanced_CrossSession_P99HoldsUnderMixedLatencies(t *testing.T) {
	if testing.Short() {
		t.Skip("isolation p99 test ; skipped in -short")
	}
	const N = 20

	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	disp := &latencyDispatcher{delay: 50 * time.Millisecond, status: "completed"}

	latencies := make([]time.Duration, N)
	var wg sync.WaitGroup
	wg.Add(N)
	for i := 0; i < N; i++ {
		go func(i int) {
			defer wg.Done()
			sess := newProjectingSessions(fmt.Sprintf("s-%d", i))
			lc := &stubLLM{responses: []*llm.ChatResponse{
				{ToolCalls: []llm.ChatToolCall{
					{ID: "a", Name: "t", Arguments: map[string]any{"id": "a"}}, {ID: "b", Name: "t", Arguments: map[string]any{"id": "b"}}, {ID: "c", Name: "t", Arguments: map[string]any{"id": "c"}},
				}},
				{ToolCalls: []llm.ChatToolCall{
					{ID: "d", Name: "t", Arguments: map[string]any{"id": "d"}}, {ID: "e", Name: "t", Arguments: map[string]any{"id": "e"}}, {ID: "f", Name: "t", Arguments: map[string]any{"id": "f"}},
				}},
				{Content: "done"},
			}}
			e := newEngine(t, apps, sess, lc)
			e.Dispatcher = disp
			e.Tools = loopTools()
			e.MaxToolIterations = 3
			t0 := time.Now()
			_, _ = e.Run(context.Background(), runtimepkg.TurnInput{
				AppID: "app-1", SessionID: fmt.Sprintf("s-%d", i), UserID: fmt.Sprintf("u-%d", i),
			})
			latencies[i] = time.Since(t0)
		}(i)
	}
	wg.Wait()

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p50 := latencies[N/2]
	p99 := latencies[(N*99)/100]
	t.Logf("N=%d turns, 2 rounds × 3 calls × 50ms : p50=%v p99=%v", N, p50, p99)

	if p99 > 350*time.Millisecond {
		t.Fatalf("p99=%v exceeds 350ms ceiling : isolation is degrading under N=%d", p99, N)
	}
}

func TestAdvanced_AssistantParts_IntegrityAcrossRounds(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{responses: []*llm.ChatResponse{
		{
			Content: "round 1 text",
			ToolCalls: []llm.ChatToolCall{
				{ID: "r1-a", Name: "alpha", Arguments: map[string]any{"k": "v1"}},
				{ID: "r1-b", Name: "beta"},
			},
		},
		{
			Content: "round 2 text",
			ToolCalls: []llm.ChatToolCall{
				{ID: "r2-a", Name: "gamma", Arguments: map[string]any{"x": 42}},
			},
		},
		{Content: "final answer"},
	}}
	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = &recordingDispatcher{outcome: runtimepkg.ToolOutcome{Status: "completed"}}
	e.Tools = loopTools()

	if _, err := e.Run(context.Background(), runtimepkg.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	var assistants []sessionstore.Event
	for _, ev := range sess.events {
		if ev.Type == sessionstore.EventAssistantMessage {
			assistants = append(assistants, ev)
		}
	}
	if len(assistants) != 3 {
		t.Fatalf("want 3 assistant_message events, got %d", len(assistants))
	}

	r1 := assistants[0].Message
	gotTCs := countParts(r1.Parts, sessionstore.PartTypeToolCall)
	if gotTCs != 2 {
		t.Errorf("round 1 tool_call parts : %d want 2 (parts=%+v)", gotTCs, r1.Parts)
	}
	if !hasTextPartContaining(r1.Parts, "round 1 text") {
		t.Errorf("round 1 missing text part : %+v", r1.Parts)
	}

	r2 := assistants[1].Message
	if countParts(r2.Parts, sessionstore.PartTypeToolCall) != 1 {
		t.Errorf("round 2 tool_call count : %+v", r2.Parts)
	}
	var foundGamma bool
	for _, p := range r2.Parts {
		if p.Type == sessionstore.PartTypeToolCall && p.ToolCall != nil && p.ToolCall.Name == "gamma" {
			if v, ok := p.ToolCall.Args["x"]; !ok || fmt.Sprint(v) != "42" {
				t.Errorf("round 2 gamma args lost : %+v", p.ToolCall.Args)
			}
			foundGamma = true
		}
	}
	if !foundGamma {
		t.Error("round 2 gamma tool_call part not found")
	}

	rf := assistants[2].Message
	if countParts(rf.Parts, sessionstore.PartTypeToolCall) != 0 {
		t.Errorf("final assistant should have no tool_call parts : %+v", rf.Parts)
	}
}

func benchApp() *appmgr.RuntimeApp {
	return &appmgr.RuntimeApp{
		Meta: &appmgr.App{AppID: "app-1"},
		Definition: &schema.AppDefinition{
			Agents: []schema.Agent{{
				ID:    "primary",
				Brain: schema.Brain{Provider: "openai", Model: "gpt-4o-mini"},
			}},
		},
		BundleDir: "/tmp/app-1",
	}
}

func countParts(parts []sessionstore.MessagePart, t string) int {
	n := 0
	for _, p := range parts {
		if p.Type == t {
			n++
		}
	}
	return n
}

func hasTextPartContaining(parts []sessionstore.MessagePart, s string) bool {
	for _, p := range parts {
		if p.Type == sessionstore.PartTypeText && strings.Contains(p.Text, s) {
			return true
		}
	}
	return false
}

func BenchmarkAgentLoop_OneRoundOneCall(b *testing.B) {
	apps := &stubApps{app: benchApp()}
	disp := &runtimepkg.StaticToolDispatcher{Outcomes: map[string]runtimepkg.ToolOutcome{
		"t": {Status: "completed", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: "ok"}}},
	}}
	pool := benchPool()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sess := newProjectingSessions(fmt.Sprintf("s-%d", i))
		lc := &stubLLM{responses: []*llm.ChatResponse{
			{ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "t", Arguments: map[string]any{"id": "c1"}}}},
			{Content: "done"},
		}}
		e := &runtimepkg.Engine{
			Apps: apps, Sessions: sess, LLM: lc, Dispatcher: disp,
			Pool: pool, IDGen: benchIDGen(), Logger: discardLogger(),
		}
		if _, err := e.Run(context.Background(), runtimepkg.TurnInput{
			AppID: "app-1", SessionID: fmt.Sprintf("s-%d", i), UserID: "u",
		}); err != nil {
			b.Fatalf("run: %v", err)
		}
	}
}

func BenchmarkAgentLoop_TenCallsOneRound(b *testing.B) {
	apps := &stubApps{app: benchApp()}
	var calls []llm.ChatToolCall
	for i := 0; i < 10; i++ {
		calls = append(calls, llm.ChatToolCall{ID: fmt.Sprintf("c%d", i), Name: "t", Arguments: map[string]any{"n": i}})
	}
	disp := &runtimepkg.StaticToolDispatcher{Outcomes: map[string]runtimepkg.ToolOutcome{
		"t": {Status: "completed", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: "ok"}}},
	}}
	pool := benchPool()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sess := newProjectingSessions(fmt.Sprintf("s-%d", i))
		lc := &stubLLM{responses: []*llm.ChatResponse{
			{ToolCalls: calls},
			{Content: "done"},
		}}
		e := &runtimepkg.Engine{
			Apps: apps, Sessions: sess, LLM: lc, Dispatcher: disp,
			Pool: pool, IDGen: benchIDGen(), Logger: discardLogger(),
		}
		if _, err := e.Run(context.Background(), runtimepkg.TurnInput{
			AppID: "app-1", SessionID: fmt.Sprintf("s-%d", i), UserID: "u",
		}); err != nil {
			b.Fatalf("run: %v", err)
		}
	}
}

func BenchmarkAgentLoop_FiveRoundsOneCall(b *testing.B) {
	apps := &stubApps{app: benchApp()}
	disp := &runtimepkg.StaticToolDispatcher{Outcomes: map[string]runtimepkg.ToolOutcome{
		"t": {Status: "completed", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: "ok"}}},
	}}
	mkResps := func() []*llm.ChatResponse {
		var resps []*llm.ChatResponse
		for r := 0; r < 5; r++ {
			resps = append(resps, &llm.ChatResponse{
				ToolCalls: []llm.ChatToolCall{{ID: fmt.Sprintf("c%d", r), Name: "t"}},
			})
		}
		return append(resps, &llm.ChatResponse{Content: "done"})
	}
	pool := benchPool()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sess := newProjectingSessions(fmt.Sprintf("s-%d", i))
		e := &runtimepkg.Engine{
			Apps: apps, Sessions: sess, LLM: &stubLLM{responses: mkResps()}, Dispatcher: disp,
			Pool: pool, IDGen: benchIDGen(), Logger: discardLogger(),
			MaxToolIterations: 6,
		}
		if _, err := e.Run(context.Background(), runtimepkg.TurnInput{
			AppID: "app-1", SessionID: fmt.Sprintf("s-%d", i), UserID: "u",
		}); err != nil {
			b.Fatalf("run: %v", err)
		}
	}
}

var _ = goruntime.GOOS
var _ atomic.Int32
