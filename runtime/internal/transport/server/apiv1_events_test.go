package server

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func TestV1Events_APublicShapeForEachKindOfEvent(t *testing.T) {
	text := func(s string) []sessionstore.MessagePart { return []sessionstore.MessagePart{{Type: "text", Text: s}} }
	for _, c := range []struct {
		ev   sessionstore.Event
		kind string
		data map[string]any
	}{
		{sessionstore.Event{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: "hi"}}, "message", map[string]any{"role": "user", "content": "hi"}},
		{sessionstore.Event{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: "Reserve 3 bags", Extra: map[string]any{sessionstore.AgentAuthorExtraKey: map[string]any{"app": "agent-a", "kind": "agent_message", "thread": "sess-a", "session": "sess-a"}}}}, "message", map[string]any{"role": "user", "content": "Reserve 3 bags", "from": map[string]any{"agent": "agent-a", "conversation": "sess-a", "kind": "agent_message"}}},
		{sessionstore.Event{Type: sessionstore.EventAssistantDelta, Message: &sessionstore.MessagePayload{Role: "assistant", Parts: text("He")}}, "text.delta", map[string]any{"text": "He"}},
		{sessionstore.Event{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant", Content: "Hello"}}, "message", map[string]any{"role": "assistant", "content": "Hello"}},
		{sessionstore.Event{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant", Content: "Done", Reasoning: "Checked types first."}}, "message", map[string]any{"role": "assistant", "content": "Done", "reasoning": "Checked types first."}},
		{sessionstore.Event{Type: sessionstore.EventCostUpdate, Cost: &sessionstore.CostPayload{TokensIn: 1200, TokensOut: 180, ReasoningTokens: 40, UsdTotal: 0.02}}, "usage.updated", map[string]any{"input_tokens": 1200, "output_tokens": 180, "reasoning_tokens": 40}},
		{sessionstore.Event{Type: sessionstore.EventContextTokens, CtxTokens: &sessionstore.ContextTokensPayload{Total: 4000, Limit: 200000, Pressure: 0.02, WindowKnown: true}}, "context", map[string]any{"tokens": 4000, "limit": 200000, "pressure": 0.02, "window_known": true}},
		{sessionstore.Event{Type: sessionstore.EventContextCompacting, CtxCompact: &sessionstore.ContextCompactPayload{CutoffSeq: 24, Strategy: "summarize", TokensBefore: 112000}}, "context.compacting", map[string]any{"cutoff_seq": 24, "strategy": "summarize", "used_tokens": 112000}},
		{sessionstore.Event{Type: sessionstore.EventSessionRenamed, Meta: &sessionstore.MetaPayload{Title: "Fix token check"}}, "conversation.updated", map[string]any{"title": "Fix token check"}},
		{sessionstore.Event{Type: sessionstore.EventToolCall, Tool: &sessionstore.ToolPayload{CallID: "c-str", Name: "filesystem__write", Status: "streaming", Detail: "README.md", LiveTokens: 120}}, "tool.progress", map[string]any{"id": "c-str", "name": "filesystem__write", "status": "streaming", "detail": "README.md", "live_tokens": 120}},
		{sessionstore.Event{Type: sessionstore.EventToolCall, Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "mcp_shop.refund", Arguments: map[string]any{"order": "7"}, Status: "pending"}}, "tool.call", map[string]any{"id": "c1", "name": "mcp_shop.refund", "arguments": map[string]any{"order": "7"}}},
		{sessionstore.Event{Type: sessionstore.EventToolResult, Tool: &sessionstore.ToolPayload{CallID: "c1", Name: "mcp_shop.refund", Status: "completed", DurationMs: 340, Parts: text(`{"ok":true}`)}}, "tool.result", map[string]any{"id": "c1", "name": "mcp_shop.refund", "status": "completed", "duration_ms": 340, "output": `{"ok":true}`}},
		{sessionstore.Event{Type: sessionstore.EventToolResult, Tool: &sessionstore.ToolPayload{CallID: "c2", Name: "x", Status: "errored", Error: "boom"}}, "tool.result", map[string]any{"id": "c2", "name": "x", "status": "errored", "error": "boom"}},
		{sessionstore.Event{Type: sessionstore.EventToolCall, Tool: &sessionstore.ToolPayload{CallID: "c4", Name: "context_builder__execute_tool", Arguments: map[string]any{"name": "mcp_shop.refund", "params": map[string]any{"order": "7"}}, Status: "pending"}}, "tool.call", map[string]any{"id": "c4", "name": "mcp_shop.refund", "arguments": map[string]any{"order": "7"}}},
		{sessionstore.Event{Type: sessionstore.EventToolCall, Tool: &sessionstore.ToolPayload{CallID: "c5", Name: "context_builder.execute_tool", Arguments: map[string]any{"name": "mcp_shop.refund", "params": `{"order":"8"}`}, Status: "pending"}}, "tool.call", map[string]any{"id": "c5", "name": "mcp_shop.refund", "arguments": map[string]any{"order": "8"}}},
		{sessionstore.Event{Type: sessionstore.EventToolResult, Tool: &sessionstore.ToolPayload{CallID: "c4", Name: "context_builder__execute_tool", Arguments: map[string]any{"name": "mcp_shop.refund"}, Status: "completed", Parts: text(`{"ok":true}`)}}, "tool.result", map[string]any{"id": "c4", "name": "mcp_shop.refund", "status": "completed", "output": `{"ok":true}`}},
		{sessionstore.Event{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "a1", Kind: "tool_call", ToolName: "mcp_shop.refund", ToolParams: map[string]any{"order": "7"}, RiskLevel: "high", Reason: "Confirm refund", CallID: "c1"}}, "approval.requested", map[string]any{"id": "a1", "kind": "tool_call", "action": "mcp_shop.refund", "params": map[string]any{"order": "7"}, "risk": "high", "reason": "Confirm refund", "call_id": "c1"}},
		{sessionstore.Event{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "a2", Kind: "tool_call", ToolName: "mcp_shop.refund", CallID: "c3", Payload: map[string]any{"card": "Refund order 7\n€12.00 → card", "secret": "x"}}}, "approval.requested", map[string]any{"id": "a2", "kind": "tool_call", "action": "mcp_shop.refund", "params": map[string]any{}, "call_id": "c3", "card": "Refund order 7\n€12.00 → card"}},
		{sessionstore.Event{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "g1", Kind: "tool_call", ToolName: "mcp_shop.refund", CallID: "c4", Reason: "This refunds a customer.", Payload: map[string]any{"guard": map[string]any{"rule": "refunds", "message": map[string]any{"fr": "Ceci rembourse un client."}}}}}, "approval.requested", map[string]any{"id": "g1", "kind": "tool_call", "action": "mcp_shop.refund", "params": map[string]any{}, "call_id": "c4", "reason": "This refunds a customer.", "guard": map[string]any{"rule": "refunds", "message": map[string]any{"fr": "Ceci rembourse un client."}}}},
		{sessionstore.Event{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "q1", Kind: "question", Reason: "Which room?", Payload: map[string]any{"choices": []any{"Main", "Club"}, "allow_custom": true}}}, "approval.requested", map[string]any{"id": "q1", "kind": "question", "action": "", "params": map[string]any{}, "question": "Which room?", "choices": []any{"Main", "Club"}, "allow_custom": true}},
		{sessionstore.Event{Type: sessionstore.EventApprovalGranted, Approval: &sessionstore.ApprovalPayload{ID: "a1"}}, "approval.resolved", map[string]any{"id": "a1", "decision": "approved"}},
		{sessionstore.Event{Type: sessionstore.EventApprovalGranted, Approval: &sessionstore.ApprovalPayload{ID: "a1", Status: "approved_always"}}, "approval.resolved", map[string]any{"id": "a1", "decision": "approved", "scope": "session"}},
		{sessionstore.Event{Type: sessionstore.EventApprovalDenied, Approval: &sessionstore.ApprovalPayload{ID: "a1"}}, "approval.resolved", map[string]any{"id": "a1", "decision": "denied"}},
		{sessionstore.Event{Type: sessionstore.EventApprovalGranted, Approval: &sessionstore.ApprovalPayload{ID: "q1", Kind: "question", Reason: "Main room"}}, "approval.resolved", map[string]any{"id": "q1", "decision": "approved", "reason": "Main room"}},
		{sessionstore.Event{Type: sessionstore.EventApprovalDenied, Approval: &sessionstore.ApprovalPayload{ID: "a2", Reason: "wrong date"}}, "approval.resolved", map[string]any{"id": "a2", "decision": "denied", "reason": "wrong date"}},
		{sessionstore.Event{Type: sessionstore.EventTodoAdded, Todo: &sessionstore.TodoPayload{ID: "t1", Text: "Run npm test", Status: "pending"}}, "plan.updated", map[string]any{"todo": map[string]any{"id": "t1", "title": "Run npm test", "status": "pending"}}},
		{sessionstore.Event{Type: sessionstore.EventTodoUpdated, Todo: &sessionstore.TodoPayload{ID: "t1", Status: "completed"}}, "plan.updated", map[string]any{"todo": map[string]any{"id": "t1", "status": "completed"}}},
		{sessionstore.Event{Type: sessionstore.EventMessageQueued, Queue: &sessionstore.QueuePayload{ID: "q1", CorrelationID: "cmsg_1", Message: "Run tests next", Position: 1}}, "queue.updated", map[string]any{"action": "queued", "id": "q1", "message": "Run tests next", "position": 1, "client_message_id": "cmsg_1"}},
		{sessionstore.Event{Type: sessionstore.EventMessageStarted, CorrelationID: "cmsg_1"}, "queue.updated", map[string]any{"action": "started", "client_message_id": "cmsg_1"}},
		{sessionstore.Event{Type: sessionstore.EventMessageCancelled, CorrelationID: "cmsg_1"}, "queue.updated", map[string]any{"action": "cancelled", "client_message_id": "cmsg_1"}},
		{sessionstore.Event{Type: sessionstore.EventTurnStarted, Turn: &sessionstore.TurnPayload{TurnID: "t"}}, "turn.started", map[string]any{}},
		{sessionstore.Event{Type: sessionstore.EventSessionInterrupt}, "turn.ended", map[string]any{"status": "interrupted"}},
		{sessionstore.Event{Type: sessionstore.EventTurnEnded, Turn: &sessionstore.TurnPayload{TurnID: "t", Status: "completed"}}, "turn.ended", map[string]any{"status": "completed"}},
		{sessionstore.Event{Type: sessionstore.EventError, Error: &sessionstore.ErrorPayload{Code: "rate_limited", Message: "busy"}}, "error", map[string]any{"code": "rate_limited", "message": "busy", "retryable": true}},
		{sessionstore.Event{Type: sessionstore.EventError, Error: &sessionstore.ErrorPayload{Code: "daemon_restarted", Message: `turn a9dc75f6-4f20-498a-b976-14f7597d5dfe was in phase "running" at daemon restart`}}, "error", map[string]any{"code": "daemon_restarted", "message": "The runtime restarted before this turn finished.", "retryable": true}},
	} {
		kind, data, ok := v1PublicEvent(c.ev)
		raw, _ := json.Marshal(data)
		want, _ := json.Marshal(c.data)
		if !ok || kind != c.kind || string(raw) != string(want) {
			t.Errorf("%s: got %v %s %s, want %s %s", c.ev.Type, ok, kind, raw, c.kind, want)
		}
	}
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventToolCall, Tool: &sessionstore.ToolPayload{CallID: "c", Name: "context_builder__execute_tool", Status: "streaming"}},
		{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant"}},
		{Type: sessionstore.EventSystemMessage, Message: &sessionstore.MessagePayload{Role: "system", Content: "secret prompt"}},
		{Type: sessionstore.EventTurnPhaseChanged, Turn: &sessionstore.TurnPayload{Phase: "running"}},
	} {
		if kind, _, ok := v1PublicEvent(ev); ok {
			t.Errorf("%s is internal, sent as %s", ev.Type, kind)
		}
	}
}

func TestV1Events_ReplayThenLiveWithoutGapsOrRepeats(t *testing.T) {
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	d := signingTestDaemon()
	d.sessionStore, d.sessionPaths = bus, paths
	d.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	add := func(ev sessionstore.Event) uint64 {
		t.Helper()
		ev.SessionID, ev.AppID, ev.UserID = "conv-ev", "shop", "ada"
		seq, err := bus.Append(ctx, ev)
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	say := func(role, text string) uint64 {
		typ := sessionstore.EventUserMessage
		if role == "assistant" {
			typ = sessionstore.EventAssistantMessage
		}
		return add(sessionstore.Event{Type: typ, Message: &sessionstore.MessagePayload{Role: role, Content: text}})
	}
	say("user", "old question")
	since := say("assistant", "old answer")
	say("user", "new question")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.v1StreamEvents(w, r, "conv-ev", since, true)
	}))
	defer srv.Close()
	res, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		add(sessionstore.Event{Type: sessionstore.EventTurnStarted, Turn: &sessionstore.TurnPayload{TurnID: "t"}})
		add(sessionstore.Event{Type: sessionstore.EventAssistantDelta, Message: &sessionstore.MessagePayload{Role: "assistant", Parts: []sessionstore.MessagePart{{Type: "text", Text: "Hi"}}}})
		say("assistant", "Hi there")
		add(sessionstore.Event{Type: sessionstore.EventTurnEnded, Turn: &sessionstore.TurnPayload{TurnID: "t", Status: "completed"}})
		say("user", "after the end")
	}()
	var got []string
	last := uint64(0)
	sc := bufio.NewScanner(res.Body)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for sc.Scan() {
			line := sc.Text()
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				got = append(got, v)
			}
			if v, ok := strings.CutPrefix(line, "data: "); ok {
				var e struct {
					Seq uint64
					At  string
				}
				_ = json.Unmarshal([]byte(v), &e)
				if e.Seq <= last {
					t.Errorf("seq %d after %d", e.Seq, last)
				}
				if _, err := time.Parse(time.RFC3339Nano, e.At); err != nil {
					t.Errorf("event %d has no time: %q", e.Seq, e.At)
				}
				last = e.Seq
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("the stream did not end after the turn: %v", got)
	}
	if want := "message turn.started text.delta message turn.ended"; strings.Join(got, " ") != want {
		t.Fatalf("got %v, want %s", got, want)
	}
}

func TestV1Events_StopsWhenTheAgentWaitsForADecision(t *testing.T) {
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	d := signingTestDaemon()
	d.sessionStore, d.sessionPaths = bus, paths
	d.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.v1StreamEvents(w, r, "conv-ap", 0, true)
	}))
	defer srv.Close()
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = bus.Append(context.Background(), sessionstore.Event{Type: sessionstore.EventApprovalRequest, SessionID: "conv-ap", AppID: "shop", UserID: "ada",
			Approval: &sessionstore.ApprovalPayload{ID: "a1", Kind: "tool_call", ToolName: "mcp_shop.refund", Status: "pending"}})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil || !strings.Contains(string(body), "event: approval.requested") {
		t.Fatalf("%v %s", err, body)
	}
}

func TestV1Events_UntilNowReplaysEveryTurnAndEnds(t *testing.T) {
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	d := signingTestDaemon()
	d.sessionStore, d.sessionPaths = bus, paths
	d.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: "one"}},
		{Type: sessionstore.EventTurnEnded, Turn: &sessionstore.TurnPayload{TurnID: "t1", Status: "completed"}},
		{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: "two"}},
		{Type: sessionstore.EventTurnEnded, Turn: &sessionstore.TurnPayload{TurnID: "t2", Status: "completed"}},
	} {
		ev.SessionID, ev.AppID, ev.UserID = "conv-now", "shop", "ada"
		if _, err := bus.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.v1StreamEvents(w, r, "conv-now", 0, false)
	}))
	defer srv.Close()
	done := make(chan string)
	go func() {
		res, err := http.Get(srv.URL + "?until=now")
		if err != nil {
			done <- err.Error()
			return
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		done <- string(body)
	}()
	select {
	case body := <-done:
		if n := strings.Count(body, "event: turn.ended"); n != 2 {
			t.Fatalf("replayed %d turn ends, want 2:\n%s", n, body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("until=now did not end after the replay")
	}
}

func TestV1Events_UntilSettledStaysOpenAcrossOptOutModeSwitch(t *testing.T) {
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	d := signingTestDaemon()
	d.sessionStore, d.sessionPaths = bus, paths
	d.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventTurnStarted, Turn: &sessionstore.TurnPayload{TurnID: "t1"}},
		{
			Type: sessionstore.EventApprovalRequest,
			Approval: &sessionstore.ApprovalPayload{
				ID:       "ms-1",
				Kind:     "mode_switch",
				Status:   "pending",
				ToolName: "change_mode",
				Payload: map[string]any{
					"from":       "plan",
					"to":         "build",
					"from_label": "Plan",
					"to_label":   "Build",
					"timeout_ms": int64(10000),
				},
			},
		},
		{
			Type: sessionstore.EventApprovalGranted,
			Approval: &sessionstore.ApprovalPayload{
				ID:     "ms-1",
				Kind:   "mode_switch",
				Status: "applied",
			},
		},
		{
			Type: sessionstore.EventSystemMessage,
			Message: &sessionstore.MessagePayload{
				Role:    "system",
				Content: "Mode switched to: build",
				Extra: map[string]any{
					"source":  "mode_switch",
					"mode_id": "build",
				},
			},
		},
		{Type: sessionstore.EventTurnEnded, Turn: &sessionstore.TurnPayload{TurnID: "t1", Status: "completed"}},
	} {
		ev.SessionID, ev.AppID, ev.UserID = "conv-ms", "shop", "ada"
		if _, err := bus.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.v1StreamEvents(w, r, "conv-ms", 0, true)
	}))
	defer srv.Close()
	res, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	body := string(raw)
	for _, want := range []string{"event: approval.requested", "event: approval.resolved", "event: mode.changed", "event: turn.ended"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in settled stream:\n%s", want, body)
		}
	}
}

func TestV1Events_MultiPlanSubmissionAndHydration(t *testing.T) {
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	d := signingTestDaemon()
	d.sessionStore, d.sessionPaths = bus, paths
	d.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	for _, ev := range []sessionstore.Event{
		{Type: sessionstore.EventSessionStarted, Meta: &sessionstore.MetaPayload{Title: "Multi-plan"}},
		{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: "Design auth"}},
		{
			Type: sessionstore.EventApprovalRequest,
			Approval: &sessionstore.ApprovalPayload{
				ID:     "plan-1",
				Kind:   "question",
				Status: "pending",
				Reason: "Plan v1: Auth Middleware",
				Payload: map[string]any{
					"question":      "Plan v1: Auth Middleware",
					"response_type": "plan",
					"content":       "## Step 1\nUse Redis sessions.",
					"approve_label": "Approve & Build",
					"deny_label":    "Request changes",
				},
			},
		},
		{
			Type: sessionstore.EventApprovalDenied,
			Approval: &sessionstore.ApprovalPayload{
				ID:     "plan-1",
				Kind:   "question",
				Status: "denied",
				Reason: "Use SQLite instead of Redis",
			},
		},
		{
			Type: sessionstore.EventApprovalRequest,
			Approval: &sessionstore.ApprovalPayload{
				ID:     "plan-2",
				Kind:   "question",
				Status: "pending",
				Reason: "Plan v2: SQLite Auth Middleware",
				Payload: map[string]any{
					"question":      "Plan v2: SQLite Auth Middleware",
					"response_type": "plan",
					"content":       "## Step 1\nUse SQLite sessions.",
					"steps": []map[string]any{
						{"title": "Create session table", "detail": "Add SQLite migration"},
					},
				},
			},
		},
		{
			Type: sessionstore.EventApprovalGranted,
			Approval: &sessionstore.ApprovalPayload{
				ID:     "plan-2",
				Kind:   "question",
				Status: "approved",
				Reason: "## Step 1\nUse SQLite sessions with 24h TTL.",
			},
		},
		{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant", Content: "Implemented SQLite auth."}},
		{Type: sessionstore.EventTurnEnded, Turn: &sessionstore.TurnPayload{TurnID: "t1", Status: "completed"}},
	} {
		ev.SessionID, ev.AppID, ev.UserID = "conv-plans", "tidecode", "paul"
		if _, err := bus.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.v1StreamEvents(w, r, "conv-plans", 0, false)
	}))
	defer srv.Close()
	res, err := http.Get(srv.URL + "?until=now")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	sse := string(raw)
	for _, want := range []string{`"response_type":"plan"`, `"content":"## Step 1\nUse Redis sessions."`, `"approve_label":"Approve \u0026 Build"`, `"id":"plan-2"`} {
		if !strings.Contains(sse, want) {
			t.Fatalf("missing %q in SSE replay:\n%s", want, sse)
		}
	}

	st, err := bus.State("conv-plans")
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := d.v1BuildRichMessages("conv-plans", "tidecode", st.Snapshot(), 0, 50)
	serialized, _ := json.Marshal(msgs)
	hydrated := string(serialized)
	for _, want := range []string{`"id":"plan-1"`, `"id":"plan-2"`, `"response_type":"plan"`, `Use SQLite instead of Redis`, `Use SQLite sessions with 24h TTL.`} {
		if !strings.Contains(hydrated, want) {
			t.Fatalf("missing %q in hydrated messages:\n%s", want, hydrated)
		}
	}
}

func TestV1Events_SanitizesTurnRetryMessage(t *testing.T) {
	ev := sessionstore.Event{
		Type:      sessionstore.EventTurnRetry,
		SessionID: "conv-retry",
		Retry: &sessionstore.RetryPayload{
			Attempt:   2,
			Max:       4,
			Code:      "network_error",
			Message:   `Post "https://gateway.internal.example/v1/chat/completions": dial tcp: lookup gateway.internal.example on 127.0.0.53:53: no such host`,
			RetryInMs: 3000,
		},
	}
	kind, data, ok := v1PublicEvent(ev)
	if !ok || kind != "turn.retry" {
		t.Fatalf("unexpected v1PublicEvent result: ok=%v kind=%q", ok, kind)
	}
	msg, _ := data["message"].(string)
	if strings.Contains(msg, "gateway.internal.example") || strings.Contains(msg, "Post ") {
		t.Fatalf("internal gateway URL leaked in turn.retry message: %q", msg)
	}
	if msg != "Network connection unavailable (DNS lookup failed)" {
		t.Fatalf("unexpected sanitized retry message: %q", msg)
	}
}
