package runtime_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/context/meta"
	"github.com/tidert/tidert/harness/internal/runtime/context/wiring"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/dispatch"
	fsmod "github.com/tidert/tidert/runtime/pkg/harness/harnesstest/filesystem"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/servicebus"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

func realDispatchActions() []policy.AvailableAction {
	return []policy.AvailableAction{
		{Module: "filesystem", Action: "read",
			Spec: &tool.Spec{
				Name:        "filesystem.read",
				Description: "Read the contents of a file from disk",
				RiskLevel:   tool.RiskLow,
			}},
	}
}

type realDispatchActionsSource struct{}

func (realDispatchActionsSource) ForApp(string, string) []policy.AvailableAction {
	return realDispatchActions()
}

func realDispatchApp() *appmgr.RuntimeApp {
	return &appmgr.RuntimeApp{
		Meta: &appmgr.App{AppID: "rt3-app", Enabled: true},
		Definition: &schema.AppDefinition{
			App: schema.AppMeta{
				AppID: "rt3-app", Name: "RT3 Real Dispatch", Version: "1.0",
			},
			Agents: []schema.Agent{{
				ID:           "main",
				Role:         "assistant",
				Brain:        schema.Brain{Provider: "openai", Model: "gpt-4o-mini"},
				SystemPrompt: "Read whatever the user asks for.",
			}},
			Tools: &schema.ToolsBlock{
				Capabilities: &schema.CapabilitiesConfig{
					DefaultPolicy: schema.CapAuto,
					MaxRiskLevel:  schema.RiskLevel(tool.RiskHigh),
				},
			},
			Runtime: &schema.RuntimeBlock{
				ToolInjection: schema.ToolInjectionDirect,
			},
		},
	}
}

func buildRealBus(t *testing.T, workspace string) (
	*wiring.Builder, *meta.MetaDispatcher,
) {
	t.Helper()

	bus := servicebus.New()
	fs := fsmod.New()
	if err := fs.Init(context.Background(), map[string]any{
		"workspace": workspace,
	}); err != nil {
		t.Fatalf("filesystem init: %v", err)
	}
	if err := bus.Register(fs); err != nil {
		t.Fatalf("bus register: %v", err)
	}

	cb := wiring.New(realDispatchActionsSource{})
	disp := &meta.MetaDispatcher{
		IndexLookup: func(appID, agentID, userID string) *index.ToolIndex {
			return cb.IndexFor(appID, agentID, userID)
		},
		Inner: dispatch.NewBusAdapter(bus),
	}
	return cb, disp
}

func TestRT3_RealFilesystemRead(t *testing.T) {
	tmp := t.TempDir()
	content := "hello from the runtime — " + t.Name()
	target := filepath.Join(tmp, "hello.txt")
	if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	app := realDispatchApp()
	apps := &stubApps{app: app}
	sess := newProjectingSessions("sess-1")

	lc := &stubLLM{responses: []*llm.ChatResponse{

		{ToolCalls: []llm.ChatToolCall{{
			ID:        "call-1",
			Name:      "filesystem.read",
			Arguments: map[string]any{"path": "hello.txt"},
		}}},

		{Content: "Done."},
	}}

	cb, disp := buildRealBus(t, tmp)

	e := newEngine(t, apps, sess, lc)
	e.Context = cb
	e.Dispatcher = disp

	if _, err := e.Run(context.Background(), runtime.TurnInput{
		AppID: "rt3-app", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if lc.calls != 2 {
		t.Fatalf("LLM calls = %d, want 2 (tool round-trip)", lc.calls)
	}

	round2 := lc.allGots[1]
	var foundContent bool
	for _, m := range round2.Messages {
		if m.Role == "tool" && strings.Contains(m.Content, content) {
			foundContent = true
			break
		}
	}
	if !foundContent {
		t.Errorf("file content did not surface in round-2 messages")
		for i, m := range round2.Messages {
			t.Logf("msg[%d] role=%q content=%q", i, m.Role, m.Content)
		}
	}

	if got := sess.count(sessionstore.EventToolResult); got != 1 {
		t.Errorf("tool_result events = %d, want 1", got)
	}
}

func TestRT3_RealFilesystemRead_PathEscape(t *testing.T) {
	tmp := t.TempDir()

	app := realDispatchApp()
	apps := &stubApps{app: app}
	sess := newProjectingSessions("sess-1")

	lc := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{
			ID:        "call-1",
			Name:      "filesystem.read",
			Arguments: map[string]any{"path": "../../../../etc/passwd"},
		}}},
		{Content: "Couldn't read it."},
	}}

	cb, disp := buildRealBus(t, tmp)

	e := newEngine(t, apps, sess, lc)
	e.Context = cb
	e.Dispatcher = disp

	if _, err := e.Run(context.Background(), runtime.TurnInput{
		AppID: "rt3-app", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if lc.calls != 2 {
		t.Fatalf("LLM calls = %d, want 2", lc.calls)
	}

	round2 := lc.allGots[1]
	for _, m := range round2.Messages {
		if m.Role == "tool" {
			if strings.Contains(m.Content, "root:") {
				t.Errorf("path escape leaked /etc/passwd content : %q", m.Content)
			}
		}
	}
}

func TestRT3_RealFilesystemList(t *testing.T) {
	tmp := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := os.WriteFile(filepath.Join(tmp, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	app := realDispatchApp()

	universe := []policy.AvailableAction{
		{Module: "filesystem", Action: "read",
			Spec: &tool.Spec{Name: "filesystem.read", RiskLevel: tool.RiskLow}},
		{Module: "filesystem", Action: "glob",
			Spec: &tool.Spec{Name: "filesystem.glob", RiskLevel: tool.RiskLow}},
	}
	apps := &stubApps{app: app}
	sess := newProjectingSessions("sess-1")

	lc := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{
			ID:        "call-1",
			Name:      "filesystem.glob",
			Arguments: map[string]any{"pattern": "*"},
		}}},
		{Content: "Listed."},
	}}

	bus := servicebus.New()
	fs := fsmod.New()
	if err := fs.Init(context.Background(), map[string]any{"workspace": tmp}); err != nil {
		t.Fatal(err)
	}
	if err := bus.Register(fs); err != nil {
		t.Fatal(err)
	}

	cb := wiring.New(staticActionsSource{all: universe})
	disp := &meta.MetaDispatcher{
		IndexLookup: func(appID, agentID, userID string) *index.ToolIndex {
			return cb.IndexFor(appID, agentID, userID)
		},
		Inner: dispatch.NewBusAdapter(bus),
	}

	e := newEngine(t, apps, sess, lc)
	e.Context = cb
	e.Dispatcher = disp

	if _, err := e.Run(context.Background(), runtime.TurnInput{
		AppID: "rt3-app", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	round2 := lc.allGots[1]
	var sawList bool
	for _, m := range round2.Messages {
		if m.Role == "tool" {
			if strings.Contains(m.Content, "a.txt") &&
				strings.Contains(m.Content, "b.txt") &&
				strings.Contains(m.Content, "c.txt") {
				sawList = true
			}
		}
	}
	if !sawList {
		t.Errorf("glob result did not surface in round-2 messages")
		for i, m := range round2.Messages {
			t.Logf("msg[%d] role=%q content=%q", i, m.Role, m.Content)
		}
	}
}

func TestRT3_UnknownModule(t *testing.T) {
	tmp := t.TempDir()

	app := realDispatchApp()
	apps := &stubApps{app: app}
	sess := newProjectingSessions("sess-1")

	universe := []policy.AvailableAction{
		{Module: "nope", Action: "do",
			Spec: &tool.Spec{Name: "nope.do", RiskLevel: tool.RiskLow}},
	}

	lc := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{
			ID:        "call-1",
			Name:      "nope.do",
			Arguments: map[string]any{},
		}}},
		{Content: "Failed."},
	}}

	bus := servicebus.New()
	fs := fsmod.New()
	_ = fs.Init(context.Background(), map[string]any{"workspace": tmp})
	_ = bus.Register(fs)

	cb := wiring.New(staticActionsSource{all: universe})
	disp := &meta.MetaDispatcher{
		IndexLookup: func(appID, agentID, userID string) *index.ToolIndex {
			return cb.IndexFor(appID, agentID, userID)
		},
		Inner: dispatch.NewBusAdapter(bus),
	}

	e := newEngine(t, apps, sess, lc)
	e.Context = cb
	e.Dispatcher = disp

	if _, err := e.Run(context.Background(), runtime.TurnInput{
		AppID: "rt3-app", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if got := sess.count(sessionstore.EventToolResult); got != 1 {
		t.Errorf("tool_result events = %d, want 1", got)
	}
}

type staticActionsSource struct {
	all []policy.AvailableAction
}

func (s staticActionsSource) ForApp(string, string) []policy.AvailableAction { return s.all }

func buildContextOnly(universe []policy.AvailableAction) *wiring.Builder {
	return wiring.New(staticActionsSource{all: universe})
}

func buildMetaDispatcherWith(cb *wiring.Builder, inner runtime.ToolDispatcher) *meta.MetaDispatcher {
	return &meta.MetaDispatcher{
		IndexLookup: func(appID, agentID, userID string) *index.ToolIndex {
			return cb.IndexFor(appID, agentID, userID)
		},
		Inner: inner,
	}
}
