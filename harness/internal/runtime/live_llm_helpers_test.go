//go:build live

package runtime_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	dgruntime "github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/context/meta"
	"github.com/tidert/tidert/harness/internal/runtime/context/wiring"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/dispatch"
	fsmod "github.com/tidert/tidert/runtime/pkg/harness/harnesstest/filesystem"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/servicebus"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/worker"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/subagent"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

func liveProvider(t *testing.T) (provider, model, jwt, gatewayURL string) {
	t.Helper()
	if os.Getenv("TIDE_LIVE_LLM") != "1" {
		t.Skip("TIDE_LIVE_LLM not set — skipping live LLM tests")
	}
	provider = os.Getenv("TIDE_LIVE_LLM_PROVIDER")
	if provider == "" {
		provider = "openai"
	}
	model = os.Getenv("TIDE_LIVE_LLM_MODEL")
	if model == "" {

		model = "copilot-gpt-4o-mini"
	}
	gatewayURL = os.Getenv("TIDE_LLM_GATEWAY_URL")
	if gatewayURL == "" {
		gatewayURL = "http://127.0.0.1:8002/v1"
	}
	jwt = os.Getenv("TIDE_DEV_JWT")
	if jwt == "" {
		jwt = readCredentialsJWT()
	}
	if jwt == "" {
		t.Skip("no TIDE_DEV_JWT in env AND no ~/.tide/credentials.json — skipping")
	}
	return
}

func readCredentialsJWT() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	path := filepath.Join(home, ".tide", "credentials.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}

	const key = `"access_token"`
	idx := strings.Index(string(data), key)
	if idx == -1 {
		return ""
	}
	rest := string(data[idx+len(key):])
	startQuote := strings.Index(rest, `"`)
	if startQuote == -1 {
		return ""
	}
	rest = rest[startQuote+1:]
	endQuote := strings.Index(rest, `"`)
	if endQuote == -1 {
		return ""
	}
	return rest[:endQuote]
}

var (
	liveWorkerOnce sync.Once
	liveWorkerExe  string
	liveWorkerErr  error
)

func buildLiveLLMWorker(t *testing.T) string {
	t.Helper()
	liveWorkerOnce.Do(func() {
		dir, err := os.MkdirTemp("", "tide-worker-llm-live-*")
		if err != nil {
			liveWorkerErr = err
			return
		}
		exe := filepath.Join(dir, "worker-llm")
		if goruntime.GOOS == "windows" {
			exe += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", exe,
			"github.com/tidert/tidert/runtime/cmd/tide-worker-llm")
		cmd.Stdout = io.Discard
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			liveWorkerErr = err
			return
		}
		liveWorkerExe = exe
	})
	if liveWorkerErr != nil {
		t.Fatalf("build worker-llm: %v", liveWorkerErr)
	}
	return liveWorkerExe
}

func liveLLMClient(t *testing.T) *llm.Client {
	t.Helper()
	_, _, _, gatewayURL := liveProvider(t)
	exe := buildLiveLLMWorker(t)

	mgr := worker.NewManager(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := mgr.Start(); err != nil {
		t.Fatalf("worker.Manager.Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = mgr.Stop(ctx)
	})

	env := map[string]string{}
	if gatewayURL != "" {
		env["TIDE_LLM_GATEWAY_URL"] = gatewayURL
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := mgr.Spawn(ctx, worker.Spec{
		Kind:         "llm",
		Binary:       exe,
		Count:        1,
		Env:          env,
		StartTimeout: 20 * time.Second,
	}); err != nil {
		t.Fatalf("worker spawn: %v", err)
	}

	client, err := llm.NewClient(llm.ClientConfig{
		Manager: mgr,
		Kind:    "llm",
		Retries: 1,
		Timeout: 60 * time.Second,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("llm.NewClient: %v", err)
	}
	return client
}

type liveSessions struct {
	mu     sync.Mutex
	seq    uint64
	events []sessionstore.Event
	states map[string]*sessionstore.SessionState
}

func newLiveSessions() *liveSessions {
	return &liveSessions{states: map[string]*sessionstore.SessionState{}}
}

func (p *liveSessions) stateLocked(sid string) *sessionstore.SessionState {
	st := p.states[sid]
	if st == nil {
		st = sessionstore.NewSessionState(sid)
		p.states[sid] = st
	}
	return st
}

func (p *liveSessions) State(sid string) (*sessionstore.SessionState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stateLocked(sid), nil
}

func (p *liveSessions) AppendDurable(_ context.Context, ev sessionstore.Event) (uint64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seq++
	ev.Seq = p.seq
	if ev.TsUnixNano == 0 {
		ev.TsUnixNano = time.Now().UnixNano()
	}
	p.events = append(p.events, ev)
	sessionstore.Apply(p.stateLocked(ev.SessionID), &ev)
	return p.seq, nil
}

func (p *liveSessions) Append(ctx context.Context, ev sessionstore.Event) (uint64, error) {
	return p.AppendDurable(ctx, ev)
}

func (p *liveSessions) countType(t sessionstore.EventType) int {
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

func (p *liveSessions) lastAssistantTextOf(sid string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var last string
	for i := range p.events {
		ev := p.events[i]
		if ev.SessionID != sid || ev.Type != sessionstore.EventAssistantMessage || ev.Message == nil {
			continue
		}
		for _, part := range ev.Message.Parts {
			if part.Type == sessionstore.PartTypeText {
				last = part.Text
			}
		}
	}
	return last
}

func (p *liveSessions) hasTurnStatus(status string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.events {
		ev := p.events[i]
		if ev.Type == sessionstore.EventTurnEnded && ev.Turn != nil && ev.Turn.Status == status {
			return true
		}
	}
	return false
}

type liveEngineFixture struct {
	engine     *dgruntime.Engine
	session    *liveSessions
	workspace  string
	llmClient  *llm.Client
	app        *appmgr.RuntimeApp
	apps       *stubApps
	caps       *schema.CapabilitiesConfig
	userJWT    string
	busAdapter *dispatch.BusAdapter
	agents     *subagent.Manager
}

func liveSetup(t *testing.T) *liveEngineFixture {
	t.Helper()
	provider, model, jwt, _ := liveProvider(t)

	workspace := t.TempDir()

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

	universe := []policy.AvailableAction{
		{Module: "filesystem", Action: "read",
			Spec: &tool.Spec{
				Name:        "filesystem.read",
				Description: "Read the contents of a file from the workspace.",
				RiskLevel:   tool.RiskLow,
				Params: []tool.ParamSpec{
					{Name: "path", Type: "string", Description: "Path relative to the workspace.", Required: true},
				},
			}},
		{Module: "filesystem", Action: "write",
			Spec: &tool.Spec{
				Name:        "filesystem.write",
				Description: "Write content to a file in the workspace.",
				RiskLevel:   tool.RiskMedium,
				Params: []tool.ParamSpec{
					{Name: "path", Type: "string", Required: true},
					{Name: "content", Type: "string", Required: true},
				},
			}},
		{Module: "filesystem", Action: "ls",
			Spec: &tool.Spec{
				Name:        "filesystem.ls",
				Description: "List directory contents.",
				RiskLevel:   tool.RiskLow,
				Params: []tool.ParamSpec{
					{Name: "path", Type: "string", Required: true},
				},
			}},
		{Module: "filesystem", Action: "grep",
			Spec: &tool.Spec{
				Name:        "filesystem.grep",
				Description: "Search file contents matching a regex.",
				RiskLevel:   tool.RiskLow,
				Params: []tool.ParamSpec{
					{Name: "pattern", Type: "string", Required: true},
					{Name: "path", Type: "string"},
				},
			}},
	}

	caps := &schema.CapabilitiesConfig{
		DefaultPolicy: schema.CapAuto,
		MaxRiskLevel:  schema.RiskLevel(tool.RiskHigh),
	}

	app := &appmgr.RuntimeApp{
		Meta: &appmgr.App{
			AppID:   "live-app",
			Enabled: true,
			BYOK:    false,
		},
		Definition: &schema.AppDefinition{
			App: schema.AppMeta{
				AppID: "live-app", Name: "Live Test", Version: "1.0",
			},
			Agents: []schema.Agent{{
				ID:   "main",
				Role: "assistant",
				Brain: schema.Brain{
					Provider: provider,
					Model:    model,
				},
				SystemPrompt: "You are a helpful assistant with filesystem tools. When the user asks you to read, write, list or search files, you MUST call the appropriate tool. Don't guess file contents — always read them. Be concise.",
			}},
			Tools: &schema.ToolsBlock{
				Capabilities: caps,

				Modules: map[string]schema.ModuleBlock{
					"memory":      {},
					"agent_spawn": {},
				},
			},
			Runtime: &schema.RuntimeBlock{
				ToolInjection: schema.ToolInjectionDirect,
			},
		},
		BundleDir: workspace,
	}

	apps := &stubApps{app: app}
	sess := newLiveSessions()

	lcClient := liveLLMClient(t)

	cb := wiring.New(staticActionsSource{all: universe})
	ba := dispatch.NewBusAdapter(bus)
	disp := &meta.MetaDispatcher{
		IndexLookup: func(appID, agentID, userID string) *index.ToolIndex {
			return cb.IndexFor(appID, agentID, userID)
		},
		Inner: ba,
	}

	e, err := dgruntime.New(apps, sess, lcClient, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("runtime.New: %v", err)
	}
	e.Context = cb
	disp.Gate = e
	disp.Memory = e

	am := subagent.New(slog.New(slog.NewTextHandler(io.Discard, nil)))
	am.AttachRunner(e)
	am.AttachSink(sess)
	disp.Agents = liveAgentAdapter{m: am}
	disp.CoordinatorLookup = func(appID, agentID string) bool {
		ra, _ := apps.Get(context.Background(), appID)
		if ra == nil || ra.Definition == nil {
			return false
		}
		for i := range ra.Definition.Agents {
			if ra.Definition.Agents[i].ID == agentID {
				return ra.Definition.Agents[i].Role == "coordinator"
			}
		}
		return false
	}
	disp.DelegateAllowedLookup = func(appID, callerID, targetID string) bool {
		ra, _ := apps.Get(context.Background(), appID)
		if ra == nil || ra.Definition == nil {
			return false
		}
		for i := range ra.Definition.Agents {
			if ra.Definition.Agents[i].ID != callerID {
				continue
			}
			for _, d := range ra.Definition.Agents[i].DelegateTo {
				if d.ID == targetID {
					return true
				}
			}
			return false
		}
		return false
	}
	e.Dispatcher = disp

	return &liveEngineFixture{
		engine:     e,
		session:    sess,
		workspace:  workspace,
		llmClient:  lcClient,
		app:        app,
		apps:       apps,
		caps:       caps,
		userJWT:    jwt,
		busAdapter: ba,
		agents:     am,
	}
}

func (f *liveEngineFixture) injectUser(t *testing.T, text string) {
	t.Helper()
	ev := sessionstore.Event{
		Type:      sessionstore.EventUserMessage,
		SessionID: "live-sess",
		AppID:     "live-app",
		UserID:    "test-user",
		Message: &sessionstore.MessagePayload{
			Role: "user",
			Parts: []sessionstore.MessagePart{
				{Type: sessionstore.PartTypeText, Text: text},
			},
		},
	}
	if _, err := f.session.AppendDurable(context.Background(), ev); err != nil {
		t.Fatalf("inject user message: %v", err)
	}
}

func (f *liveEngineFixture) runLive(t *testing.T, userMessage string) {
	t.Helper()
	f.injectUser(t, userMessage)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	if _, err := f.engine.Run(ctx, dgruntime.TurnInput{
		AppID:     "live-app",
		SessionID: "live-sess",
		UserID:    "test-user",
		UserJWT:   f.userJWT,
	}); err != nil {
		t.Fatalf("engine.Run: %v", err)
	}
}

func assertSemantic(t *testing.T, f *liveEngineFixture, expectedAny ...string) {
	t.Helper()
	got := finalAssistantText(f)
	low := strings.ToLower(got)
	for _, want := range expectedAny {
		if strings.Contains(low, strings.ToLower(want)) {
			return
		}
	}
	t.Errorf("no expected substring %v in assistant message : %q", expectedAny, got)
}

func assertSemanticNotIn(t *testing.T, f *liveEngineFixture, forbidden ...string) {
	t.Helper()
	got := finalAssistantText(f)
	low := strings.ToLower(got)
	for _, bad := range forbidden {
		if strings.Contains(low, strings.ToLower(bad)) {
			t.Errorf("forbidden substring %q found in assistant message : %q", bad, got)
		}
	}
}

func finalAssistantText(f *liveEngineFixture) string {
	var last string
	for _, ev := range f.session.events {
		if ev.SessionID != "live-sess" {
			continue
		}
		if ev.Type == sessionstore.EventAssistantMessage && ev.Message != nil {
			for _, p := range ev.Message.Parts {
				if p.Type == sessionstore.PartTypeText {
					last = p.Text
				}
			}
		}
	}
	return last
}

func assertToolCalled(t *testing.T, f *liveEngineFixture, toolName string) {
	t.Helper()
	if !toolWasCalled(f, toolName) {
		t.Errorf("tool %q was not called", toolName)
		for _, ev := range f.session.events {
			if ev.Type == sessionstore.EventToolCall && ev.Tool != nil {
				t.Logf("  saw tool_call : %s", ev.Tool.Name)
			}
		}
	}
}

func assertToolNotCalled(t *testing.T, f *liveEngineFixture, toolName string) {
	t.Helper()
	if toolWasCalled(f, toolName) {
		t.Errorf("tool %q must NOT have been called", toolName)
	}
}

func canonicalToolNames(name string) (string, string) {
	if idx := strings.Index(name, "."); idx != -1 {
		return name, name[:idx] + "__" + name[idx+1:]
	}
	if idx := strings.Index(name, "__"); idx != -1 {
		return name[:idx] + "." + name[idx+2:], name
	}
	return name, name
}

func toolWasCalled(f *liveEngineFixture, toolName string) bool {
	dotted, underscored := canonicalToolNames(toolName)
	for _, ev := range f.session.events {
		if ev.Type == sessionstore.EventToolCall && ev.Tool != nil {
			if ev.Tool.Name == dotted || ev.Tool.Name == underscored {
				return true
			}
		}
	}
	return false
}

func countToolCalls(f *liveEngineFixture, toolName string) int {
	dotted, underscored := canonicalToolNames(toolName)
	n := 0
	for _, ev := range f.session.events {
		if ev.Type == sessionstore.EventToolCall && ev.Tool != nil {
			if ev.Tool.Name == dotted || ev.Tool.Name == underscored {
				n++
			}
		}
	}
	return n
}

func (f *liveEngineFixture) writeWorkspaceFile(t *testing.T, path, content string) {
	t.Helper()
	full := filepath.Join(f.workspace, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
