package runtime_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/context/meta"
	"github.com/tidert/tidert/harness/internal/runtime/context/wiring"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	dbmod "github.com/tidert/tidert/runtime/pkg/harness/harnesstest/database"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/dbaccess"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/dispatch"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/servicebus"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
)

const e2eDatabaseTestDSN = "postgres://postgres:postgres@127.0.0.1:5440/postgres?sslmode=disable"

type staticModuleConfig map[string]any

func (s staticModuleConfig) ModuleConfig(appID, userID, moduleID string) map[string]any {
	if moduleID != "database" {
		return nil
	}
	return s
}

func databaseE2EActions() []policy.AvailableAction {
	return []policy.AvailableAction{
		{Module: "database", Action: "query",
			Spec: &tool.Spec{Name: "database.query", Description: "Run a query.", RiskLevel: tool.RiskMedium}},
		{Module: "database", Action: "connect",
			Spec: &tool.Spec{Name: "database.connect", Description: "Connect.", RiskLevel: tool.RiskHigh}},
	}
}

func databaseE2EApp() *appmgr.RuntimeApp {
	return &appmgr.RuntimeApp{
		Meta: &appmgr.App{AppID: "db-e2e-app", Enabled: true},
		Definition: &schema.AppDefinition{
			App: schema.AppMeta{AppID: "db-e2e-app", Name: "DB E2E", Version: "1.0"},
			Agents: []schema.Agent{{
				ID: "main", Role: "assistant",
				Brain:        schema.Brain{Provider: "openai", Model: "gpt-4o-mini"},
				SystemPrompt: "You have a database tool.",
			}},
			Tools: &schema.ToolsBlock{
				Capabilities: &schema.CapabilitiesConfig{
					DefaultPolicy: schema.CapAuto,
					MaxRiskLevel:  schema.RiskLevel(tool.RiskHigh),
				},
			},
			Runtime: &schema.RuntimeBlock{ToolInjection: schema.ToolInjectionDirect},
		},
	}
}

func buildDatabaseE2EDispatch(t *testing.T, cfg map[string]any) *meta.MetaDispatcher {
	t.Helper()
	bus := servicebus.New()
	mod := dbmod.New()
	if err := bus.Register(mod); err != nil {
		t.Fatalf("bus register database module: %v", err)
	}

	adapter := dispatch.NewBusAdapter(bus)
	adapter.ModuleConfigs = staticModuleConfig(cfg)

	cb := wiring.New(staticActionsSource{all: databaseE2EActions()})
	return &meta.MetaDispatcher{
		IndexLookup: func(appID, agentID, userID string) *index.ToolIndex { return cb.IndexFor(appID, agentID, userID) },
		Inner:       adapter,
	}
}

// TestDatabaseE2E_RealEngineBlocksBypassAttemptsAndServesAllowedData drives
// the REAL production chain (Engine.Run -> dispatcher -> servicebus -> the
// real database module -> the real dbaccess.Manager -> a real Postgres) as
// it would run in production, simulating only the LLM's own tool-call
// decision. It proves tonight's dbaccess-level fixes actually hold when
// exercised through the full stack, not just when calling dbaccess directly:
// a table outside allowed_tables must stay unreachable (including via the
// TABLE shorthand bypass that was fixed), and an allowed table must still
// work end to end, with the row surfacing in the next LLM round.
func TestDatabaseE2E_RealEngineBlocksBypassAttemptsAndServesAllowedData(t *testing.T) {
	probeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	probe, err := dbaccess.Open(probeCtx, dbaccess.ConnConfig{Kind: "postgres", DSN: e2eDatabaseTestDSN})
	cancel()
	if err != nil {
		t.Skip("pg unreachable:", err)
	}
	probe.Close()

	cfg := map[string]any{
		"databases": []map[string]any{{
			"name": "shop_db",
			"kind": "postgres",
			"dsn":  e2eDatabaseTestDSN,
			"security": map[string]any{
				"mode":           "read_only",
				"allowed_tables": []string{"orders"},
			},
		}},
	}

	app := databaseE2EApp()
	apps := &stubApps{app: app}
	sess := newProjectingSessions("sess-1")

	lc := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{
			ID:   "call-1",
			Name: "database.query",
			Arguments: map[string]any{
				"connection": "shop_db",
				"query":      "TABLE secret_payroll",
			},
		}}},
		{Content: "Blocked, as expected."},
	}}

	disp := buildDatabaseE2EDispatch(t, cfg)
	e := newEngine(t, apps, sess, lc)
	e.Dispatcher = disp

	if _, err := e.Run(context.Background(), runtime.TurnInput{
		AppID: "db-e2e-app", SessionID: "sess-1", UserID: "u",
	}); err != nil {
		t.Fatalf("Run (bypass attempt): %v", err)
	}
	if lc.calls != 2 {
		t.Fatalf("LLM calls = %d, want 2", lc.calls)
	}
	round2 := lc.allGots[1]
	for _, m := range round2.Messages {
		if m.Role == "tool" {
			if strings.Contains(m.Content, "999999") {
				t.Fatalf("BYPASS REACHED THE AGENT: secret_payroll data surfaced through the real engine: %q", m.Content)
			}
			if !strings.Contains(strings.ToLower(m.Content), "allowed_tables") {
				t.Errorf("expected an allowed_tables rejection in the tool result, got: %q", m.Content)
			}
		}
	}

	// Second turn, fresh session: the same connection but an allowed query
	// must genuinely succeed end to end through the real stack.
	sess2 := newProjectingSessions("sess-2")
	lc2 := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{
			ID:   "call-1",
			Name: "database.query",
			Arguments: map[string]any{
				"connection": "shop_db",
				"query":      "SELECT id, total FROM orders ORDER BY id",
			},
		}}},
		{Content: "Here are the orders."},
	}}
	disp2 := buildDatabaseE2EDispatch(t, cfg)
	e2 := newEngine(t, apps, sess2, lc2)
	e2.Dispatcher = disp2
	if _, err := e2.Run(context.Background(), runtime.TurnInput{
		AppID: "db-e2e-app", SessionID: "sess-2", UserID: "u",
	}); err != nil {
		t.Fatalf("Run (allowed query): %v", err)
	}
	round2b := lc2.allGots[1]
	var sawRow bool
	for _, m := range round2b.Messages {
		if m.Role == "tool" && strings.Contains(m.Content, "4599") {
			sawRow = true
		}
	}
	if !sawRow {
		t.Errorf("expected the allowed orders row to surface in round 2")
		for i, m := range round2b.Messages {
			t.Logf("msg[%d] role=%q content=%q", i, m.Role, m.Content)
		}
	}
}
