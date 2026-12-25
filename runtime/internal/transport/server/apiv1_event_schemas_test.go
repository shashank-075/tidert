package server

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func v1EveryEventKind() []sessionstore.Event {
	yes := true
	parts := []sessionstore.MessagePart{{Type: "text", Text: "Hi"}}
	file := []sessionstore.BlobRef{{Hash: "sha256-ab", Mime: "text/csv", Size: 12, Name: "orders.csv"}}
	tool := func(status string) *sessionstore.ToolPayload {
		return &sessionstore.ToolPayload{CallID: "call_1", Name: "crm.find_order", Arguments: map[string]any{"order": "A1", "intent": "Find the order"}, Status: status, LiveTokens: 12, Detail: "A1", Parts: []sessionstore.MessagePart{{Type: "text", Text: `{"order":"A1"}`}}, Error: "", DurationMs: 40, UnifiedDiff: "--- a\n+++ b\n", Files: file}
	}
	failed := tool("errored")
	failed.Error = "the user denied this action"
	agent := &sessionstore.AgentPayload{RunID: "run_1", ParentRunID: "run_0", Kind: "researcher", ChildSessionID: "conv-1/run_1", Status: "running", ResultSummary: "Done", Task: "Find the order", Error: "", ToolCalls: 2, TokensIn: 100, TokensOut: 20, DurationMs: 900, CurrentTool: "crm.find_order"}
	ended := *agent
	ended.Status, ended.Error = "failed", "the tool failed"
	return []sessionstore.Event{
		{Type: sessionstore.EventSystemMessage, Message: &sessionstore.MessagePayload{Role: "system", Content: "mode", Extra: map[string]any{"source": "mode_switch", "mode_id": "plan", "mode_label": "Plan"}}},
		{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: "Where is my order?", ClientMessageID: "c1", Attachments: file, Extra: map[string]any{sessionstore.AgentAuthorExtraKey: map[string]any{"app": "sales", "kind": "agent_message", "session": "conv-9"}}}},
		{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant", Content: "It ships today.", Reasoning: "The order is paid."}},
		{Type: sessionstore.EventAssistantReasoningDelta, Message: &sessionstore.MessagePayload{Role: "assistant", Parts: parts}},
		{Type: sessionstore.EventAssistantDelta, Message: &sessionstore.MessagePayload{Role: "assistant", Parts: parts}},
		{Type: sessionstore.EventToolCall, Tool: tool("streaming")},
		{Type: sessionstore.EventToolCall, Tool: tool("pending")},
		{Type: sessionstore.EventToolProgress, Tool: tool("completed")},
		{Type: sessionstore.EventToolResult, Tool: tool("completed")},
		{Type: sessionstore.EventToolResult, Tool: failed},
		{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "apr_1", Kind: "tool_call", ToolName: "crm.refund", ToolParams: map[string]any{"order": "A1"}, RiskLevel: "high", CallID: "call_2", Reason: "Refunds need a person", Payload: map[string]any{"card": "refund"}}},
		{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "apr_2", Kind: "question", ToolName: "ask_user", Reason: "Which size?", Payload: map[string]any{"response_type": "answer", "choices": []any{"S", "M"}, "allow_multiple": false, "allow_custom": true, "placeholder": "Size"}}},
		{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "apr_3", Kind: "mode_switch", ToolName: "switch_mode", Payload: map[string]any{"from": "chat", "to": "plan", "from_label": "Chat", "to_label": "Plan", "timeout_ms": 5000}}},
		{Type: sessionstore.EventApprovalGranted, Approval: &sessionstore.ApprovalPayload{ID: "apr_1", Status: "approved_always", Reason: "ok"}},
		{Type: sessionstore.EventApprovalDenied, Approval: &sessionstore.ApprovalPayload{ID: "apr_2", Status: sessionstore.ApprovalAnswered}},
		{Type: sessionstore.EventTurnStarted, Turn: &sessionstore.TurnPayload{TurnID: "t1"}},
		{Type: sessionstore.EventSessionInterrupt},
		{Type: sessionstore.EventTurnEnded, Turn: &sessionstore.TurnPayload{TurnID: "t1", Status: "done"}},
		{Type: sessionstore.EventAgentSpawn, Agent: agent},
		{Type: sessionstore.EventAgentProgress, Agent: agent},
		{Type: sessionstore.EventAgentResult, Agent: &ended},
		{Type: sessionstore.EventWorkspaceWrite, Workspace: &sessionstore.WorkspacePayload{Path: "notes/a.md", Bytes: 30}},
		{Type: sessionstore.EventWorkspaceDelete, Workspace: &sessionstore.WorkspacePayload{Path: "notes/b.md"}},
		{Type: sessionstore.EventGoalSet, Message: &sessionstore.MessagePayload{Content: "Ship the order"}},
		{Type: sessionstore.EventTodoAdded, Todo: &sessionstore.TodoPayload{ID: "1", Text: "Find the order", Status: "pending"}},
		{Type: sessionstore.EventTodoUpdated, Todo: &sessionstore.TodoPayload{ID: "1", Status: "completed"}},
		{Type: sessionstore.EventContextCompacting, CtxCompact: &sessionstore.ContextCompactPayload{CutoffSeq: 40, Reason: "window", Strategy: "summary", TokensBefore: 90000}},
		{Type: sessionstore.EventContextCompacted, CtxCompact: &sessionstore.ContextCompactPayload{CutoffSeq: 40, NewContextTokens: 20000, TokensFreed: 70000}},
		{Type: sessionstore.EventCostUpdate, Cost: &sessionstore.CostPayload{TokensIn: 1000, TokensOut: 50, ReasoningTokens: 10, CacheReadTokens: 800, CacheWriteTokens: 100, ContextTokens: 1050}},
		{Type: sessionstore.EventContextTokens, CtxTokens: &sessionstore.ContextTokensPayload{Total: 1050, Window: 200000, Limit: 180000, WindowKnown: true, CompactAt: 160000, Pressure: 0.01, Breakdown: &sessionstore.ContextBreakdown{Total: 1050, Instructions: 500, Exact: true}}},
		{Type: sessionstore.EventSessionRenamed, Meta: &sessionstore.MetaPayload{Title: "Order A1"}},
		{Type: sessionstore.EventBackgroundTask, Background: &sessionstore.BackgroundTaskPayload{TaskID: "task_1", Tool: "bash.run", Label: "npm test", State: "errored", Error: "exit 1"}},
		{Type: sessionstore.EventTurnRetry, Retry: &sessionstore.RetryPayload{Attempt: 2, Max: 3, Message: "busy", Code: "rate_limited", RetryInMs: 1000}},
		{Type: sessionstore.EventWidget, Widget: &sessionstore.WidgetPayload{ID: "w1", Kind: "chart", State: map[string]any{"points": []any{1, 2}}}},
		{Type: sessionstore.EventPreview, Preview: &sessionstore.PreviewPayload{ID: "p1", URL: "http://localhost:5173", Status: "ready", Payload: map[string]any{"port": 5173}}},
		{Type: sessionstore.EventMessageQueued, Queue: &sessionstore.QueuePayload{ID: "q1", CorrelationID: "c2", Message: "and the invoice?", Position: 1, Inject: true, AttachmentCount: 1}},
		{Type: sessionstore.EventMessageStarted, Queue: &sessionstore.QueuePayload{ID: "q1", CorrelationID: "c2"}},
		{Type: sessionstore.EventMessageCancelled, Queue: &sessionstore.QueuePayload{ID: "q2"}},
		{Type: sessionstore.EventQueueCleared},
		{Type: sessionstore.EventError, Error: &sessionstore.ErrorPayload{Code: "rate_limited", Message: "slow down", Retry: &yes}},
	}
}

func TestV1Events_EveryKindFitsItsDescriptionOnEveryStream(t *testing.T) {
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC).UnixNano()
	var conv, global, family bytes.Buffer
	send := v1EventSenderOpts(&conv, "conv-1", "", 0, false, true)
	seen := map[string]bool{}
	for i, ev := range v1EveryEventKind() {
		ev.Seq, ev.SessionID, ev.AppID, ev.TsUnixNano = uint64(i+1), "conv-1", "shop", at
		send(ev)
		kind, data, ok := v1PublicEvent(ev)
		if !ok || !v1DecorateEventData(kind, data, "", true) {
			continue
		}
		seen[kind] = true
		g := map[string]any{}
		for k, v := range data {
			g[k] = v
		}
		g["seq"], g["conversation"], g["agent"], g["parent"] = ev.Seq, "conv-1/run_1", "shop", "conv-1"
		raw, _ := json.Marshal(g)
		global.WriteString("id: conv-1/" + strconv.Itoa(i+1) + "\nevent: " + kind + "\ndata: " + string(raw) + "\n\n")
		if kind == "file.changed" {
			continue
		}
		data["seq"], data["conversation"], data["path"], data["at"] = ev.Seq, "conv-1/run_1", []string{"run_1"}, ev.Time().Format(time.RFC3339Nano)
		raw, _ = json.Marshal(data)
		family.WriteString("event: " + kind + "\ndata: " + string(raw) + "\n\n")
	}
	header, _ := json.Marshal(map[string]any{"id": "conv-1", "agent": "shop", "status": "running", "pending_approvals": []any{}})
	start, _ := json.Marshal(map[string]any{"code": "quota_reached", "message": "The plan's limit is reached.", "retryable": true, "trace_id": "tr_1", "status": 429, "retry_after_seconds": 60})
	conv.WriteString("event: conversation\ndata: " + string(header) + "\n\nevent: error\ndata: " + string(start) + "\n\n")
	seen["conversation"] = true
	v1RecordSample(t, "GET", "/v1/conversations/conv-1/events", 200, "text/event-stream", nil, conv.Bytes())
	v1RecordSample(t, "GET", "/v1/events", 200, "text/event-stream", nil, global.Bytes())
	v1RecordSample(t, "GET", "/v1/conversations/conv-1/events?family=true", 200, "text/event-stream", nil, family.Bytes())
	described := map[string]bool{}
	comps, _ := v1Spec()["components"].(map[string]any)
	events, _ := comps["x-events"].(map[string]any)
	for k := range events {
		described[k] = true
	}
	made := v1EventKindsInCode(t)
	var problems []string
	for k := range made {
		if !described[k] {
			problems = append(problems, k+" is sent by the runtime, but components.x-events does not describe it")
		}
		if !seen[k] {
			problems = append(problems, k+" is sent by the runtime, but v1EveryEventKind makes no example of it")
		}
	}
	for k := range described {
		if !made[k] {
			problems = append(problems, k+" is described in components.x-events, but the runtime never sends it")
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}
}

func v1EventKindsInCode(t *testing.T) map[string]bool {
	t.Helper()
	g := v1LoadCodeGraph(t)
	out := map[string]bool{}
	for _, name := range []string{"v1PublicEvent", "v1AgentEvent", "v1ContextEvent"} {
		for _, fd := range g.funcs[name] {
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) == 3 {
					if lit, ok := ret.Results[0].(*ast.BasicLit); ok {
						if k, _ := strconv.Unquote(lit.Value); k != "" {
							out[k] = true
						}
					}
				}
				return true
			})
		}
	}
	for _, fds := range g.funcs {
		for _, fd := range fds {
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if lit, ok := n.(*ast.BasicLit); ok {
					if s, err := strconv.Unquote(lit.Value); err == nil && strings.HasPrefix(s, "event: ") {
						if k, _, _ := strings.Cut(strings.TrimPrefix(s, "event: "), "\n"); k != "%s" && k != "" {
							out[k] = true
						}
					}
				}
				return true
			})
		}
	}
	if len(out) < 10 {
		t.Fatalf("found only %d event kinds in the code", len(out))
	}
	return out
}
