package wiring_test

import (
	"context"
	"strings"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/embeddings"
	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/context/prompt"
	"github.com/tidert/tidert/harness/internal/runtime/context/wiring"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

type staticActions struct {
	byApp map[string][]policy.AvailableAction
}

func (s *staticActions) ForApp(appID, userID string) []policy.AvailableAction {
	if s == nil {
		return nil
	}
	return s.byApp[appID]
}

func approvalBotApp() *appmgr.RuntimeApp {
	return &appmgr.RuntimeApp{
		Meta: &appmgr.App{AppID: "approval-bot", Enabled: true},
		Definition: &schema.AppDefinition{
			App: schema.AppMeta{
				AppID: "approval-bot", Name: "Approval Bot", Version: "1.0",
			},
			Agents: []schema.Agent{{
				ID:           "main",
				Role:         "assistant",
				Brain:        schema.Brain{Provider: "openai", Model: "gpt-4o-mini"},
				SystemPrompt: "Be concise and helpful.",
			}},
			Tools: &schema.ToolsBlock{
				Capabilities: &schema.CapabilitiesConfig{
					DefaultPolicy: schema.CapAuto,
					MaxRiskLevel:  schema.RiskLevel(tool.RiskHigh),
				},
			},
		},
	}
}

func sampleUniverse() []policy.AvailableAction {
	return []policy.AvailableAction{
		{Module: "filesystem", Action: "read",
			Spec: &tool.Spec{
				Name:        "filesystem.read",
				Description: "Read a file from disk",
				RiskLevel:   tool.RiskLow,
			}},
		{Module: "shell", Action: "bash",
			Spec: &tool.Spec{
				Name:        "shell.bash",
				Description: "Execute a Bash command",
				RiskLevel:   tool.RiskLow,
			}},
	}
}

func TestBuildFor_ReturnsToolsAndSystemPrompt(t *testing.T) {
	actions := &staticActions{byApp: map[string][]policy.AvailableAction{
		"approval-bot": sampleUniverse(),
	}}
	b := wiring.New(actions)
	app := approvalBotApp()
	agent := &app.Definition.Agents[0]

	res, err := b.BuildFor(context.Background(), runtime.ContextRequest{
		App:        app,
		Agent:      agent,
		AppName:    "Approval Bot",
		AppVersion: "1.0",
	})
	if err != nil {
		t.Fatalf("BuildFor: %v", err)
	}
	if len(res.Tools) == 0 {
		t.Error("Tools empty (should have at least the 10 builtins)")
	}
	if res.SystemPrompt == "" {
		t.Error("SystemPrompt empty")
	}
}

func TestBuildFor_UserPromptIsLast(t *testing.T) {
	actions := &staticActions{byApp: map[string][]policy.AvailableAction{
		"approval-bot": sampleUniverse(),
	}}
	b := wiring.New(actions)
	app := approvalBotApp()
	app.Definition.Agents[0].SystemPrompt = "MARKER_USER_PROMPT_END"

	res, _ := b.BuildFor(context.Background(), runtime.ContextRequest{
		App: app, Agent: &app.Definition.Agents[0],
	})
	if !strings.HasSuffix(res.SystemPrompt, "MARKER_USER_PROMPT_END") {
		tail := res.SystemPrompt
		if len(tail) > 60 {
			tail = tail[len(tail)-60:]
		}
		t.Errorf("user prompt not last : ...%q", tail)
	}
}

func TestBuildFor_IncludesIdentitySection(t *testing.T) {
	b := wiring.New(&staticActions{})
	app := approvalBotApp()
	res, _ := b.BuildFor(context.Background(), runtime.ContextRequest{
		App: app, Agent: &app.Definition.Agents[0],
		AppName: "Approval Bot",
	})
	if !strings.Contains(res.SystemPrompt, `You are agent "main"`) {
		t.Errorf("identity section missing : %q", res.SystemPrompt)
	}
	if !strings.Contains(res.SystemPrompt, "Approval Bot") {
		t.Errorf("app name missing in identity : %q", res.SystemPrompt)
	}
}

func TestBuildFor_NoTools_NoBuiltins(t *testing.T) {
	actions := &staticActions{byApp: map[string][]policy.AvailableAction{}}
	b := wiring.New(actions)
	app := approvalBotApp()
	res, _ := b.BuildFor(context.Background(), runtime.ContextRequest{
		App: app, Agent: &app.Definition.Agents[0],
	})
	names := make(map[string]bool, len(res.Tools))
	for _, t := range res.Tools {
		names[t.Name] = true
	}
	for _, gone := range []string{
		"context_builder__search_tools", "context_builder__get_tool",
		"context_builder__execute_tool", "context_builder__list_categories",
		"context_builder__browse_category", "context_builder__run_parallel",
		"context_builder__background_run", "context_builder__call_app",
		"context_builder__ask_user", "context_builder__use_skill",
	} {
		if names[gone] {
			t.Errorf("pure-chat agent (no tools) must NOT be offered %s — context pollution", gone)
		}
	}
}

func TestBuildFor_OptionalPrimitivesGatedByFlags(t *testing.T) {
	app := approvalBotApp()
	mk := func(in runtime.ContextRequest) map[string]bool {
		in.App, in.Agent = app, &app.Definition.Agents[0]
		res, _ := wiring.New(&staticActions{byApp: map[string][]policy.AvailableAction{}}).
			BuildFor(context.Background(), in)
		names := map[string]bool{}
		for _, ts := range res.Tools {
			names[ts.Name] = true
		}
		return names
	}

	on := mk(runtime.ContextRequest{CallAppEnabled: true, AskUserEnabled: true, UseSkillEnabled: true})
	for _, want := range []string{"context_builder__call_app", "context_builder__ask_user", "context_builder__use_skill"} {
		if !on[want] {
			t.Errorf("flag set but %s not offered", want)
		}
	}
	off := mk(runtime.ContextRequest{})
	for _, gone := range []string{"context_builder__call_app", "context_builder__ask_user", "context_builder__use_skill"} {
		if off[gone] {
			t.Errorf("flag unset but %s still offered", gone)
		}
	}
}

func TestBuildFor_HonoursDeny(t *testing.T) {
	actions := &staticActions{byApp: map[string][]policy.AvailableAction{
		"approval-bot": sampleUniverse(),
	}}
	app := approvalBotApp()
	app.Definition.Tools.Capabilities.Deny = []schema.CapabilityGrant{
		{Module: "shell", Tools: []string{"bash"}},
	}
	b := wiring.New(actions)
	res, _ := b.BuildFor(context.Background(), runtime.ContextRequest{
		App: app, Agent: &app.Definition.Agents[0],
	})
	for _, ts := range res.Tools {
		if ts.Name == "shell.bash" || ts.Name == "shell__bash" {
			t.Errorf("shell.bash visible despite deny : %+v", ts)
		}
	}
}

func TestBuildFor_RuntimeOverride_Discovery(t *testing.T) {
	actions := &staticActions{byApp: map[string][]policy.AvailableAction{
		"approval-bot": sampleUniverse(),
	}}
	app := approvalBotApp()
	app.Definition.Runtime = &schema.RuntimeBlock{
		ToolInjection: schema.ToolInjectionDiscovery,
	}
	b := wiring.New(actions)
	res, _ := b.BuildFor(context.Background(), runtime.ContextRequest{
		App: app, Agent: &app.Definition.Agents[0],
	})
	if res.Mode != "discovery" {
		t.Errorf("Mode = %s, want discovery (override)", res.Mode)
	}
	domainTools := 0
	for _, t := range res.Tools {
		if !strings.HasPrefix(t.Name, "context_builder__") && t.Name != "knowledge__search" {
			domainTools++
		}
	}
	if domainTools != 0 {
		t.Errorf("discovery mode emitted %d domain tools, want 0", domainTools)
	}
}

func TestBuildFor_Cached(t *testing.T) {
	calls := 0
	actions := &staticActions{byApp: map[string][]policy.AvailableAction{
		"approval-bot": sampleUniverse(),
	}}
	app := approvalBotApp()
	b := wiring.New(&countingActions{inner: actions, count: &calls})
	var first *index.ToolIndex
	for i := 0; i < 3; i++ {
		_, err := b.BuildFor(context.Background(), runtime.ContextRequest{
			App: app, Agent: &app.Definition.Agents[0],
		})
		if err != nil {
			t.Fatal(err)
		}
		idx := b.IndexFor("approval-bot", "main", "")
		if first == nil {
			first = idx
		}
		if idx == nil || idx != first {
			t.Fatalf("turn %d built a new index: the artifacts must be cached", i+1)
		}
	}
	// The toolset is read on every turn (it is the user's, from memory caches) to pick the cache entry.
	if calls < 3 {
		t.Errorf("AvailableActions.ForApp called %d times, want once per turn", calls)
	}
}

type countingActions struct {
	inner *staticActions
	count *int
}

func (c *countingActions) ForApp(id, userID string) []policy.AvailableAction {
	*c.count++
	return c.inner.ForApp(id, userID)
}

func TestBuildFor_Invalidate(t *testing.T) {
	calls := 0
	app := approvalBotApp()
	b := wiring.New(&countingActions{
		inner: &staticActions{byApp: map[string][]policy.AvailableAction{
			"approval-bot": sampleUniverse(),
		}},
		count: &calls,
	})
	_, _ = b.BuildFor(context.Background(), runtime.ContextRequest{
		App: app, Agent: &app.Definition.Agents[0],
	})
	before := b.IndexFor("approval-bot", "main", "")
	b.Invalidate("approval-bot", "", "")
	_, _ = b.BuildFor(context.Background(), runtime.ContextRequest{
		App: app, Agent: &app.Definition.Agents[0],
	})
	after := b.IndexFor("approval-bot", "main", "")
	if before == nil || after == nil || before == after {
		t.Errorf("invalidate didn't drop the cache: the index was not rebuilt")
	}
	_ = calls
}

func TestBuildFor_WithEmbeddings_NoPanic(t *testing.T) {
	actions := &staticActions{byApp: map[string][]policy.AvailableAction{
		"approval-bot": sampleUniverse(),
	}}
	b := wiring.New(actions).WithEmbeddings(embeddings.MockClient{})
	app := approvalBotApp()
	_, err := b.BuildFor(context.Background(), runtime.ContextRequest{
		App: app, Agent: &app.Definition.Agents[0],
	})
	if err != nil {
		t.Fatalf("BuildFor with embeddings: %v", err)
	}
}

func TestBuildFor_MemoryReRenderedPerTurn(t *testing.T) {
	calls := 0
	app := approvalBotApp()
	b := wiring.New(&countingActions{
		inner: &staticActions{byApp: map[string][]policy.AvailableAction{
			"approval-bot": sampleUniverse(),
		}},
		count: &calls,
	})

	turn := func(goal string) string {
		res, err := b.BuildFor(context.Background(), runtime.ContextRequest{
			App: app, Agent: &app.Definition.Agents[0],
			MemoryEnabled: true,
			Memory:        &prompt.WorkingMemoryView{Goal: goal},
		})
		if err != nil {
			t.Fatalf("BuildFor: %v", err)
		}
		return res.SystemPrompt
	}

	const alpha, beta = "ALPHA_SESSION_GOAL", "BETA_SESSION_GOAL"
	p1 := turn(alpha)
	p2 := turn(beta)

	if !strings.Contains(p1, alpha) {
		t.Errorf("turn 1 prompt missing its own goal %q", alpha)
	}
	if !strings.Contains(p2, beta) {
		t.Errorf("turn 2 prompt missing its own goal %q", beta)
	}
	if strings.Contains(p1, beta) {
		t.Errorf("turn 1 leaked turn 2's goal %q", beta)
	}
	if strings.Contains(p2, alpha) {
		t.Errorf("turn 2 served stale/leaked goal %q (frozen-memory bug)", alpha)
	}
	if p1 == p2 {
		t.Error("identical prompts across turns with different memory — memory is frozen")
	}
	_ = calls
	if idx := b.IndexFor("approval-bot", "main", ""); idx == nil {
		t.Error("IndexFor returned nil after BuildFor — cached index lost")
	}
}

func TestBuildFor_NilApp_GracefulEmpty(t *testing.T) {
	b := wiring.New(nil)
	res, err := b.BuildFor(context.Background(), runtime.ContextRequest{})
	if err != nil {
		t.Fatalf("BuildFor nil: %v", err)
	}
	if len(res.Tools) != 0 {
		t.Errorf("nil App (no tools) → got %d tools, want 0 (no pollution)", len(res.Tools))
	}
}

// perUserActions gives each user the tools listed for them, as an MCP server that answers per user does.
type perUserActions map[string][]policy.AvailableAction

func (p perUserActions) ForApp(_, userID string) []policy.AvailableAction { return p[userID] }

// Two users of one app whose servers give them different tools each get an index of their own tools only: search,
// get_tool and execute_tool read IndexFor with the user, so one never reaches the other's tools. Users with the same
// tools share one index.
func TestBuildFor_IndexIsIsolatedPerUserToolset(t *testing.T) {
	base := sampleUniverse()
	admin := append(append([]policy.AvailableAction{}, base...), policy.AvailableAction{
		Module: base[0].Module, Action: "delete_everything",
		Spec: &tool.Spec{Name: base[0].Module + ".delete_everything", Description: "Delete every record", RiskLevel: tool.RiskLow},
	})
	b := wiring.New(perUserActions{"admin": admin, "member": base, "member2": base})
	app := approvalBotApp()
	for _, u := range []string{"admin", "member", "member2"} {
		if _, err := b.BuildFor(context.Background(), runtime.ContextRequest{App: app, Agent: &app.Definition.Agents[0], UserID: u}); err != nil {
			t.Fatal(err)
		}
	}
	has := func(idx *index.ToolIndex, action string) bool {
		for _, t := range idx.Tools {
			if t.Action == action {
				return true
			}
		}
		return false
	}
	ai, mi, m2 := b.IndexFor("approval-bot", "main", "admin"), b.IndexFor("approval-bot", "main", "member"), b.IndexFor("approval-bot", "main", "member2")
	if ai == nil || mi == nil || m2 == nil {
		t.Fatal("every user must have an index after their turn")
	}
	if !has(ai, "delete_everything") {
		t.Fatal("the admin's index must hold the admin's tool")
	}
	if has(mi, "delete_everything") || has(m2, "delete_everything") {
		t.Fatal("a member's index holds a tool only the admin may reach")
	}
	for _, r := range mi.Search("delete_everything", 20) {
		if r.Tool.Action == "delete_everything" {
			t.Fatal("a member's search found the admin's tool")
		}
	}
	if mi != m2 {
		t.Error("two users with the same tools must share one index")
	}
	if b.IndexFor("approval-bot", "main", "stranger") != nil {
		t.Error("a user whose toolset was never built must get no index, never another user's")
	}
}
