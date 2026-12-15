package runtime_test

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

type projectingSessions struct {
	state     *sessionstore.SessionState
	appendSeq uint64
	events    []sessionstore.Event
	mu        sync.Mutex
}

func newProjectingSessions(sid string) *projectingSessions {
	return &projectingSessions{state: sessionstore.NewSessionState(sid)}
}

func (p *projectingSessions) State(_ string) (*sessionstore.SessionState, error) {
	return p.state, nil
}

func (p *projectingSessions) AppendDurable(_ context.Context, ev sessionstore.Event) (uint64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.appendSeq++
	ev.Seq = p.appendSeq
	if ev.TsUnixNano == 0 {
		ev.TsUnixNano = time.Now().UnixNano()
	}
	p.events = append(p.events, ev)
	sessionstore.Apply(p.state, &ev)
	return p.appendSeq, nil
}

func (p *projectingSessions) Append(ctx context.Context, ev sessionstore.Event) (uint64, error) {
	return p.AppendDurable(ctx, ev)
}

func (p *projectingSessions) count(t sessionstore.EventType) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for i := range p.events {
		if p.events[i].Type == t {
			n++
		}
	}
	return n
}

func (p *projectingSessions) find(t sessionstore.EventType) *sessionstore.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.events {
		if p.events[i].Type == t {
			ev := p.events[i]
			return &ev
		}
	}
	return nil
}

func TestLoop_NoToolCalls_TerminatesAfterOneRound(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{
		responses: []*llm.ChatResponse{
			{Content: "final answer", Model: "gpt-4o-mini"},
		},
	}

	e := newEngine(t, apps, sess, lc)
	if _, err := e.Run(context.Background(), runtime.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := sess.count(sessionstore.EventAssistantMessage); got != 1 {
		t.Fatalf("expected 1 assistant message, got %d", got)
	}
	if got := sess.count(sessionstore.EventToolCall); got != 0 {
		t.Fatalf("expected 0 tool_call events, got %d", got)
	}
	if got := sess.count(sessionstore.EventToolResult); got != 0 {
		t.Fatalf("expected 0 tool_result events, got %d", got)
	}
	if lc.calls != 1 {
		t.Fatalf("expected exactly 1 LLM call, got %d", lc.calls)
	}
}

func TestLoop_SingleToolRound_DispatchesAndFeedsBack(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{
		responses: []*llm.ChatResponse{
			{
				Content: "let me search",
				ToolCalls: []llm.ChatToolCall{
					{ID: "c1", Type: "function", Name: "web_search", Arguments: map[string]any{"q": "paris"}},
				},
				Model: "gpt-4o-mini",
			},
			{Content: "The capital is Paris.", Model: "gpt-4o-mini"},
		},
	}
	disp := &runtime.StaticToolDispatcher{
		Outcomes: map[string]runtime.ToolOutcome{
			"web_search": {
				Status: "completed",
				Parts:  []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: "Paris is the capital of France."}},
			},
		},
	}

	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = disp
	if _, err := e.Run(context.Background(), runtime.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if lc.calls != 2 {
		t.Fatalf("expected 2 LLM calls (tool round + final), got %d", lc.calls)
	}
	if got := sess.count(sessionstore.EventToolCall); got != 1 {
		t.Fatalf("expected 1 tool_call, got %d", got)
	}
	if got := sess.count(sessionstore.EventToolResult); got != 1 {
		t.Fatalf("expected 1 tool_result, got %d", got)
	}
	if got := sess.count(sessionstore.EventAssistantMessage); got != 2 {
		t.Fatalf("expected 2 assistant_messages, got %d", got)
	}

	if lc.got == nil {
		t.Fatal("no LLM request captured")
	}
	foundTool := false
	for _, m := range lc.got.Messages {
		if m.Role == "tool" {
			foundTool = true
		}
	}
	if !foundTool {
		t.Fatalf("second LLM call missing tool result in messages : %+v", lc.got.Messages)
	}

	ev := sess.find(sessionstore.EventToolResult)
	if ev == nil || ev.Tool == nil || len(ev.Tool.Parts) != 1 {
		t.Fatalf("tool_result event malformed : %+v", ev)
	}
	if ev.Tool.Parts[0].Text != "Paris is the capital of France." {
		t.Fatalf("tool result text lost : %q", ev.Tool.Parts[0].Text)
	}
}

func TestLoop_MultipleToolCalls_DispatchedInParallel(t *testing.T) {
	const callDur = 50 * time.Millisecond
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{
		responses: []*llm.ChatResponse{
			{
				ToolCalls: []llm.ChatToolCall{
					{ID: "a", Name: "t_a"},
					{ID: "b", Name: "t_b"},
					{ID: "c", Name: "t_c"},
				},
			},
			{Content: "done"},
		},
	}
	disp := &latencyDispatcher{delay: callDur, status: "completed"}

	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = disp

	t0 := time.Now()
	if _, err := e.Run(context.Background(), runtime.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	dur := time.Since(t0)
	t.Logf("3 tools × %v each — wall %v ; maxInFlight=%d", callDur, dur, disp.maxInFlight.Load())

	if got := disp.maxInFlight.Load(); got != 3 {
		t.Fatalf("parallel dispatch broken : maxInFlight=%d want 3", got)
	}
	if got := disp.dispatched.Load(); got != 3 {
		t.Fatalf("expected 3 dispatches, got %d", got)
	}
	if got := sess.count(sessionstore.EventToolCall); got != 3 {
		t.Fatalf("expected 3 tool_call events, got %d", got)
	}
	if got := sess.count(sessionstore.EventToolResult); got != 3 {
		t.Fatalf("expected 3 tool_result events, got %d", got)
	}
}

func TestLoop_ToolError_FlowsBackToLLM(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{
		responses: []*llm.ChatResponse{
			{ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "broken_tool"}}},
			{Content: "I cannot proceed because the tool failed."},
		},
	}
	disp := &runtime.StaticToolDispatcher{
		Outcomes: map[string]runtime.ToolOutcome{
			"broken_tool": {
				Status: "errored",
				Error:  "remote service returned 503",
			},
		},
	}

	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = disp
	if _, err := e.Run(context.Background(), runtime.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	ev := sess.find(sessionstore.EventToolResult)
	if ev == nil || ev.Tool == nil {
		t.Fatal("no tool_result emitted")
	}
	if ev.Tool.Status != "errored" {
		t.Fatalf("tool_result status: %q want errored", ev.Tool.Status)
	}
	if ev.Tool.Error != "remote service returned 503" {
		t.Fatalf("tool_result error lost: %q", ev.Tool.Error)
	}
	if lc.calls != 2 {
		t.Fatalf("expected 2 LLM calls, got %d", lc.calls)
	}
}

func TestLoop_MaxIterations_HardCap(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")

	const cap = 3
	resps := make([]*llm.ChatResponse, cap)
	for i := range resps {
		resps[i] = &llm.ChatResponse{
			ToolCalls: []llm.ChatToolCall{{ID: fmt.Sprintf("c%d", i), Name: "stuck"}},
		}
	}
	lc := &stubLLM{responses: resps}
	disp := &runtime.StaticToolDispatcher{
		Outcomes: map[string]runtime.ToolOutcome{"stuck": {Status: "completed"}},
	}

	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = disp
	e.MaxToolIterations = cap

	res, err := e.Run(context.Background(), runtime.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if lc.calls != cap {
		t.Fatalf("expected exactly %d LLM calls (capped), got %d", cap, lc.calls)
	}
	if got := sess.count(sessionstore.EventToolCall); got != cap {
		t.Fatalf("expected %d tool_call events, got %d", cap, got)
	}

	if res == nil || !strings.Contains(res.Content, "stopped after") {
		t.Fatalf("hitting the cap must surface a visible note, got result %+v", res)
	}
}

func TestLoop_NoDispatcher_FallsBackToNoop(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{
		responses: []*llm.ChatResponse{
			{ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "anything"}}},
			{Content: "couldn't run tool"},
		},
	}

	e := newEngine(t, apps, sess, lc)

	if _, err := e.Run(context.Background(), runtime.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	ev := sess.find(sessionstore.EventToolResult)
	if ev == nil || ev.Tool == nil {
		t.Fatal("no tool_result emitted")
	}
	if ev.Tool.Status != "errored" {
		t.Fatalf("noop dispatcher should yield errored, got %q", ev.Tool.Status)
	}
}

type latencyDispatcher struct {
	delay       time.Duration
	status      string
	dispatched  atomic.Int32
	maxInFlight atomic.Int32
	inFlight    atomic.Int32
}

func (d *latencyDispatcher) Dispatch(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	cur := d.inFlight.Add(1)
	defer d.inFlight.Add(-1)
	for {
		m := d.maxInFlight.Load()
		if cur <= m {
			break
		}
		if d.maxInFlight.CompareAndSwap(m, cur) {
			break
		}
	}
	d.dispatched.Add(1)
	select {
	case <-time.After(d.delay):
	case <-ctx.Done():
		return runtime.ToolOutcome{Status: "errored", Error: ctx.Err().Error()}
	}
	st := d.status
	if st == "" {
		st = "completed"
	}
	return runtime.ToolOutcome{
		Status: st,
		Parts:  []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: "ok"}},
	}
}

type swallowTimeoutDispatcher struct{ canceled atomic.Bool }

func (d *swallowTimeoutDispatcher) Dispatch(ctx context.Context, _ runtime.ToolInvocation) runtime.ToolOutcome {
	<-ctx.Done()
	d.canceled.Store(true)
	return runtime.ToolOutcome{}
}

func toolRoleContent(msgs []llm.ChatMessage) string {
	for _, m := range msgs {
		if m.Role == "tool" {
			return m.Content
		}
	}
	return ""
}

func TestLoop_PerToolTimeout_LeafToolCancelledLoopContinues(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{
		responses: []*llm.ChatResponse{
			{ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "filesystem.grep", Arguments: map[string]any{}}}},
			{Content: "recovered after the tool timed out"},
		},
	}
	disp := &swallowTimeoutDispatcher{}

	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = disp
	e.ToolTimeout = 60 * time.Millisecond

	t0 := time.Now()
	if _, err := e.Run(context.Background(), runtime.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !disp.canceled.Load() {
		t.Fatal("the per-tool timeout never cancelled the tool dispatch")
	}
	if lc.calls != 2 {
		t.Fatalf("loop did not continue past the timed-out tool: %d LLM calls (want 2)", lc.calls)
	}
	if d := time.Since(t0); d > time.Second {
		t.Fatalf("timeout took too long to fire: %v", d)
	}

	if got := toolRoleContent(lc.got.Messages); !strings.Contains(got, "per-call time limit") {
		t.Fatalf("timed-out tool result not surfaced to the model: %q", got)
	}
}

func TestLoop_PerToolTimeout_ExemptToolNotCapped(t *testing.T) {
	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}
	sess := newProjectingSessions("sess-1")
	lc := &stubLLM{
		responses: []*llm.ChatResponse{
			{ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "ask_user", Arguments: map[string]any{}}}},
			{Content: "got the answer"},
		},
	}

	disp := &latencyDispatcher{delay: 120 * time.Millisecond, status: "completed"}

	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = disp
	e.ToolTimeout = 30 * time.Millisecond

	if _, err := e.Run(context.Background(), runtime.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if lc.calls != 2 {
		t.Fatalf("loop did not complete with the exempt tool: %d LLM calls (want 2)", lc.calls)
	}
	if got := toolRoleContent(lc.got.Messages); strings.Contains(got, "per-call time limit") {
		t.Fatalf("ask_user was wrongly capped by the per-tool timeout: %q", got)
	}
}

func TestLoop_Isolation_SlowToolDoesNotBlockOtherSessions(t *testing.T) {
	if testing.Short() {
		t.Skip("isolation test takes ~500ms ; skipped in -short")
	}

	const slowDur = 500 * time.Millisecond
	const fastDur = 5 * time.Millisecond
	const fastN = 50

	apps := &stubApps{app: okApp(t, "", "", schema.Brain{Provider: "openai", Model: "gpt-4o-mini"})}

	disp := &mixedDispatcher{
		slow: &latencyDispatcher{delay: slowDur, status: "completed"},
		fast: &latencyDispatcher{delay: fastDur, status: "completed"},
	}

	mkLLM := func() *stubLLM {
		return &stubLLM{
			responses: []*llm.ChatResponse{
				{ToolCalls: []llm.ChatToolCall{{ID: "c1", Name: "fast_tool"}}},
				{Content: "done"},
			},
		}
	}
	mkSlowLLM := func() *stubLLM {
		return &stubLLM{
			responses: []*llm.ChatResponse{
				{ToolCalls: []llm.ChatToolCall{{ID: "c-slow", Name: "slow_tool"}}},
				{Content: "done"},
			},
		}
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sess := newProjectingSessions("slow-sess")
		e := &runtime.Engine{
			Apps: apps, Sessions: sess, LLM: mkSlowLLM(),
			Dispatcher: disp,
			Logger:     discardLogger(),
		}
		_, _ = e.Run(context.Background(), runtime.TurnInput{
			AppID: "app-1", SessionID: "slow-sess", UserID: "u-slow",
		})
	}()

	time.Sleep(10 * time.Millisecond)

	latencies := make([]time.Duration, fastN)
	wg.Add(fastN)
	for i := 0; i < fastN; i++ {
		go func(i int) {
			defer wg.Done()
			sess := newProjectingSessions(fmt.Sprintf("fast-%d", i))
			e := &runtime.Engine{
				Apps: apps, Sessions: sess, LLM: mkLLM(),
				Dispatcher: disp,
				Logger:     discardLogger(),
			}
			t0 := time.Now()
			_, _ = e.Run(context.Background(), runtime.TurnInput{
				AppID: "app-1", SessionID: fmt.Sprintf("fast-%d", i), UserID: fmt.Sprintf("u-%d", i),
			})
			latencies[i] = time.Since(t0)
		}(i)
	}
	wg.Wait()

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p50 := latencies[fastN/2]
	p99 := latencies[(fastN*99)/100]

	t.Logf("fast sessions p50=%v p99=%v (slow tool grinding %v)", p50, p99, slowDur)

	if p99 > 100*time.Millisecond {
		t.Fatalf("ISOLATION BROKEN : fast p99=%v while slow tool grinds %v", p99, slowDur)
	}
}

type mixedDispatcher struct {
	slow *latencyDispatcher
	fast *latencyDispatcher
}

func (m *mixedDispatcher) Dispatch(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	if call.Name == "slow_tool" {
		return m.slow.Dispatch(ctx, call)
	}
	return m.fast.Dispatch(ctx, call)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(discardWriter{}, &slog.HandlerOptions{Level: slog.LevelError + 1}))
}

// recalledBlocks counts the passages the memory gave the model; a search that gave nothing is recorded too, without
// text.
func (p *projectingSessions) recalledBlocks() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, ev := range p.events {
		if ev.Type == sessionstore.EventContextRecalled && ev.Recall != nil && ev.Recall.Text != "" {
			n++
		}
	}
	return n
}
