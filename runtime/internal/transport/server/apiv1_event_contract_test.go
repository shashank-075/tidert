package server

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func v1DocumentedEventFields(t *testing.T) map[string]map[string]bool {
	t.Helper()
	raw, err := os.ReadFile("../../../../docs-site/docs/api/api-your-interface.md")
	if err != nil {
		t.Fatalf("the event reference is the contract and must be readable: %v", err)
	}
	row := regexp.MustCompile("^\\| `([a-z]+(?:\\.[a-z_]+)?)` \\| (.*?) \\| ")
	tick := regexp.MustCompile("`([a-z_]+)`")
	out := map[string]map[string]bool{}
	_, section, found := strings.Cut(string(raw), "\n## 4. Render each SSE event\n")
	if !found {
		t.Fatal("the event reference lives under \"## 4. Render each SSE event\"")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	for _, line := range strings.Split(section, "\n") {
		m := row.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		fields := map[string]bool{}
		for _, f := range tick.FindAllStringSubmatch(m[2], -1) {
			fields[f[1]] = true
		}
		out[m[1]] = fields
	}
	return out
}

func v1EveryFieldOfEveryEvent() []sessionstore.Event {
	text := []sessionstore.MessagePart{{Type: "text", Text: `{"ok":true}`}}
	tool := func(status string) *sessionstore.ToolPayload {
		return &sessionstore.ToolPayload{CallID: "c1", Name: "mcp_shop.refund", Arguments: map[string]any{"order": "7", "intent": "refund"}, Status: status,
			Detail: "order 7", LiveTokens: 9, Parts: text, DurationMs: 12, UnifiedDiff: "--- a\n+++ b\n", Files: []sessionstore.BlobRef{{Hash: "h", Mime: "text/plain", Size: 1, Name: "a.txt"}}, Error: "boom"}
	}
	agent := &sessionstore.AgentPayload{RunID: "r1", ParentRunID: "r0", Kind: "researcher", ChildSessionID: "child-1", Status: "completed", ResultSummary: "done", Task: "look", Error: "x", ToolCalls: 2, CurrentTool: "web.search", DurationMs: 30, TokensIn: 5, TokensOut: 6}
	question := map[string]any{"response_type": "answer", "content": "c", "steps": []any{"s"}, "approve_label": "ok", "deny_label": "no", "choices": []any{"a"}, "recommended": "a",
		"allow_multiple": true, "allow_custom": true, "default": "a", "placeholder": "p", "multiline": true, "form": map[string]any{}, "card": "Refund?", "guard": map[string]any{"rule": "r"}}
	return []sessionstore.Event{
		{Type: sessionstore.EventSystemMessage, Message: &sessionstore.MessagePayload{Role: "system", Content: "Build", Extra: map[string]any{"source": "mode_switch", "mode_id": "build", "mode_label": "Build"}}},
		{Type: sessionstore.EventUserMessage, Message: &sessionstore.MessagePayload{Role: "user", Content: "hi", ClientMessageID: "cm", Attachments: []sessionstore.BlobRef{{Hash: "h", Mime: "image/png", Size: 3, Name: "a.png"}},
			Extra: map[string]any{sessionstore.AgentAuthorExtraKey: map[string]any{"app": "agent-a", "kind": "agent_message", "session": "s-a"}}}},
		{Type: sessionstore.EventAssistantMessage, Message: &sessionstore.MessagePayload{Role: "assistant", Content: "hello", Reasoning: "why"}},
		{Type: sessionstore.EventAssistantReasoningDelta, Message: &sessionstore.MessagePayload{Role: "assistant", Content: "th"}},
		{Type: sessionstore.EventAssistantDelta, Message: &sessionstore.MessagePayload{Role: "assistant", Content: "he"}},
		{Type: sessionstore.EventToolCall, Tool: tool("streaming")},
		{Type: sessionstore.EventToolCall, Tool: tool("pending")},
		{Type: sessionstore.EventToolProgress, Tool: tool("completed")},
		{Type: sessionstore.EventToolResult, Tool: tool("completed")},
		{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "a1", Kind: "tool_call", ToolName: "mcp_shop.refund", ToolParams: map[string]any{"order": "7"}, RiskLevel: "high", CallID: "c1", Reason: "why", Payload: question}},
		{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "a2", Kind: "question", ToolName: "ask_user", Reason: "Which?", Payload: question}},
		{Type: sessionstore.EventApprovalRequest, Approval: &sessionstore.ApprovalPayload{ID: "a3", Kind: "mode_switch", ToolName: "switch_mode", Reason: "go", Payload: map[string]any{"from": "plan", "to": "build", "from_label": "Plan", "to_label": "Build", "timeout_ms": 5000}}},
		{Type: sessionstore.EventApprovalGranted, Approval: &sessionstore.ApprovalPayload{ID: "a1", Status: "approved_always", Reason: "fine"}},
		{Type: sessionstore.EventTurnStarted},
		{Type: sessionstore.EventTurnEnded, Turn: &sessionstore.TurnPayload{Status: "done"}},
		{Type: sessionstore.EventAgentSpawn, Agent: agent},
		{Type: sessionstore.EventAgentProgress, Agent: agent},
		{Type: sessionstore.EventAgentResult, Agent: agent},
		{Type: sessionstore.EventWorkspaceWrite, Workspace: &sessionstore.WorkspacePayload{Path: "a.txt", Bytes: 4}},
		{Type: sessionstore.EventGoalSet, Message: &sessionstore.MessagePayload{Content: "ship"}},
		{Type: sessionstore.EventTodoAdded, Todo: &sessionstore.TodoPayload{ID: "t1", Status: "pending", Text: "test"}},
		{Type: sessionstore.EventContextCompacting, CtxCompact: &sessionstore.ContextCompactPayload{CutoffSeq: 4, Reason: "threshold", Strategy: "summarize", TokensBefore: 900}},
		{Type: sessionstore.EventContextCompacted, CtxCompact: &sessionstore.ContextCompactPayload{CutoffSeq: 4, NewContextTokens: 300, TokensFreed: 600}},
		{Type: sessionstore.EventTokenUsage, Cost: &sessionstore.CostPayload{TokensIn: 1, TokensOut: 2, ReasoningTokens: 3, CacheReadTokens: 4, CacheWriteTokens: 5, ContextTokens: 6}},
		{Type: sessionstore.EventContextTokens, CtxTokens: &sessionstore.ContextTokensPayload{Total: 10, Window: 100, Limit: 90, Pressure: 0.1, WindowKnown: true, CompactAt: 80, Breakdown: &sessionstore.ContextBreakdown{Total: 10}}},
		{Type: sessionstore.EventSessionRenamed, Meta: &sessionstore.MetaPayload{Title: "t"}},
		{Type: sessionstore.EventBackgroundTask, Background: &sessionstore.BackgroundTaskPayload{TaskID: "k", State: "errored", Tool: "bash.run", Label: "l", Error: "e"}},
		{Type: sessionstore.EventTurnRetry, Retry: &sessionstore.RetryPayload{Attempt: 1, Max: 3, Message: "m", RetryInMs: 100, Code: "rate_limited"}},
		{Type: sessionstore.EventWidget, Widget: &sessionstore.WidgetPayload{ID: "w", Kind: "chart", State: map[string]any{"a": 1}}},
		{Type: sessionstore.EventPreview, Preview: &sessionstore.PreviewPayload{ID: "p", URL: "http://x", Status: "ready", Payload: map[string]any{"a": 1}}},
		{Type: sessionstore.EventMessageQueued, Queue: &sessionstore.QueuePayload{ID: "q", Message: "m", Position: 1, CorrelationID: "cm", Inject: true, AttachmentCount: 1}},
		{Type: sessionstore.EventMessageCancelled, Queue: &sessionstore.QueuePayload{ID: "q", CorrelationID: "cm"}},
		{Type: sessionstore.EventError, Error: &sessionstore.ErrorPayload{Code: "rate_limited", Message: "slow down"}},
	}
}

func TestV1EventContract_EveryEventAndFieldASenderCanSeeIsDocumented(t *testing.T) {
	documented := v1DocumentedEventFields(t)
	if len(documented) < 20 {
		t.Fatalf("found %d event rows in the reference: the table moved or changed form", len(documented))
	}
	seen := map[string]bool{}
	var missing []string
	for _, ev := range v1EveryFieldOfEveryEvent() {
		kind, data, ok := v1PublicEvent(ev)
		if !ok {
			t.Fatalf("%s produced no /v1 event: the fixture no longer fills it", ev.Type)
		}
		if !v1DecorateEventData(kind, data, "", false) {
			t.Fatalf("%s was withheld", kind)
		}
		seen[kind] = true
		fields, ok := documented[kind]
		if !ok {
			missing = append(missing, kind+" (the event itself)")
			continue
		}
		for k := range data {
			if !fields[k] {
				missing = append(missing, kind+"."+k)
			}
		}
	}
	for _, kind := range []string{"conversation", "error"} {
		if _, ok := documented[kind]; !ok {
			missing = append(missing, kind+" (the event itself)")
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("/v1 sends these without the reference in docs-site/docs/api/api-your-interface.md naming them; a client would have to guess. Document them, or do not send them:\n  %s", strings.Join(missing, "\n  "))
	}
	for kind := range documented {
		if kind != "conversation" && !seen[kind] {
			t.Errorf("the reference documents %s, which this fixture never produces: add it here; if /v1 no longer sends it, put it back, applications in production use it (CONTRIBUTING.md#never-break-v1)", kind)
		}
	}
}
