package runtime_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/approval"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

type approvalScenario struct {
	e        *runtime.Engine
	apps     *stubApps
	sess     *stubSessions
	lc       *stubLLM
	disp     *captureDispatcher
	registry *approval.Registry
}

func buildApprovalScenario(t *testing.T, approveActions []string,
	timeoutSeconds int) *approvalScenario {
	t.Helper()
	apps, _ := buildAppWithCaps(t, &schema.CapabilitiesConfig{
		MaxRiskLevel: schema.RiskLevel(tool.RiskHigh),
		Approve: []schema.CapabilityGrant{
			{Module: "shell", Tools: approveActions,
				Reason: "Shell commands need explicit approval before running."},
		},
		ApprovalTimeout: timeoutSeconds,
	})
	sess := &stubSessions{state: okState(t), appendSeq: 1}
	lc := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{
			{ID: "tc-1", Name: "shell.bash",
				Arguments: map[string]any{"command": "echo hello world"}},
		}},
		{Content: "Printed hello world successfully."},
	}}
	disp := &captureDispatcher{
		outcome: runtime.ToolOutcome{
			Status: "completed",
			Parts: []sessionstore.MessagePart{
				{Type: sessionstore.PartTypeText, Text: "hello world"},
			},
		},
	}
	registry := approval.NewRegistry()

	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = disp
	e.ApprovalRegistry = registry
	e.PolicyEvaluator = &runtime.DefaultPolicyEvaluator{
		Lookup: &staticLookup{m: map[string]*tool.Spec{
			"shell.bash": {Name: "bash", RiskLevel: tool.RiskHigh},
		}},
	}
	return &approvalScenario{
		e: e, apps: apps, sess: sess, lc: lc, disp: disp, registry: registry,
	}
}

func TestSG5_ApprovalRequest_PayloadMatchesDoc(t *testing.T) {
	s := buildApprovalScenario(t, []string{"bash"}, 60)

	done := make(chan error, 1)
	go func() {
		_, err := s.e.Run(context.Background(), runtime.TurnInput{
			AppID: "app-1", SessionID: "sess-1", UserID: "user-A",
		})
		done <- err
	}()

	var ev *sessionstore.Event
	deadline := time.Now().Add(time.Second)
	for ev == nil && time.Now().Before(deadline) {
		ev = s.sess.findAppend(sessionstore.EventApprovalRequest)
		if ev == nil {
			time.Sleep(2 * time.Millisecond)
		}
	}
	if ev == nil {
		t.Fatal("EventApprovalRequest not emitted within 1s")
	}

	p := ev.Approval
	if p == nil {
		t.Fatal("ApprovalPayload nil")
	}
	if p.ID == "" {
		t.Error("request_id (ID) empty")
	}
	if p.Kind != "tool_call" {
		t.Errorf("Kind = %q, want tool_call", p.Kind)
	}
	if p.Status != "pending" {
		t.Errorf("Status = %q, want pending", p.Status)
	}
	if p.AgentID != "primary" {
		t.Errorf("AgentID = %q, want primary", p.AgentID)
	}
	if p.ToolName != "shell.bash" {
		t.Errorf("ToolName = %q, want shell.bash", p.ToolName)
	}
	if p.ToolParams["command"] != "echo hello world" {
		t.Errorf("ToolParams.command = %v, want 'echo hello world'", p.ToolParams["command"])
	}
	if p.RiskLevel != "high" {
		t.Errorf("RiskLevel = %q, want high", p.RiskLevel)
	}
	if !strings.Contains(p.Reason, "Shell commands") {
		t.Errorf("Reason missing doc text : %q", p.Reason)
	}
	if ev.SessionID != "sess-1" {
		t.Errorf("Event.SessionID = %q, want sess-1", ev.SessionID)
	}
	if ev.UserID != "user-A" {
		t.Errorf("Event.UserID = %q, want user-A", ev.UserID)
	}

	s.registry.Resolve(p.ID, approval.Resolution{Result: approval.ResultDenied})
	<-done
}

func TestSG5_Approved_DispatcherRuns(t *testing.T) {
	s := buildApprovalScenario(t, []string{"bash"}, 60)

	done := make(chan error, 1)
	go func() {
		_, err := s.e.Run(context.Background(), runtime.TurnInput{
			AppID: "app-1", SessionID: "sess-1", UserID: "u",
		})
		done <- err
	}()

	requestID := waitForRequestID(t, s.sess, time.Second)
	if !s.registry.Resolve(requestID, approval.Resolution{
		Result: approval.ResultApproved,
		Reason: "user clicked approve",
	}) {
		t.Fatal("Resolve found no waiter")
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run didn't return after approve")
	}

	if s.disp.count != 1 {
		t.Fatalf("dispatcher count = %d, want 1 (approve should run dispatch)", s.disp.count)
	}
	tr := s.sess.findAppend(sessionstore.EventToolResult)
	if tr == nil || tr.Tool == nil {
		t.Fatal("no tool_result emitted")
	}
	if tr.Tool.Status != "completed" {
		t.Errorf("tool_result status = %q, want completed", tr.Tool.Status)
	}
}

func TestSG5_Denied_NoDispatcher_OutcomeErrored(t *testing.T) {
	s := buildApprovalScenario(t, []string{"bash"}, 60)

	done := make(chan error, 1)
	go func() {
		_, err := s.e.Run(context.Background(), runtime.TurnInput{
			AppID: "app-1", SessionID: "sess-1", UserID: "u",
		})
		done <- err
	}()

	requestID := waitForRequestID(t, s.sess, time.Second)
	s.registry.Resolve(requestID, approval.Resolution{
		Result: approval.ResultDenied,
		Reason: "too risky in this session",
	})

	<-done
	if s.disp.count != 0 {
		t.Fatalf("dispatcher count = %d, want 0 (deny must not dispatch)", s.disp.count)
	}
	tr := s.sess.findAppend(sessionstore.EventToolResult)
	if tr == nil || tr.Tool == nil {
		t.Fatal("no tool_result emitted")
	}
	if tr.Tool.Status != "errored" {
		t.Errorf("status = %q, want errored", tr.Tool.Status)
	}
	if tr.Tool.Metadata["approval"] != "declined" {
		t.Errorf("a declined action is the person's decision, not a tool failure: metadata = %v", tr.Tool.Metadata)
	}
	if !strings.Contains(tr.Tool.Error, "too risky") {
		t.Errorf("error should include reason : %q", tr.Tool.Error)
	}
}

func runUntilDone(t *testing.T, s *approvalScenario) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := s.e.Run(context.Background(), runtime.TurnInput{AppID: "app-1", SessionID: "sess-1", UserID: "u"})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the turn waits on a card the user has already moved past")
	}
}

// messageQueued records, in the conversation, a message no turn has read yet.
func messageQueued(t *testing.T, s *approvalScenario, q string) {
	t.Helper()
	st, err := s.sess.State("sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte("["+q+"]"), &st.Queue); err != nil {
		t.Fatal(err)
	}
}

func TestApproval_NoCardOpensWhenTheUserAlreadyWrote(t *testing.T) {
	s := buildApprovalScenario(t, []string{"bash"}, 60)
	s.apps.app.Definition.Tools.Capabilities.ApprovalOnMessage = "answer"
	messageQueued(t, s, `{"id":"q1","status":"queued","message":"forget it"}`)
	runUntilDone(t, s)

	if s.disp.count != 0 {
		t.Fatalf("a message approves nothing, but the tool ran %d times", s.disp.count)
	}
	if s.sess.findAppend(sessionstore.EventApprovalRequest) != nil {
		t.Error("a card opened that the user had already moved past")
	}
	tr := s.sess.findAppend(sessionstore.EventToolResult)
	if tr == nil || tr.Tool == nil || tr.Tool.Metadata["approval"] != "answered" || !strings.Contains(tr.Tool.Error, "not refused") {
		t.Fatalf("the agent is told the action was neither run nor refused: %+v", tr)
	}
}

func TestApproval_OnlyTheUsersOwnMessageAnswersACard(t *testing.T) {
	for name, c := range map[string]struct {
		on    bool
		entry string
	}{
		"another agent wrote": {true, `{"id":"q","status":"queued","author":{"handle":"helper"}}`},
		"a trigger wrote":     {true, `{"id":"q","status":"queued","speaker":"trigger"}`},
		"setting off":         {false, `{"id":"q","status":"queued"}`},
	} {
		t.Run(name, func(t *testing.T) {
			s := buildApprovalScenario(t, []string{"bash"}, 60)
			if c.on {
				s.apps.app.Definition.Tools.Capabilities.ApprovalOnMessage = "answer"
			}
			messageQueued(t, s, c.entry)
			go func() {
				if id := waitForRequestID(t, s.sess, 2*time.Second); id != "" {
					s.registry.Resolve(id, approval.Resolution{Result: approval.ResultApproved})
				}
			}()
			runUntilDone(t, s)
			if s.disp.count != 1 {
				t.Fatalf("the card opens and its approval runs the tool, ran %d times", s.disp.count)
			}
		})
	}
}

func TestSG5_Timeout_AutoDenied(t *testing.T) {

	t.Skip("timeout path covered by registry_test.go (30s clamp prevents fast in-engine test)")
}

func TestSG5_CtxCancel_OutcomeErrored(t *testing.T) {
	s := buildApprovalScenario(t, []string{"bash"}, 60)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := s.e.Run(ctx, runtime.TurnInput{
			AppID: "app-1", SessionID: "sess-1", UserID: "u",
		})
		done <- err
	}()

	waitForRequestID(t, s.sess, time.Second)
	cancel()

	<-done
	if s.disp.count != 0 {
		t.Fatalf("dispatcher count = %d, want 0", s.disp.count)
	}
	tr := s.sess.findAppend(sessionstore.EventToolResult)
	if tr == nil || tr.Tool.Status != "errored" {
		t.Fatalf("expected errored tool_result, got %+v", tr)
	}
	if !strings.Contains(tr.Tool.Error, "cancel") {
		t.Errorf("error should mention cancel : %q", tr.Tool.Error)
	}
}

func TestSG5_NoRegistry_FallbackErrored(t *testing.T) {
	s := buildApprovalScenario(t, []string{"bash"}, 60)
	s.e.ApprovalRegistry = nil

	if _, err := s.e.Run(context.Background(), runtime.TurnInput{
		AppID: "app-1", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if s.disp.count != 0 {
		t.Fatalf("dispatcher count = %d, want 0", s.disp.count)
	}
	tr := s.sess.findAppend(sessionstore.EventToolResult)
	if tr == nil || tr.Tool.Status != "errored" {
		t.Fatalf("expected errored, got %+v", tr)
	}
	if !strings.Contains(tr.Tool.Error, "approval registry") {
		t.Errorf("error should mention registry : %q", tr.Tool.Error)
	}
}

func TestSG5_ConcurrentApprovals_IndependentResolutions(t *testing.T) {
	apps, _ := buildAppWithCaps(t, &schema.CapabilitiesConfig{
		MaxRiskLevel: schema.RiskLevel(tool.RiskHigh),
		Approve: []schema.CapabilityGrant{
			{Module: "shell", Tools: []string{"bash"}, Reason: "shell"},
		},
		ApprovalTimeout: 60,
	})
	sess := &stubSessions{state: okState(t), appendSeq: 1}
	lc := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{
			{ID: "tc-1", Name: "shell.bash", Arguments: map[string]any{"command": "ls"}},
			{ID: "tc-2", Name: "shell.bash", Arguments: map[string]any{"command": "rm -rf /"}},
		}},
		{Content: "done"},
	}}
	disp := &captureDispatcher{
		outcome: runtime.ToolOutcome{Status: "completed"},
	}
	registry := approval.NewRegistry()
	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = disp
	e.ApprovalRegistry = registry
	e.PolicyEvaluator = &runtime.DefaultPolicyEvaluator{
		Lookup: &staticLookup{m: map[string]*tool.Spec{
			"shell.bash": {Name: "bash", RiskLevel: tool.RiskHigh},
		}},
	}

	done := make(chan error, 1)
	go func() {
		_, err := e.Run(context.Background(), runtime.TurnInput{
			AppID: "app-1", SessionID: "sess-1", UserID: "u",
		})
		done <- err
	}()

	deadline := time.Now().Add(2 * time.Second)
	for registry.Pending() < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if registry.Pending() != 2 {
		t.Fatalf("Pending = %d, want 2", registry.Pending())
	}

	var requestIDs []string
	for _, ev := range sess.collectAppend(sessionstore.EventApprovalRequest) {
		if ev.Approval != nil {
			requestIDs = append(requestIDs, ev.Approval.ID)
		}
	}
	if len(requestIDs) != 2 {
		t.Fatalf("collected %d request_ids, want 2", len(requestIDs))
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		registry.Resolve(requestIDs[0], approval.Resolution{Result: approval.ResultApproved})
	}()
	go func() {
		defer wg.Done()
		registry.Resolve(requestIDs[1], approval.Resolution{
			Result: approval.ResultDenied, Reason: "dangerous"})
	}()
	wg.Wait()

	<-done
	if s := disp.count; s != 1 {
		t.Fatalf("dispatcher count = %d, want 1 (1 approve, 1 deny)", s)
	}

	var completed, errored int
	for _, ev := range sess.appendEvents {
		if ev.Type == sessionstore.EventToolResult && ev.Tool != nil {
			switch ev.Tool.Status {
			case "completed":
				completed++
			case "errored":
				errored++
			}
		}
	}
	if completed != 1 || errored != 1 {
		t.Errorf("tool_results : completed=%d errored=%d, want 1/1", completed, errored)
	}
}

func waitForRequestID(t *testing.T, sess *stubSessions, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ev := sess.findAppend(sessionstore.EventApprovalRequest)
		if ev != nil && ev.Approval != nil && ev.Approval.ID != "" {
			return ev.Approval.ID
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("no EventApprovalRequest within %v", timeout)
	return ""
}

func TestSG5_Denied_TellsTheModelThePersonDeclined(t *testing.T) {
	for _, reason := range []string{"", "wrong rate"} {
		s := buildApprovalScenario(t, []string{"bash"}, 60)
		done := make(chan error, 1)
		go func() {
			_, err := s.e.Run(context.Background(), runtime.TurnInput{AppID: "app-1", SessionID: "sess-1", UserID: "u"})
			done <- err
		}()
		requestID := waitForRequestID(t, s.sess, time.Second)
		s.registry.Resolve(requestID, approval.Resolution{Result: approval.ResultDenied, Reason: reason})
		<-done
		tr := s.sess.findAppend(sessionstore.EventToolResult)
		if tr == nil || tr.Tool == nil {
			t.Fatal("no tool_result emitted")
		}
		for _, want := range []string{"declined", "was not run", "Do not retry", "another way"} {
			if !strings.Contains(tr.Tool.Error, want) {
				t.Errorf("reason %q: error %q lacks %q", reason, tr.Tool.Error, want)
			}
		}
		if reason != "" && !strings.Contains(tr.Tool.Error, reason) {
			t.Errorf("error %q lacks the person's reason", tr.Tool.Error)
		}
	}
}

// Production 14/12: the model asked for five tasks and a skill in one response; the skill waited for approval and the
// person sent another message instead. The five tasks had been created, but their results were only to be written
// with the skill's, so the session never had them. A call that has finished is written as soon as another call of its
// batch waits for a person, and written once.
func TestSG5_AFinishedCallIsWrittenWhileAnotherWaitsForApproval(t *testing.T) {
	s := buildApprovalScenario(t, []string{"bash"}, 60)
	s.lc.responses[0] = &llm.ChatResponse{ToolCalls: []llm.ChatToolCall{
		{ID: "tc-task", Name: "shell.pwd", Arguments: map[string]any{}},
		{ID: "tc-skill", Name: "shell.bash", Arguments: map[string]any{"command": "echo hello world"}},
	}}

	done := make(chan error, 1)
	go func() {
		_, err := s.e.Run(context.Background(), runtime.TurnInput{AppID: "app-1", SessionID: "sess-1", UserID: "u"})
		done <- err
	}()
	requestID := waitForRequestID(t, s.sess, time.Second)

	var written []sessionstore.Event
	deadline := time.Now().Add(time.Second)
	for len(written) == 0 && time.Now().Before(deadline) {
		written = s.sess.collectAppend(sessionstore.EventToolResult)
		time.Sleep(2 * time.Millisecond)
	}
	if len(written) != 1 || written[0].Tool == nil || written[0].Tool.CallID != "tc-task" {
		t.Fatalf("while the approval waits, the finished call's result must already be in the session: %+v", written)
	}

	s.registry.Resolve(requestID, approval.Resolution{Result: approval.ResultApproved})
	<-done
	byCall := map[string]int{}
	for _, ev := range s.sess.collectAppend(sessionstore.EventToolResult) {
		byCall[ev.Tool.CallID]++
	}
	if byCall["tc-task"] != 1 || byCall["tc-skill"] != 1 {
		t.Fatalf("each call has exactly one result: %v", byCall)
	}
}
