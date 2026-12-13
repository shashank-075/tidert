package meta

import (
	"context"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
)

type fakeReplayer struct {
	active bool
	asked  []string
}

func (f *fakeReplayer) Active(string) bool { return f.active }

func (f *fakeReplayer) Replay(_, tool string, _ map[string]any) (runtime.ToolOutcome, bool) {
	f.asked = append(f.asked, tool)
	return runtime.ToolOutcome{Status: "completed"}, true
}

type countingInner struct{ calls int }

func (c *countingInner) Dispatch(context.Context, runtime.ToolInvocation) runtime.ToolOutcome {
	c.calls++
	return runtime.ToolOutcome{Status: "completed"}
}

func TestReplay_RealToolsAnswerFromTheRecordingAndTheRuntimeOwnToolsRun(t *testing.T) {
	rep, inner := &fakeReplayer{active: true}, &countingInner{}
	m := &MetaDispatcher{Inner: inner, Replay: rep}
	for _, name := range []string{"mcp_crm.find_deal", "context_builder.ask_user", "context_builder.request_secret", "context_builder.search_tools", "memory.set_goal", "kv"} {
		m.Dispatch(context.Background(), runtime.ToolInvocation{SessionID: "r1", Name: name, Args: map[string]any{}})
	}
	if len(rep.asked) != 3 || rep.asked[0] != "mcp_crm.find_deal" || rep.asked[1] != "context_builder.ask_user" || rep.asked[2] != "context_builder.request_secret" {
		t.Fatalf("answered from the recording: %v", rep.asked)
	}
	if inner.calls != 0 {
		t.Fatalf("a replay reached a real tool %d times", inner.calls)
	}

	idle := &fakeReplayer{}
	m = &MetaDispatcher{Inner: inner, Replay: idle}
	m.Dispatch(context.Background(), runtime.ToolInvocation{SessionID: "s1", Name: "mcp_crm.find_deal", Args: map[string]any{}})
	if len(idle.asked) != 0 || inner.calls != 1 {
		t.Fatalf("a conversation that is not a replay must run its tool: asked %v, ran %d", idle.asked, inner.calls)
	}
}

type liveReplayer struct {
	fakeReplayer
	observed []string
}

func (l *liveReplayer) Live(string) bool { return true }

func (l *liveReplayer) Observe(_, tool string, _ map[string]any, out runtime.ToolOutcome) {
	l.observed = append(l.observed, tool+"="+out.Status)
}

func TestReplay_ALiveReplayRunsTheToolsForRealExceptThoseThatWaitOnThePerson(t *testing.T) {
	rep, inner := &liveReplayer{fakeReplayer: fakeReplayer{active: true}}, &countingInner{}
	m := &MetaDispatcher{Inner: inner, Replay: rep}
	for _, name := range []string{"mcp_crm.find_deal", "context_builder.ask_user", "context_builder.request_secret", "mcp_crm.gmail_create_draft", "memory.set_goal"} {
		m.Dispatch(context.Background(), runtime.ToolInvocation{SessionID: "r1", Name: name, Args: map[string]any{}})
	}
	if inner.calls != 2 || len(rep.observed) != 2 || rep.observed[0] != "mcp_crm.find_deal=completed" || rep.observed[1] != "mcp_crm.gmail_create_draft=completed" {
		t.Fatalf("the real tools must run and be compared: ran %d, observed %v", inner.calls, rep.observed)
	}
	if len(rep.asked) != 2 || rep.asked[0] != "context_builder.ask_user" || rep.asked[1] != "context_builder.request_secret" {
		t.Fatalf("nobody is there to answer: those still come from the recording: %v", rep.asked)
	}
}

func BenchmarkDispatch_ReplayOnNoneRunning(b *testing.B) {
	m := &MetaDispatcher{Inner: &countingInner{}, Replay: &fakeReplayer{}}
	call := runtime.ToolInvocation{SessionID: "s1", Name: "mcp_crm.find_deal", Args: map[string]any{}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		m.Dispatch(context.Background(), call)
	}
}

func BenchmarkDispatch_ReplayOff(b *testing.B) {
	m := &MetaDispatcher{Inner: &countingInner{}}
	call := runtime.ToolInvocation{SessionID: "s1", Name: "mcp_crm.find_deal", Args: map[string]any{}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		m.Dispatch(context.Background(), call)
	}
}
