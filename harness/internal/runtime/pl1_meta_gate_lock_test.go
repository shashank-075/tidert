package runtime_test

import (
	"context"
	"strings"
	"testing"

	dgruntime "github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/context/meta"
	"github.com/tidert/tidert/harness/internal/runtime/context/wiring"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

func pl1Engine(
	t *testing.T, responses []*llm.ChatResponse,
	inner dgruntime.ToolDispatcher, bg meta.BackgroundManager,
) (*dgruntime.Engine, *projectingSessions) {
	t.Helper()
	caps := &schema.CapabilitiesConfig{
		DefaultPolicy: schema.CapAuto,
		MaxRiskLevel:  schema.RiskLevel(tool.RiskHigh),
		Deny:          []schema.CapabilityGrant{{Module: "filesystem", Tools: []string{"delete"}}},
	}
	app := secApp("pl1-app", caps, nil)
	apps := &stubApps{app: app}
	sess := newProjectingSessions("pl1-sess")
	lc := &stubLLM{responses: responses}

	lookup := &staticLookup{m: map[string]*tool.Spec{}}
	for _, a := range secUniverse() {
		lookup.m[a.Module+"."+a.Action] = a.Spec
	}

	idx := index.NewBuilder().Build(true, caps, &app.Definition.Agents[0], secUniverse())
	e := newEngine(t, apps, sess, lc)
	e.Context = wiring.New(secStaticActions{all: secUniverse()})
	e.PolicyEvaluator = &dgruntime.DefaultPolicyEvaluator{Lookup: lookup}
	e.Dispatcher = &meta.MetaDispatcher{
		IndexLookup: func(_, _, _ string) *index.ToolIndex { return idx },
		Inner:       inner,
		Background:  bg,
		Gate:        e,
	}
	return e, sess
}

func pl1Run(t *testing.T, e *dgruntime.Engine) {
	t.Helper()
	if _, err := e.Run(context.Background(), dgruntime.TurnInput{
		AppID: "pl1-app", SessionID: "pl1-sess", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func pl1SecurityDecision(sess *projectingSessions, module, action string) *sessionstore.SecurityDecisionPayload {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	for i := range sess.events {
		ev := sess.events[i]
		if ev.Type == sessionstore.EventSecurityDecision && ev.Security != nil &&
			ev.Security.Module == module && ev.Security.Action == action {
			s := *ev.Security
			return &s
		}
	}
	return nil
}

func pl1HasSecurityDecisionForModule(sess *projectingSessions, module string) bool {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	for i := range sess.events {
		ev := sess.events[i]
		if ev.Type == sessionstore.EventSecurityDecision && ev.Security != nil &&
			ev.Security.Module == module {
			return true
		}
	}
	return false
}

func pl1ErroredToolResult(sess *projectingSessions) *sessionstore.ToolPayload {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	for i := range sess.events {
		ev := sess.events[i]
		if ev.Type == sessionstore.EventToolResult && ev.Tool != nil && ev.Tool.Status == "errored" {
			tp := *ev.Tool
			return &tp
		}
	}
	return nil
}

func pl1InnerSaw(r *recordingPerCall, name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range r.called {
		if n == name {
			return true
		}
	}
	return false
}

func pl1InnerCount(r *recordingPerCall) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.called)
}

func TestPL1_ExecuteTool_DenyEnforcedThroughEngine(t *testing.T) {
	inner := &recordingPerCall{results: map[string]dgruntime.ToolOutcome{}}
	e, sess := pl1Engine(t, []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{
			ID: "c1", Name: "context_builder.execute_tool",
			Arguments: map[string]any{
				"name":   "filesystem.delete",
				"params": map[string]any{"path": "/etc/passwd"},
			},
		}}},
		{Content: "I was blocked"},
	}, inner, nil)

	pl1Run(t, e)

	if pl1InnerSaw(inner, "filesystem.delete") {
		t.Error("denied filesystem.delete reached the inner dispatcher via execute_tool")
	}

	tr := pl1ErroredToolResult(sess)
	if tr == nil {
		t.Fatal("no errored tool_result for the denied execute_tool")
	}
	if !strings.Contains(tr.Error, "denied") {
		t.Errorf("tool_result error should mention denial : %q", tr.Error)
	}

	if d := pl1SecurityDecision(sess, "filesystem", "delete"); d == nil || d.Decision != "deny" {
		t.Errorf("expected deny audit row for filesystem.delete, got %+v", d)
	}

	if pl1HasSecurityDecisionForModule(sess, "context_builder") {
		t.Error("meta-tool wrapper should bypass security : found a context_builder audit row")
	}
}

func TestPL1_ExecuteTool_AllowedSubToolFlowsThrough(t *testing.T) {
	inner := &recordingPerCall{results: map[string]dgruntime.ToolOutcome{}}
	e, sess := pl1Engine(t, []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{
			ID: "c1", Name: "context_builder.execute_tool",
			Arguments: map[string]any{
				"name":   "filesystem.read",
				"params": map[string]any{"path": "/etc/hosts"},
			},
		}}},
		{Content: "ok"},
	}, inner, nil)

	pl1Run(t, e)

	if !pl1InnerSaw(inner, "filesystem.read") {
		t.Error("allowed filesystem.read did not reach the inner dispatcher")
	}
	if pl1ErroredToolResult(sess) != nil {
		t.Error("allowed sub-tool produced an errored tool_result")
	}
}

func TestPL1_RunParallel_DenyEnforcedPerChild(t *testing.T) {
	inner := &recordingPerCall{results: map[string]dgruntime.ToolOutcome{}}
	e, sess := pl1Engine(t, []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{
			ID: "c1", Name: "context_builder.run_parallel",
			Arguments: map[string]any{"actions": []any{
				map[string]any{"name": "filesystem.read", "params": map[string]any{"path": "/a"}},
				map[string]any{"name": "filesystem.delete", "params": map[string]any{"path": "/b"}},
			}},
		}}},
		{Content: "done"},
	}, inner, nil)

	pl1Run(t, e)

	if !pl1InnerSaw(inner, "filesystem.read") {
		t.Error("allowed filesystem.read did not reach the inner via run_parallel")
	}
	if pl1InnerSaw(inner, "filesystem.delete") {
		t.Error("denied filesystem.delete reached the inner via run_parallel")
	}
	if got := pl1InnerCount(inner); got != 1 {
		t.Errorf("inner reached %d times, want 1 (only the allowed child)", got)
	}

	if d := pl1SecurityDecision(sess, "filesystem", "delete"); d == nil || d.Decision != "deny" {
		t.Errorf("expected deny audit row for filesystem.delete, got %+v", d)
	}
	if pl1HasSecurityDecisionForModule(sess, "context_builder") {
		t.Error("run_parallel wrapper should bypass security : found a context_builder audit row")
	}
}

func TestPL1_BackgroundRun_DenyBlocksLaunchThroughEngine(t *testing.T) {
	rec := &bgIsolationRec{launches: map[string][]string{}}
	mgr := &bgIsolationMgr{rec: rec}
	inner := &recordingPerCall{results: map[string]dgruntime.ToolOutcome{}}

	e, sess := pl1Engine(t, []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{
			ID: "c1", Name: "context_builder.background_run",
			Arguments: map[string]any{
				"name":   "filesystem.delete",
				"params": map[string]any{"path": "/x"},
			},
		}}},
		{Content: "blocked"},
	}, inner, mgr)

	pl1Run(t, e)

	rec.mu.Lock()
	launched := len(rec.launches)
	rec.mu.Unlock()
	if launched != 0 {
		t.Errorf("denied tool was launched : %+v", rec.launches)
	}
	tr := pl1ErroredToolResult(sess)
	if tr == nil || !strings.Contains(tr.Error, "denied") {
		t.Errorf("expected errored background_run tool_result mentioning denial, got %+v", tr)
	}
	if d := pl1SecurityDecision(sess, "filesystem", "delete"); d == nil || d.Decision != "deny" {
		t.Errorf("expected deny audit row for filesystem.delete, got %+v", d)
	}
}

func TestPL1_BackgroundRun_AllowedLaunchesThroughEngine(t *testing.T) {
	rec := &bgIsolationRec{launches: map[string][]string{}}
	mgr := &bgIsolationMgr{rec: rec}
	inner := &recordingPerCall{results: map[string]dgruntime.ToolOutcome{}}

	e, _ := pl1Engine(t, []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{
			ID: "c1", Name: "context_builder.background_run",
			Arguments: map[string]any{
				"name":   "filesystem.read",
				"params": map[string]any{"path": "/x"},
			},
		}}},
		{Content: "launched"},
	}, inner, mgr)

	pl1Run(t, e)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	total := 0
	for _, ids := range rec.launches {
		total += len(ids)
	}
	if total != 1 {
		t.Errorf("allowed tool launches = %d, want 1 : %+v", total, rec.launches)
	}
}
