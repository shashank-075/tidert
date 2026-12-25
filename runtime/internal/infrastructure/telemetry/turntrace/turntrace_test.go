package turntrace

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/traceid"
)

func recorder(t *testing.T) (*Recorder, *tracetest.SpanRecorder) {
	t.Helper()
	spans := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans), sdktrace.WithIDGenerator(turnIDs{}))
	return NewRecorder(provider.Tracer("test")), spans
}

func at(seconds int) int64 {
	return time.Date(2026, 12, 10, 11, 0, seconds, 0, time.UTC).UnixNano()
}

func attr(span sdktrace.ReadOnlySpan, key string) attribute.Value {
	for _, kv := range span.Attributes() {
		if string(kv.Key) == key {
			return kv.Value
		}
	}
	return attribute.Value{}
}

func TestTurnTrace_ATurnIsOneTraceWithItsToolsAndTheFailedOneMarked(t *testing.T) {
	rec, spans := recorder(t)
	turn := &sessionstore.TurnPayload{TurnID: "turn-1", AgentID: "assistant"}
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "s1", AppID: "support-assistant", TsUnixNano: at(0), Turn: turn},
		{Type: sessionstore.EventToolCall, SessionID: "s1", TsUnixNano: at(1), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "find_deal"}},
		{Type: sessionstore.EventToolResult, SessionID: "s1", TsUnixNano: at(2), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "find_deal", DurationMs: 900}},
		{Type: sessionstore.EventToolCall, SessionID: "s1", TsUnixNano: at(3), Tool: &sessionstore.ToolPayload{CallID: "c2", Name: "gmail_create_draft"}},
		{Type: sessionstore.EventToolResult, SessionID: "s1", TsUnixNano: at(4), Tool: &sessionstore.ToolPayload{CallID: "c2", Name: "gmail_create_draft", Status: "error", Error: "Write this mail in French"}},
		{Type: sessionstore.EventContextTokens, SessionID: "s1", TsUnixNano: at(5), CtxTokens: &sessionstore.ContextTokensPayload{Total: 435911, Limit: 251904, Pressure: 1.73}},
		{Type: sessionstore.EventTurnEnded, SessionID: "s1", TsUnixNano: at(6), Turn: &sessionstore.TurnPayload{TurnID: "turn-1", Status: "done", Phase: "done"}},
	} {
		rec.Observe(ev)
	}

	ended := spans.Ended()
	if len(ended) != 3 {
		t.Fatalf("spans = %d, want the turn and its two tools", len(ended))
	}
	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range ended {
		byName[s.Name()] = s
	}
	root, found, draft := byName["agent turn"], byName["tool find_deal"], byName["tool gmail_create_draft"]
	if root == nil || found == nil || draft == nil {
		t.Fatalf("span names = %v", byName)
	}
	if found.Parent().SpanID() != root.SpanContext().SpanID() || draft.Parent().SpanID() != root.SpanContext().SpanID() {
		t.Fatal("the tool spans are not children of the turn")
	}
	if draft.Status().Code != codes.Error || draft.Status().Description != "Write this mail in French" {
		t.Fatalf("failed tool status = %+v", draft.Status())
	}
	if found.Status().Code == codes.Error {
		t.Fatal("a tool that answered is marked failed")
	}
	if got := attr(root, "tide.context.tokens").AsInt64(); got != 435911 {
		t.Fatalf("context tokens = %d", got)
	}
	if !attr(root, "tide.turn.tool_failed").AsBool() {
		t.Fatal("the turn does not say one of its tools failed")
	}
	if root.EndTime().Sub(root.StartTime()) != 6*time.Second {
		t.Fatalf("turn lasted %s, want the 6 s between its events", root.EndTime().Sub(root.StartTime()))
	}
}

func TestTurnTrace_AFailedTurnIsAnErrorAndAToolWithoutResultIsClosed(t *testing.T) {
	rec, spans := recorder(t)
	rec.Observe(sessionstore.Event{Type: sessionstore.EventTurnStarted, SessionID: "s2", TsUnixNano: at(0), Turn: &sessionstore.TurnPayload{TurnID: "t2"}})
	rec.Observe(sessionstore.Event{Type: sessionstore.EventToolCall, SessionID: "s2", TsUnixNano: at(1), Tool: &sessionstore.ToolPayload{CallID: "c", Name: "query_data"}})
	rec.Observe(sessionstore.Event{Type: sessionstore.EventTurnEnded, SessionID: "s2", TsUnixNano: at(2), Turn: &sessionstore.TurnPayload{Status: "errored", Reason: "provider refused the context: too many tokens"}})

	var root, tool sdktrace.ReadOnlySpan
	for _, s := range spans.Ended() {
		if s.Name() == "agent turn" {
			root = s
		} else {
			tool = s
		}
	}
	if root == nil || root.Status().Code != codes.Error || root.Status().Description != "provider refused the context: too many tokens" {
		t.Fatalf("turn = %+v", root)
	}
	if tool == nil || tool.Status().Code == codes.Error || !attr(tool, "tide.tool.interrupted").AsBool() {
		t.Fatal("the tool left without a result is closed as interrupted: the turn carries the error, not the tool")
	}
}

func TestTurnTrace_EventsOutsideATurnAndATurnThatNeverEndsLeaveNothingOpen(t *testing.T) {
	rec, spans := recorder(t)
	rec.Observe(sessionstore.Event{Type: sessionstore.EventToolCall, SessionID: "lost", TsUnixNano: at(0), Tool: &sessionstore.ToolPayload{CallID: "c", Name: "x"}})
	rec.Observe(sessionstore.Event{Type: sessionstore.EventTurnStarted, SessionID: "stuck", TsUnixNano: at(0)})
	rec.Observe(sessionstore.Event{Type: sessionstore.EventTurnStarted, SessionID: "next", TsUnixNano: at(0) + int64(staleAfter) + int64(time.Second)})
	if len(rec.turns) != 1 {
		t.Fatalf("open turns = %d, want only the new one", len(rec.turns))
	}
	if ended := spans.Ended(); len(ended) != 1 || ended[0].Status().Code != codes.Error {
		t.Fatalf("the stale turn was not closed as failed: %d spans", len(ended))
	}
}

func TestTurnTrace_OffWithoutAnEndpoint(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("TIDE_TRACE_EXTRA_URL", "")
	if Enabled() {
		t.Fatal("export on without an endpoint")
	}
	stop, err := Start(t.Context(), nil, nil, "")
	if err != nil || stop(t.Context()) != nil {
		t.Fatalf("start without an endpoint: %v", err)
	}
}

type capture struct{ cb func(sessionstore.Event) }

func (c *capture) SubscribeAll(cb func(sessionstore.Event)) (*sessionstore.Subscription, error) {
	c.cb = cb
	return &sessionstore.Subscription{}, nil
}

func TestTurnTrace_TheTurnsReachTheCollectorNamedByTheStandardVariables(t *testing.T) {
	var posts atomic.Int32
	var auth atomic.Value
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/traces" && r.Method == http.MethodPost {
			auth.Store(r.Header.Get("Authorization"))
			posts.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=write-token")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")

	sessions := &capture{}
	stop, err := Start(t.Context(), sessions, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	sessions.cb(sessionstore.Event{Type: sessionstore.EventTurnStarted, SessionID: "s", TsUnixNano: at(0)})
	sessions.cb(sessionstore.Event{Type: sessionstore.EventTurnEnded, SessionID: "s", TsUnixNano: at(1), Turn: &sessionstore.TurnPayload{Status: "done"}})
	if err := stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if posts.Load() == 0 {
		t.Fatal("no trace reached the collector")
	}
	if got, _ := auth.Load().(string); got != "write-token" {
		t.Fatalf("authorization header = %q", got)
	}
}

func TestTurnTrace_TheTurnsAlsoReachASecondDestinationWithItsOwnHeaders(t *testing.T) {
	collector := func(path string, seen *atomic.Value, posts *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == path && r.Method == http.MethodPost {
				seen.Store(r.Header.Get("Authorization"))
				posts.Add(1)
			}
			w.WriteHeader(http.StatusOK)
		}))
	}
	var firstAuth, secondAuth atomic.Value
	var firstPosts, secondPosts atomic.Int32
	first := collector("/v1/traces", &firstAuth, &firstPosts)
	defer first.Close()
	second := collector("/store/v1/traces", &secondAuth, &secondPosts)
	defer second.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", first.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=first-token")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("TIDE_TRACE_EXTRA_URL", second.URL+"/store/v1/traces")
	t.Setenv("TIDE_TRACE_EXTRA_HEADERS", "Authorization=Bearer%20second-key")

	sessions := &capture{}
	stop, err := Start(t.Context(), sessions, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	sessions.cb(sessionstore.Event{Type: sessionstore.EventTurnStarted, SessionID: "s", TsUnixNano: at(0)})
	sessions.cb(sessionstore.Event{Type: sessionstore.EventTurnEnded, SessionID: "s", TsUnixNano: at(1), Turn: &sessionstore.TurnPayload{Status: "done"}})
	if err := stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if firstPosts.Load() == 0 || secondPosts.Load() == 0 {
		t.Fatalf("posts: first %d, second %d", firstPosts.Load(), secondPosts.Load())
	}
	if got, _ := firstAuth.Load().(string); got != "first-token" {
		t.Fatalf("first collector authorization = %q", got)
	}
	if got, _ := secondAuth.Load().(string); got != "Bearer second-key" {
		t.Fatalf("second destination authorization = %q", got)
	}
}

func TestTurnTrace_TheSecondDestinationAloneTurnsTheExportOn(t *testing.T) {
	var auth atomic.Value
	var posts atomic.Int32
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth.Store(r.Header.Get("Authorization"))
		posts.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer store.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=collector-token")
	t.Setenv("TIDE_TRACE_EXTRA_URL", store.URL+"/v1/traces")
	t.Setenv("TIDE_TRACE_EXTRA_HEADERS", "")
	if !Enabled() {
		t.Fatal("export off with a second destination set")
	}
	sessions := &capture{}
	stop, err := Start(t.Context(), sessions, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	sessions.cb(sessionstore.Event{Type: sessionstore.EventTurnStarted, SessionID: "s", TsUnixNano: at(0)})
	sessions.cb(sessionstore.Event{Type: sessionstore.EventTurnEnded, SessionID: "s", TsUnixNano: at(1), Turn: &sessionstore.TurnPayload{Status: "done"}})
	if err := stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if posts.Load() == 0 {
		t.Fatal("no trace reached the second destination")
	}
	if got, _ := auth.Load().(string); got != "" {
		t.Fatalf("the standard headers leaked to the second destination: %q", got)
	}
}

func TestTurnResourceTakesTheStandardOTelVariables(t *testing.T) {
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	res, err := turnResource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := resourceValue(res, "service.name"); got != "tide" {
		t.Fatalf("default service.name = %q, want tide", got)
	}

	t.Setenv("OTEL_SERVICE_NAME", "agents")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "deployment.environment.name=staging,service.version=1.2.3")
	res, err = turnResource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"service.name": "agents", "deployment.environment.name": "staging", "service.version": "1.2.3"} {
		if got := resourceValue(res, key); got != want {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
}

func resourceValue(res *resource.Resource, key string) string {
	v, _ := res.Set().Value(attribute.Key(key))
	return v.Emit()
}

func TestTurnTrace_ATurnSpanCarriesTheTraceIDItsModelCallsSendToTheGateway(t *testing.T) {
	rec, spans := recorder(t)
	turn := &sessionstore.TurnPayload{TurnID: "turn-7", AgentID: "assistant"}
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "s7", TsUnixNano: at(0), Turn: turn},
		{Type: sessionstore.EventToolCall, SessionID: "s7", TsUnixNano: at(1), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "find_deal"}},
		{Type: sessionstore.EventToolResult, SessionID: "s7", TsUnixNano: at(2), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "find_deal"}},
		{Type: sessionstore.EventTurnEnded, SessionID: "s7", TsUnixNano: at(3), Turn: &sessionstore.TurnPayload{TurnID: "turn-7", Status: "done", Phase: "done"}},
	} {
		rec.Observe(ev)
	}
	sent := traceid.TraceParent("s7", "turn-7", "")
	for _, s := range spans.Ended() {
		if got := s.SpanContext().TraceID().String(); got != sent[3:35] {
			t.Errorf("%s: trace %s, the gateway was sent %s", s.Name(), got, sent)
		}
		if s.Name() == "agent turn" && s.SpanContext().SpanID().String() != sent[36:52] {
			t.Errorf("the turn span id %s is not the parent the gateway was sent (%s)", s.SpanContext().SpanID(), sent)
		}
	}
	if len(spans.Ended()) != 2 {
		t.Fatalf("spans = %d, want the turn and its tool", len(spans.Ended()))
	}
}

func TestTurnTrace_ASubAgentTurnIsDrawnUnderTheTurnThatStartedIt(t *testing.T) {
	rec, spans := recorder(t)
	parent := traceid.TraceParent("s1", "turn-1", "")
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "s1", TsUnixNano: at(0), Turn: &sessionstore.TurnPayload{TurnID: "turn-1", AgentID: "assistant"}},
		{Type: sessionstore.EventTurnStarted, SessionID: "sub_a", TsUnixNano: at(1), Turn: &sessionstore.TurnPayload{TurnID: "turn-9", AgentID: "mail_writer", TraceParent: parent}},
		{Type: sessionstore.EventToolCall, SessionID: "sub_a", TsUnixNano: at(2), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "draft"}},
		{Type: sessionstore.EventToolResult, SessionID: "sub_a", TsUnixNano: at(3), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "draft"}},
		{Type: sessionstore.EventTurnEnded, SessionID: "sub_a", TsUnixNano: at(4), Turn: &sessionstore.TurnPayload{TurnID: "turn-9", Status: "done", Phase: "done"}},
		{Type: sessionstore.EventTurnEnded, SessionID: "s1", TsUnixNano: at(5), Turn: &sessionstore.TurnPayload{TurnID: "turn-1", Status: "done", Phase: "done"}},
	} {
		rec.Observe(ev)
	}
	byAgent := map[string]sdktrace.ReadOnlySpan{}
	var tool sdktrace.ReadOnlySpan
	for _, s := range spans.Ended() {
		if s.Name() == "agent turn" {
			byAgent[attr(s, "tide.agent_id").AsString()] = s
		} else {
			tool = s
		}
		if s.SpanContext().TraceID().String() != parent[3:35] {
			t.Errorf("%s left the trace of the user's turn", s.Name())
		}
	}
	main, writer := byAgent["assistant"], byAgent["mail_writer"]
	if main == nil || writer == nil || tool == nil {
		t.Fatalf("spans: %d", len(spans.Ended()))
	}
	if writer.Parent().SpanID() != main.SpanContext().SpanID() {
		t.Fatalf("the writer's turn hangs under %s, not under the turn that started it (%s)", writer.Parent().SpanID(), main.SpanContext().SpanID())
	}
	if tool.Parent().SpanID() != writer.SpanContext().SpanID() || tool.SpanContext().SpanID() == writer.SpanContext().SpanID() {
		t.Fatal("the writer's tool is not its own span under the writer's turn")
	}
	if writer.SpanContext().SpanID().String() != traceid.TraceParent("sub_a", "turn-9", parent)[36:52] {
		t.Fatal("the writer's turn span is not the parent its model calls send to the gateway")
	}
}

func TestTurnTrace_ContextCompactionAndSummariesAreMarkedOnTheTurn(t *testing.T) {
	rec, spans := recorder(t)
	turn := &sessionstore.TurnPayload{TurnID: "turn-1", AgentID: "assistant"}
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "s1", TsUnixNano: at(0), Turn: turn},
		{Type: sessionstore.EventContextTokens, SessionID: "s1", TsUnixNano: at(1), CtxTokens: &sessionstore.ContextTokensPayload{Total: 240000, Limit: 251904, Window: 256000, Pressure: 0.95}},
		{Type: sessionstore.EventContextCompacting, SessionID: "s1", TsUnixNano: at(2), CtxCompact: &sessionstore.ContextCompactPayload{Strategy: "summarize"}},
		{Type: sessionstore.EventContextCompacted, SessionID: "s1", TsUnixNano: at(3), CtxCompact: &sessionstore.ContextCompactPayload{Strategy: "summarize", TokensBefore: 240000, TokensFreed: 0, MessagesDropped: 0,
			Reason: "threshold", MeasuredTokens: 240000, TriggerTokens: 238904}},
		{Type: sessionstore.EventContextCompacted, SessionID: "s1", TsUnixNano: at(3), CtxCompact: &sessionstore.ContextCompactPayload{Strategy: "summarize", CutoffSeq: 4, Reason: "recap_update"}},
		{Type: sessionstore.EventContextCompacted, SessionID: "s1", TsUnixNano: at(3), CtxCompact: &sessionstore.ContextCompactPayload{Strategy: "unapplied", Reason: "threshold"}},
		{Type: sessionstore.EventContextSummaryPrepared, SessionID: "s1", TsUnixNano: at(4), CtxSummary: &sessionstore.ContextSummaryPayload{Summary: "recap", InputTokens: 180000, Model: "m"}},
		{Type: sessionstore.EventTurnEnded, SessionID: "s1", TsUnixNano: at(5), Turn: &sessionstore.TurnPayload{TurnID: "turn-1", Status: "done", Phase: "done"}},
	} {
		rec.Observe(ev)
	}
	ended := spans.Ended()
	if len(ended) != 1 {
		t.Fatalf("spans = %d, want the turn", len(ended))
	}
	got := map[string]sdktrace.Event{}
	for _, e := range ended[0].Events() {
		got[e.Name] = e
	}
	for _, name := range []string{"context measured", "context compacting", "context compacted", "recap updated", "compaction not applied", "summary prepared"} {
		if _, ok := got[name]; !ok {
			t.Fatalf("the turn has no %q event: %v", name, got)
		}
	}
	facts := map[string]string{}
	for _, kv := range got["context compacted"].Attributes {
		facts[string(kv.Key)] = kv.Value.Emit()
	}
	if facts["tide.compact.reason"] != "threshold" || facts["tide.compact.measured_tokens"] != "240000" || facts["tide.compact.trigger_tokens"] != "238904" {
		t.Fatalf("a compaction says why it fired and on which sizes: %v", facts)
	}
	freed := int64(-1)
	for _, kv := range got["context compacted"].Attributes {
		if kv.Key == "tide.compact.tokens_freed" {
			freed = kv.Value.AsInt64()
		}
	}
	if freed != 0 {
		t.Fatalf("a compaction that freed nothing must say so, tokens_freed = %d", freed)
	}
	if !got["context measured"].Time.Equal(time.Unix(0, at(1))) {
		t.Fatalf("the context event is at %s, not when it was measured", got["context measured"].Time)
	}
}

func TestTurnTrace_TheContextWorkAfterATurnStaysInItsTrace(t *testing.T) {
	rec, spans := recorder(t)
	turn := &sessionstore.TurnPayload{TurnID: "turn-1", AgentID: "assistant"}
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "s1", TsUnixNano: at(0), Turn: turn},
		{Type: sessionstore.EventTokenUsage, SessionID: "s1", TsUnixNano: at(1), Cost: &sessionstore.CostPayload{TokensIn: 300000, TokensOut: 900, ContextTokens: 101000}},
		{Type: sessionstore.EventTurnEnded, SessionID: "s1", TsUnixNano: at(2), Turn: &sessionstore.TurnPayload{TurnID: "turn-1", Status: "done", Phase: "done"}},
		{Type: sessionstore.EventContextTokens, SessionID: "s1", TsUnixNano: at(3), CtxTokens: &sessionstore.ContextTokensPayload{Total: 101500, Limit: 251904, Pressure: 0.4}},
		{Type: sessionstore.EventContextSummaryPrepared, SessionID: "s1", TsUnixNano: at(9), CtxSummary: &sessionstore.ContextSummaryPayload{Summary: "recap", InputTokens: 90000}},
		{Type: sessionstore.EventContextSummaryPrepared, SessionID: "other", TsUnixNano: at(9), CtxSummary: &sessionstore.ContextSummaryPayload{Summary: "recap"}},
	} {
		rec.Observe(ev)
	}
	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range spans.Ended() {
		byName[s.Name()] = s
	}
	root := byName["agent turn"]
	if root == nil || len(spans.Ended()) != 3 {
		t.Fatalf("spans = %v, want the turn and its two after-turn steps", byName)
	}
	measured := false
	for _, e := range root.Events() {
		if e.Name == "context measured" {
			for _, kv := range e.Attributes {
				if kv.Key == "tide.context.tokens" && kv.Value.AsInt64() == 101000 {
					measured = true
				}
			}
		}
	}
	if !measured {
		t.Fatalf("the turn does not carry its last call's context: %v", root.Events())
	}
	for _, name := range []string{"context measured", "summary prepared"} {
		s := byName[name]
		if s == nil || s.Parent().SpanID() != root.SpanContext().SpanID() || s.SpanContext().TraceID() != root.SpanContext().TraceID() || len(s.Events()) != 1 {
			t.Fatalf("%q after the turn is not a step of the turn's trace: %+v", name, s)
		}
	}
}

func TestTurnTrace_AnApprovalIsMarkedWithHowLongTheTurnWaited(t *testing.T) {
	rec, spans := recorder(t)
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "s1", TsUnixNano: at(0), Turn: &sessionstore.TurnPayload{TurnID: "turn-1", AgentID: "assistant"}},
		{Type: sessionstore.EventApprovalRequest, SessionID: "s1", TsUnixNano: at(2), Approval: &sessionstore.ApprovalPayload{ID: "a1", Kind: "tool", ToolName: "gmail_send", RiskLevel: "high"}},
		{Type: sessionstore.EventApprovalGranted, SessionID: "s1", TsUnixNano: at(47), Approval: &sessionstore.ApprovalPayload{ID: "a1", ToolName: "gmail_send"}},
		{Type: sessionstore.EventTurnEnded, SessionID: "s1", TsUnixNano: at(50), Turn: &sessionstore.TurnPayload{TurnID: "turn-1", Status: "done", Phase: "done"}},
	} {
		rec.Observe(ev)
	}
	ev := map[string]sdktrace.Event{}
	for _, e := range spans.Ended()[0].Events() {
		ev[e.Name] = e
	}
	if _, ok := ev["approval requested"]; !ok {
		t.Fatalf("no approval request on the turn: %v", ev)
	}
	waited := int64(-1)
	for _, kv := range ev["approval granted"].Attributes {
		if kv.Key == "tide.approval.wait_ms" {
			waited = kv.Value.AsInt64()
		}
	}
	if waited != 45000 {
		t.Fatalf("the turn waited %d ms for the approval, want 45000", waited)
	}
}

func TestTurnTrace_AToolErrorKeepsItsWholeMessage(t *testing.T) {
	long := strings.Repeat("Write this mail in English: no thread or saved language is known for this contact. ", 12)
	rec, spans := recorder(t)
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "s1", TsUnixNano: at(0), Turn: &sessionstore.TurnPayload{TurnID: "t1", AgentID: "writer"}},
		{Type: sessionstore.EventToolCall, SessionID: "s1", TsUnixNano: at(1), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "gmail_create_draft"}},
		{Type: sessionstore.EventToolResult, SessionID: "s1", TsUnixNano: at(2), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "gmail_create_draft", Status: "error", Error: long}},
		{Type: sessionstore.EventTurnEnded, SessionID: "s1", TsUnixNano: at(3), Turn: &sessionstore.TurnPayload{TurnID: "t1", Status: "done", Phase: "done"}},
	} {
		rec.Observe(ev)
	}
	for _, s := range spans.Ended() {
		if s.Name() == "tool gmail_create_draft" && s.Status().Description != strings.TrimSpace(long) {
			t.Fatalf("the tool error was cut to %d characters of %d", len(s.Status().Description), len(strings.TrimSpace(long)))
		}
	}
}

// A tool span carries no guessed size of its result: what a result adds to the context is measured by the provider,
// in the input tokens of the next model call.
func TestTurnTrace_AToolSpanCarriesNoGuessedSize(t *testing.T) {
	rec, spans := recorder(t)
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "s1", TsUnixNano: at(0), Turn: &sessionstore.TurnPayload{TurnID: "t1", AgentID: "writer"}},
		{Type: sessionstore.EventToolCall, SessionID: "s1", TsUnixNano: at(1), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "search"}},
		{Type: sessionstore.EventToolResult, SessionID: "s1", TsUnixNano: at(2), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "search", Status: "ok", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: strings.Repeat("venue ", 200)}}}},
		{Type: sessionstore.EventTurnEnded, SessionID: "s1", TsUnixNano: at(3), Turn: &sessionstore.TurnPayload{TurnID: "t1", Status: "done", Phase: "done"}},
	} {
		rec.Observe(ev)
	}
	for _, s := range spans.Ended() {
		for _, a := range s.Attributes() {
			if strings.Contains(string(a.Key), "result_tokens") || strings.Contains(string(a.Key), "result_chars") {
				t.Fatalf("%s carries %s", s.Name(), a.Key)
			}
		}
	}
}

func TestTurnTrace_AReplayedToolSaysHowItFoundItsAnswer(t *testing.T) {
	rec, spans := recorder(t)
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "r1", TsUnixNano: at(0), Turn: &sessionstore.TurnPayload{TurnID: "t1", AgentID: "assistant"}},
		{Type: sessionstore.EventToolCall, SessionID: "r1", TsUnixNano: at(1), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "find_deal"}},
		{Type: sessionstore.EventToolResult, SessionID: "r1", TsUnixNano: at(2), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "find_deal", Status: "completed", Metadata: map[string]any{"replay": "diverged"}}},
		{Type: sessionstore.EventTurnEnded, SessionID: "r1", TsUnixNano: at(3), Turn: &sessionstore.TurnPayload{TurnID: "t1", Status: "done", Phase: "done"}},
	} {
		rec.Observe(ev)
	}
	for _, s := range spans.Ended() {
		if s.Name() == "tool find_deal" && attr(s, "tide.tool.replay").AsString() != "diverged" {
			t.Fatal("the replayed tool does not say how it was answered")
		}
		if s.Name() == "agent turn" && !attr(s, "tide.turn.replay").AsBool() {
			t.Fatal("the turn does not say it is a replay")
		}
	}
}

func TestTurnTrace_AToolThatSaysOKButReturnsAnErrorIsAFailure(t *testing.T) {
	rec, spans := recorder(t)
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "s1", TsUnixNano: at(0), Turn: &sessionstore.TurnPayload{TurnID: "t1", AgentID: "writer"}},
		{Type: sessionstore.EventToolCall, SessionID: "s1", TsUnixNano: at(1), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "find_deal"}},
		{Type: sessionstore.EventToolResult, SessionID: "s1", TsUnixNano: at(2), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "find_deal", Status: "ok", Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: `{"status":"error","error":{"code":"not_found","message":"No deal matches G03"}}`}}}},
		{Type: sessionstore.EventToolCall, SessionID: "s1", TsUnixNano: at(3), Tool: &sessionstore.ToolPayload{CallID: "c2", Name: "search"}},
		{Type: sessionstore.EventToolResult, SessionID: "s1", TsUnixNano: at(4), Tool: &sessionstore.ToolPayload{CallID: "c2", Name: "search", Status: "ok", Output: map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "index unavailable"}}}}},
		{Type: sessionstore.EventToolCall, SessionID: "s1", TsUnixNano: at(5), Tool: &sessionstore.ToolPayload{CallID: "c3", Name: "list"}},
		{Type: sessionstore.EventToolResult, SessionID: "s1", TsUnixNano: at(6), Tool: &sessionstore.ToolPayload{CallID: "c3", Name: "list", Status: "ok", Output: `{"items":[],"error":null,"note":"no error"}`}},
		{Type: sessionstore.EventTurnEnded, SessionID: "s1", TsUnixNano: at(7), Turn: &sessionstore.TurnPayload{TurnID: "t1", Status: "done", Phase: "done"}},
	} {
		rec.Observe(ev)
	}
	got := map[string]string{}
	for _, s := range spans.Ended() {
		if s.Status().Code == codes.Error {
			got[s.Name()] = s.Status().Description
		}
	}
	if !strings.Contains(got["tool find_deal"], "No deal matches G03") || got["tool search"] != "index unavailable" {
		t.Fatalf("errors in results: %v", got)
	}
	if _, ok := got["tool list"]; ok {
		t.Fatalf("a result without an error was marked failed: %v", got)
	}
}

func TestTurnTrace_AFailedOrInterruptedTurnAlwaysSaysWhy(t *testing.T) {
	rec, spans := recorder(t)
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "a", TsUnixNano: at(0), Turn: &sessionstore.TurnPayload{TurnID: "t1", AgentID: "writer"}},
		{Type: sessionstore.EventTurnEnded, SessionID: "a", TsUnixNano: at(1), Turn: &sessionstore.TurnPayload{TurnID: "t1", Status: "errored", Phase: "calling the model", Reason: "model_timeout", Detail: "no answer after 120 s"}},
		{Type: sessionstore.EventTurnStarted, SessionID: "b", TsUnixNano: at(0), Turn: &sessionstore.TurnPayload{TurnID: "t2", AgentID: "writer"}},
		{Type: sessionstore.EventTurnEnded, SessionID: "b", TsUnixNano: at(1), Turn: &sessionstore.TurnPayload{TurnID: "t2", Status: "errored", Phase: "running tools"}},
		{Type: sessionstore.EventTurnStarted, SessionID: "c", TsUnixNano: at(0), Turn: &sessionstore.TurnPayload{TurnID: "t3", AgentID: "writer"}},
		{Type: sessionstore.EventTurnEnded, SessionID: "c", TsUnixNano: at(1), Turn: &sessionstore.TurnPayload{TurnID: "t3", Status: "interrupted", Phase: "calling the model"}},
	} {
		rec.Observe(ev)
	}
	var descs []string
	interrupted := false
	for _, s := range spans.Ended() {
		descs = append(descs, s.Status().Description)
		for _, e := range s.Events() {
			if e.Name == "turn.interrupted" {
				interrupted = true
			}
		}
	}
	all := strings.Join(descs, "|")
	if !strings.Contains(all, "model_timeout — no answer after 120 s") || !strings.Contains(all, "the turn failed while running tools, without a reason") || !interrupted {
		t.Fatalf("turn ends: %q, interrupted event: %v", all, interrupted)
	}
}

func TestTurnTrace_AProblemTheAgentReportsShowsInTheTrace(t *testing.T) {
	rec, spans := recorder(t)
	args := map[string]any{"summary": "The draft tool refuses every mail to this promoter", "tried": "Answer the Lyon offer", "blocker": "gmail_create_draft says: Write this mail in English", "severity": "Blocking", "needs": "The contact's language"}
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "s1", TsUnixNano: at(0), Turn: &sessionstore.TurnPayload{TurnID: "t1", AgentID: "writer"}},
		{Type: sessionstore.EventToolCall, SessionID: "s1", TsUnixNano: at(1), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "context_builder__report_problem", Arguments: args}},
		{Type: sessionstore.EventToolResult, SessionID: "s1", TsUnixNano: at(2), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "context_builder__report_problem", Status: "completed"}},
		{Type: sessionstore.EventToolCall, SessionID: "s1", TsUnixNano: at(3), Tool: &sessionstore.ToolPayload{CallID: "c2", Name: "search_contacts", Arguments: map[string]any{"summary": "not a report"}}},
		{Type: sessionstore.EventToolResult, SessionID: "s1", TsUnixNano: at(4), Tool: &sessionstore.ToolPayload{CallID: "c2", Name: "search_contacts", Status: "completed"}},
		{Type: sessionstore.EventTurnEnded, SessionID: "s1", TsUnixNano: at(5), Turn: &sessionstore.TurnPayload{TurnID: "t1", Status: "done", Phase: "done"}},
	} {
		rec.Observe(ev)
	}
	got := map[string]map[string]string{}
	events := map[string]int{}
	for _, s := range spans.Ended() {
		got[s.Name()] = map[string]string{}
		for _, kv := range s.Attributes() {
			got[s.Name()][string(kv.Key)] = kv.Value.Emit()
		}
		for _, e := range s.Events() {
			events[s.Name()+" "+e.Name]++
		}
	}
	report := got["tool context_builder__report_problem"]
	if report["tide.report.summary"] != args["summary"] || report["tide.report.severity"] != "blocking" || report["tide.report.needs"] != "The contact's language" || report["tide.report.blocker"] == "" {
		t.Fatalf("the report is not on its span: %v", report)
	}
	if events["tool context_builder__report_problem agent.problem_reported"] != 1 {
		t.Fatalf("the report has no event: %v", events)
	}
	if _, ok := got["tool search_contacts"]["tide.report.summary"]; ok {
		t.Fatal("an ordinary tool was taken for a report")
	}
	for name, a := range got {
		if strings.HasPrefix(name, "turn") || strings.HasPrefix(name, "agent") {
			if a["tide.turn.problems_reported"] != "1" {
				t.Fatalf("the turn does not count the report: %v", a)
			}
		}
	}
}

// A declined action or one still waiting for a decision is the person's choice: the trace keeps it on the tool's span
// without marking the tool or the turn as failed. A real tool error still is one.
func TestTurnTrace_ADeclinedOrPendingApprovalIsNotAFailure(t *testing.T) {
	for _, tc := range []struct {
		name     string
		metadata map[string]any
		failed   bool
	}{
		{"declined", map[string]any{"approval": "declined"}, false},
		{"pending", map[string]any{"approval": "pending"}, false},
		{"a real error", nil, true},
	} {
		rec, spans := recorder(t)
		turn := &sessionstore.TurnPayload{TurnID: "turn-1", AgentID: "assistant"}
		for _, ev := range []sessionstore.Event{
			{Type: sessionstore.EventTurnStarted, SessionID: "s1", AppID: "support", TsUnixNano: at(0), Turn: turn},
			{Type: sessionstore.EventToolCall, SessionID: "s1", TsUnixNano: at(1), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "refund_order"}},
			{Type: sessionstore.EventToolResult, SessionID: "s1", TsUnixNano: at(2), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "refund_order", Status: "errored", Error: "The person declined this action, so it was not run.", Metadata: tc.metadata}},
			{Type: sessionstore.EventTurnEnded, SessionID: "s1", TsUnixNano: at(3), Turn: &sessionstore.TurnPayload{TurnID: "turn-1", Status: "done", Phase: "done"}},
		} {
			rec.Observe(ev)
		}
		var tool, root sdktrace.ReadOnlySpan
		for _, s := range spans.Ended() {
			switch s.Name() {
			case "tool refund_order":
				tool = s
			case "agent turn":
				root = s
			}
		}
		if tool == nil || root == nil {
			t.Fatalf("%s: spans missing", tc.name)
		}
		if failed := tool.Status().Code == codes.Error; failed != tc.failed {
			t.Fatalf("%s: tool marked failed = %v, want %v", tc.name, failed, tc.failed)
		}
		if failed := attr(root, "tide.turn.tool_failed").AsBool(); failed != tc.failed {
			t.Fatalf("%s: turn marked tool_failed = %v, want %v", tc.name, failed, tc.failed)
		}
		if !tc.failed && attr(tool, "tide.tool.approval").AsString() != tc.metadata["approval"] {
			t.Fatalf("%s: the decision is kept on the span: %v", tc.name, attr(tool, "tide.tool.approval"))
		}
	}
}

// A turn names its app the way its model calls name it at the gateway: with the environment's namespace, so the
// turns of production and staging do not mix in one list.
func TestTurnTrace_TheAppIdCarriesTheEnvironment(t *testing.T) {
	for _, tc := range []struct{ namespace, want string }{{"production", "production/support-assistant"}, {"", "support-assistant"}} {
		rec, spans := recorder(t)
		rec.appNamespace = tc.namespace
		turn := &sessionstore.TurnPayload{TurnID: "turn-1", AgentID: "assistant"}
		rec.Observe(sessionstore.Event{Type: sessionstore.EventTurnStarted, SessionID: "s1", AppID: "support-assistant", TsUnixNano: at(0), Turn: turn})
		rec.Observe(sessionstore.Event{Type: sessionstore.EventTurnEnded, SessionID: "s1", TsUnixNano: at(1), Turn: &sessionstore.TurnPayload{TurnID: "turn-1", Status: "done", Phase: "done"}})
		ended := spans.Ended()
		if len(ended) != 1 {
			t.Fatalf("spans = %d", len(ended))
		}
		if got := attr(ended[0], "tide.app_id").AsString(); got != tc.want {
			t.Fatalf("namespace %q: tide.app_id = %q, want %q", tc.namespace, got, tc.want)
		}
	}
}

// A tool reached through discovery is named on the execute_tool span, and what search_tools looked for is kept, so
// the tool statistics can count the real tool and show what agents search for.
func TestTurnTrace_DiscoveryCallsNameTheirTargetAndQuery(t *testing.T) {
	rec, spans := recorder(t)
	turn := &sessionstore.TurnPayload{TurnID: "turn-1", AgentID: "assistant"}
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "s1", AppID: "support", TsUnixNano: at(0), Turn: turn},
		{Type: sessionstore.EventToolCall, SessionID: "s1", TsUnixNano: at(1), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "context_builder.search_tools", Arguments: map[string]any{"query": "refund an order"}}},
		{Type: sessionstore.EventToolResult, SessionID: "s1", TsUnixNano: at(2), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "context_builder.search_tools"}},
		{Type: sessionstore.EventToolCall, SessionID: "s1", TsUnixNano: at(3), Tool: &sessionstore.ToolPayload{CallID: "c2", Name: "context_builder.execute_tool", Arguments: map[string]any{"name": "shop.refund_order", "args": map[string]any{}}}},
		{Type: sessionstore.EventToolResult, SessionID: "s1", TsUnixNano: at(4), Tool: &sessionstore.ToolPayload{CallID: "c2", Name: "context_builder.execute_tool"}},
		{Type: sessionstore.EventToolCall, SessionID: "s1", TsUnixNano: at(4), Tool: &sessionstore.ToolPayload{CallID: "c3", Name: "context_builder.use_skill", Arguments: map[string]any{"command": "/refund-tone"}}},
		{Type: sessionstore.EventToolResult, SessionID: "s1", TsUnixNano: at(5), Tool: &sessionstore.ToolPayload{CallID: "c3", Name: "context_builder.use_skill"}},
		{Type: sessionstore.EventTurnEnded, SessionID: "s1", TsUnixNano: at(5), Turn: &sessionstore.TurnPayload{TurnID: "turn-1", Status: "done", Phase: "done"}},
	} {
		rec.Observe(ev)
	}
	got := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range spans.Ended() {
		got[s.Name()] = s
	}
	if q := attr(got["tool context_builder.search_tools"], "tide.tool.query").AsString(); q != "refund an order" {
		t.Fatalf("search query = %q", q)
	}
	if target := attr(got["tool context_builder.execute_tool"], "tide.tool.target").AsString(); target != "shop.refund_order" {
		t.Fatalf("execute target = %q", target)
	}
	if skill := attr(got["tool context_builder.use_skill"], "tide.skill.name").AsString(); skill != "refund-tone" {
		t.Fatalf("skill loaded = %q", skill)
	}
	if v := attr(got["tool context_builder.search_tools"], "tide.tool.target"); v.Type() != attribute.INVALID {
		t.Fatalf("a search has no target: %v", v)
	}
}

// The time a call waited for a person's decision is kept apart, so the tool's own duration stays its own.
func TestTurnTrace_ApprovalWaitIsKeptApartFromTheToolsTime(t *testing.T) {
	rec, spans := recorder(t)
	turn := &sessionstore.TurnPayload{TurnID: "turn-1", AgentID: "assistant"}
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "s1", AppID: "support", TsUnixNano: at(0), Turn: turn},
		{Type: sessionstore.EventToolCall, SessionID: "s1", TsUnixNano: at(1), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "refund_order"}},
		{Type: sessionstore.EventApprovalRequest, SessionID: "s1", TsUnixNano: at(2), Approval: &sessionstore.ApprovalPayload{ID: "a1", CallID: "c1", ToolName: "refund_order"}},
		{Type: sessionstore.EventApprovalGranted, SessionID: "s1", TsUnixNano: at(42), Approval: &sessionstore.ApprovalPayload{ID: "a1", CallID: "c1", ToolName: "refund_order"}},
		{Type: sessionstore.EventToolResult, SessionID: "s1", TsUnixNano: at(43), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "refund_order"}},
		{Type: sessionstore.EventTurnEnded, SessionID: "s1", TsUnixNano: at(44), Turn: &sessionstore.TurnPayload{TurnID: "turn-1", Status: "done", Phase: "done"}},
	} {
		rec.Observe(ev)
	}
	for _, s := range spans.Ended() {
		if s.Name() == "tool refund_order" {
			if w := attr(s, "tide.tool.approval_wait_ms").AsInt64(); w != 40000 {
				t.Fatalf("approval wait = %d ms, want 40000", w)
			}
			return
		}
	}
	t.Fatal("no tool span")
}

// The memory's work is in the turn's trace: every search, also the ones that gave the model nothing, how a compaction
// replaced the older messages, each node of the summary tree, and how many recalled words the agent wrote back.
func TestTurnTrace_TheMemorysWorkIsInTheTrace(t *testing.T) {
	rec, spans := recorder(t)
	turn := &sessionstore.TurnPayload{TurnID: "turn-1", AgentID: "assistant"}
	block := "<recalled>\nPassages from earlier in this conversation, quoted verbatim.\n[seq 12] The hotel is the Mercure Gdansk, check-in 2026-08-07, room 3412.\n</recalled>\n\n"
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "s1", TsUnixNano: at(0), Turn: turn},
		{Type: sessionstore.EventContextRecalled, SessionID: "s1", TsUnixNano: at(1), Recall: &sessionstore.RecallPayload{TargetSeq: 40, Query: "which hotel?", Found: 3, Outcome: "injected", Text: block, Seqs: []uint64{12}}},
		{Type: sessionstore.EventContextCompacted, SessionID: "s1", TsUnixNano: at(2), CtxCompact: &sessionstore.ContextCompactPayload{Strategy: "summarize", Method: "tree", ProviderTokens: 238000, SummaryBytes: 9000, CutoffSeq: 30}},
		{Type: sessionstore.EventAssistantMessage, SessionID: "s1", TsUnixNano: at(3), Message: &sessionstore.MessagePayload{Role: "assistant", Content: "You are at the Mercure Gdansk, room 3412, from 2026-08-07."}},
		{Type: sessionstore.EventTurnEnded, SessionID: "s1", TsUnixNano: at(4), Turn: &sessionstore.TurnPayload{TurnID: "turn-1", Status: "done", Phase: "done"}},
		{Type: sessionstore.EventContextRecalled, SessionID: "s1", TsUnixNano: at(5), Recall: &sessionstore.RecallPayload{TargetSeq: 41, Query: "and the flight?", Outcome: "no_hits"}},
		{Type: sessionstore.EventContextNodeSummarized, SessionID: "s1", TsUnixNano: at(6), TreeNode: &sessionstore.TreeNodePayload{Level: 2, FromSeq: 1, ToSeq: 80, Messages: 80, Text: "summary", Model: "haiku", Source: "children"}},
	} {
		rec.Observe(ev)
	}
	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range spans.Ended() {
		byName[s.Name()] = s
	}
	root := byName["agent turn"]
	if root == nil {
		t.Fatal("no turn span")
	}
	events := map[string]sdktrace.Event{}
	for _, e := range root.Events() {
		events[e.Name] = e
	}
	value := func(attrs []attribute.KeyValue, key string) attribute.Value {
		for _, kv := range attrs {
			if string(kv.Key) == key {
				return kv.Value
			}
		}
		return attribute.Value{}
	}
	if r := events["memory recall"]; value(r.Attributes, "tide.recall.outcome").AsString() != "injected" || value(r.Attributes, "tide.recall.found").AsInt64() != 3 || value(r.Attributes, "tide.recall.query").AsString() != "which hotel?" {
		t.Fatalf("the recall is not in the turn: %+v", r)
	}
	if c := events["context compacted"]; value(c.Attributes, "tide.compact.method").AsString() != "tree" || value(c.Attributes, "tide.compact.provider_tokens").AsInt64() != 238000 {
		t.Fatalf("the compaction does not say how it was done: %+v", c)
	}
	if attr(root, "tide.recall.words_echoed").AsInt64() < 3 || attr(root, "tide.recall.words_given").AsInt64() < attr(root, "tide.recall.words_echoed").AsInt64() {
		t.Fatalf("the agent's use of the recalled words is not measured: given %v, echoed %v", attr(root, "tide.recall.words_given"), attr(root, "tide.recall.words_echoed"))
	}
	if miss := byName["memory recall"]; miss == nil || value(miss.Attributes(), "tide.recall.outcome").AsString() != "no_hits" {
		t.Fatalf("a search that found nothing after the turn is not in its trace: %+v", miss)
	}
	if node := byName["memory tree node"]; node == nil || value(node.Attributes(), "tide.tree.level").AsInt64() != 2 {
		t.Fatalf("the tree node is not in the trace: %+v", node)
	}
}

func TestTurnTrace_ASearchSaysHowItWasRankedAndHowLongTheDecisionTook(t *testing.T) {
	rec, spans := recorder(t)
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "q1", TsUnixNano: at(0), Turn: &sessionstore.TurnPayload{TurnID: "t1", AgentID: "assistant"}},
		{Type: sessionstore.EventToolCall, SessionID: "q1", TsUnixNano: at(1), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "context_builder.search_tools"}},
		{Type: sessionstore.EventToolResult, SessionID: "q1", TsUnixNano: at(2), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "context_builder.search_tools", Status: "completed",
			Metadata: map[string]any{"search_ranking": "decision", "search_decision": "ok", "search_decision_ms": float64(307)}}},
		{Type: sessionstore.EventTurnEnded, SessionID: "q1", TsUnixNano: at(3), Turn: &sessionstore.TurnPayload{TurnID: "t1", Status: "done", Phase: "done"}},
	} {
		rec.Observe(ev)
	}
	found := false
	for _, s := range spans.Ended() {
		if s.Name() != "tool context_builder.search_tools" {
			continue
		}
		found = true
		if attr(s, "tide.tool.search.ranking").AsString() != "decision" || attr(s, "tide.tool.search.decision").AsString() != "ok" || attr(s, "tide.tool.search.decision_ms").AsInt64() != 307 {
			t.Fatal("the search span must carry its ranking, the decision outcome and its duration")
		}
	}
	if !found {
		t.Fatal("no search span")
	}
}

func TestTurnTrace_AGuardedCallSaysWhatTheGuardDecided(t *testing.T) {
	rec, spans := recorder(t)
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, SessionID: "g1", TsUnixNano: at(0), Turn: &sessionstore.TurnPayload{TurnID: "t1", AgentID: "assistant"}},
		{Type: sessionstore.EventToolCall, SessionID: "g1", TsUnixNano: at(1), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "crm.void_invoice"}},
		{Type: sessionstore.EventSecurityDecision, SessionID: "g1", TsUnixNano: at(2), Security: &sessionstore.SecurityDecisionPayload{
			Gate: "guard", CallID: "c1", Decision: "needs_approval", Rule: "invoices", Reason: "the user did not ask for it (0.11)", Observed: true, DurationMs: 307}},
		{Type: sessionstore.EventToolResult, SessionID: "g1", TsUnixNano: at(3), Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "crm.void_invoice", Status: "completed"}},
		{Type: sessionstore.EventTurnEnded, SessionID: "g1", TsUnixNano: at(4), Turn: &sessionstore.TurnPayload{TurnID: "t1", Status: "done", Phase: "done"}},
	} {
		rec.Observe(ev)
	}
	for _, s := range spans.Ended() {
		if s.Name() != "tool crm.void_invoice" {
			continue
		}
		if attr(s, "tide.tool.guard.decision").AsString() != "needs_approval" || attr(s, "tide.tool.guard.rule").AsString() != "invoices" ||
			attr(s, "tide.tool.guard.ms").AsInt64() != 307 || !attr(s, "tide.tool.guard.observed").AsBool() {
			t.Fatal("the call's span must carry the guard's decision, its rule, its duration and that it was only observed")
		}
		return
	}
	t.Fatal("no tool span")
}
