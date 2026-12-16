package guard_test

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime/decision"
	"github.com/tidert/tidert/harness/internal/runtime/guard"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
)

// model answers each question with the probability set for it, 0 otherwise, and keeps what it was asked.
type model struct {
	mu        sync.Mutex
	yes       map[string]float64
	missing   bool
	err       error
	block     bool
	panics    bool
	calls     int
	name      string
	state     any
	questions map[string]decision.Question
}

func (m *model) Ask(ctx context.Context, name string, state any, q map[string]decision.Question) (map[string]decision.Answer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	m.name, m.state, m.questions = name, state, q
	if m.panics {
		panic("boom")
	}
	if m.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if m.err != nil {
		return nil, m.err
	}
	out := map[string]decision.Answer{}
	if !m.missing {
		for k := range q {
			p := m.yes[k]
			out[k] = decision.Answer{Yes: &p}
		}
	}
	return out, nil
}

func judge(m decision.Asker, cfg *schema.GuardConfig, call guard.Call) guard.Verdict {
	g := &guard.Guard{Model: m, Timeout: 50 * time.Millisecond}
	return g.Judge(context.Background(), cfg, guard.RulesFor(cfg, call.Tool, "main", risk("")), call)
}

func risk(r schema.RiskLevel) func() schema.RiskLevel { return func() schema.RiskLevel { return r } }

func TestJudge_AsksUnlessTheUserAskedForIt(t *testing.T) {
	cfg := &schema.GuardConfig{Rules: []schema.GuardRule{{ID: "invoices", Tools: []string{"crm.void_invoice"}}}}
	call := guard.Call{Tool: "crm.void_invoice", Requests: []string{"fix this invoice"}}
	if v := judge(&model{yes: map[string]float64{"user_asked": 0.11}}, cfg, call); v.Effect != schema.GuardAsk || v.Rule != "invoices" || !v.Appealable {
		t.Fatalf("nobody asked to void it: %+v", v)
	}
	if v := judge(&model{yes: map[string]float64{"user_asked": 0.9}}, cfg, call); v.Effect != schema.GuardAllow || v.Rule != "" {
		t.Fatalf("the user asked for it: %+v", v)
	}
}

func TestJudge_OneRequestWhateverTheRulesAndABlockWins(t *testing.T) {
	cfg := &schema.GuardConfig{Model: "app-model", Rules: []schema.GuardRule{
		{ID: "ask", Tools: []string{"bash.*"}},
		{ID: "wipe", Tools: []string{"bash.run"}, When: "It deletes files", Unless: "never", Then: schema.GuardBlock, Message: schema.GuardText{"": "No."}},
		{ID: "named", Tools: []string{"bash.run"}, Unless: "The user named the file"},
	}}
	m := &model{yes: map[string]float64{"rule_1_when": 0.8, "user_asked": 0.1}}
	v := judge(m, cfg, guard.Call{Tool: "bash.run"})
	if v.Effect != schema.GuardBlock || v.Rule != "wipe" || v.Appealable || v.Message.In("fr") != "No." {
		t.Fatalf("a block wins over an ask: %+v", v)
	}
	if m.calls != 1 || len(m.questions) != 3 || m.name != "app-model" {
		t.Fatalf("calls=%d questions=%d model=%q, want every question in one request to the app's model", m.calls, len(m.questions), m.name)
	}
	m = &model{yes: map[string]float64{"user_asked": 0.9, "rule_2_unless": 0.9}}
	if v := judge(m, cfg, guard.Call{Tool: "bash.run"}); v.Effect != schema.GuardAllow {
		t.Fatalf("the sentence does not hold and the rest is authorized: %+v", v)
	}
}

func TestJudge_ThresholdsAreTheRulesOwn(t *testing.T) {
	strict := 0.95
	cfg := &schema.GuardConfig{Rules: []schema.GuardRule{{ID: "r", Tools: []string{"a.b"}, UnlessThreshold: &strict}}}
	if v := judge(&model{yes: map[string]float64{"user_asked": 0.9}}, cfg, guard.Call{Tool: "a.b"}); v.Effect != schema.GuardAsk {
		t.Fatalf("0.90 is under the rule's 0.95: %+v", v)
	}
}

func TestJudge_WhatItCannotJudgeFollowsOnFailure(t *testing.T) {
	rules := []schema.GuardRule{{ID: "r", Tools: []string{"a.b"}}}
	nan := math.NaN()
	for name, m := range map[string]decision.Asker{
		"no model": nil, "error": &model{err: errors.New("HTTP 503")}, "timeout": &model{block: true}, "panic": &model{panics: true},
		"no answer": &model{missing: true}, "not a probability": &model{yes: map[string]float64{"user_asked": nan}}, "above one": &model{yes: map[string]float64{"user_asked": 7}},
	} {
		for effect, want := range map[schema.GuardEffect]schema.GuardEffect{"": schema.GuardAsk, schema.GuardBlock: schema.GuardBlock, schema.GuardAllow: schema.GuardAllow} {
			v := judge(m, &schema.GuardConfig{OnFailure: effect, Rules: rules}, guard.Call{Tool: "a.b"})
			if v.Effect != want || !v.Failed || v.Reason == "" {
				t.Errorf("%s with on_failure %q: %+v, want %s", name, effect, v, want)
			}
		}
	}
}

func TestJudge_ArgumentsAreNeverCutInSilence(t *testing.T) {
	m := &model{yes: map[string]float64{"user_asked": 1}}
	cfg := &schema.GuardConfig{MaxArgumentChars: 100, Rules: []schema.GuardRule{{ID: "r", Tools: []string{"bash.run"}}}}
	v := judge(m, cfg, guard.Call{Tool: "bash.run", Args: map[string]any{"command": strings.Repeat("#", 200) + "; rm -rf /"}})
	if v.Effect != schema.GuardAsk || !v.Failed || m.calls != 0 {
		t.Fatalf("a call too long to read whole must not be judged on a part of it: %+v", v)
	}
}

func TestJudge_AnApprovalSatisfiesAsksButNeverABlock(t *testing.T) {
	m := &model{yes: map[string]float64{}}
	ask := &schema.GuardConfig{Rules: []schema.GuardRule{{ID: "r", Tools: []string{"a.b"}}}}
	if v := judge(m, ask, guard.Call{Tool: "a.b", Approved: true}); v.Effect != schema.GuardAllow || m.calls != 0 {
		t.Fatalf("a person has just allowed this call, nobody asks them twice: %+v, %d model calls", v, m.calls)
	}
	asked := &schema.GuardConfig{Rules: []schema.GuardRule{{ID: "r", Tools: []string{"a.b"}, Then: schema.GuardBlock}}}
	if v := judge(m, asked, guard.Call{Tool: "a.b", Approved: true}); v.Effect != schema.GuardAllow || m.calls != 0 {
		t.Fatalf("the approval is the user's request: a block lifted by one passes, unjudged: %+v", v)
	}
	never := &schema.GuardConfig{Rules: []schema.GuardRule{{ID: "r", Tools: []string{"a.b"}, When: "It wipes the disk", Unless: "never", Then: schema.GuardBlock}}}
	if v := judge(&model{yes: map[string]float64{"rule_0_when": 0.9}}, never, guard.Call{Tool: "a.b", Approved: true}); v.Effect != schema.GuardBlock {
		t.Fatalf("a block that nobody may lift holds after an approval: %+v", v)
	}
}

func TestRulesFor_OnlyTheListedToolsAndRisks(t *testing.T) {
	cfg := &schema.GuardConfig{Rules: []schema.GuardRule{
		{ID: "listed", Tools: []string{"crm.void_invoice", "*.delete_*"}},
		{ID: "risky", MinRisk: schema.RiskHigh},
		{ID: "writer", Tools: []string{"fs.*"}, Agents: []string{"writer"}},
	}}
	ids := func(tool, agent string, r schema.RiskLevel) string {
		var out []string
		for _, rule := range guard.RulesFor(cfg, tool, agent, risk(r)) {
			out = append(out, rule.ID)
		}
		return strings.Join(out, ",")
	}
	for _, c := range []struct {
		tool, agent, want string
		risk              schema.RiskLevel
	}{
		{"crm.list_invoices", "main", "", schema.RiskLow},
		{"crm.void_invoice", "main", "listed", schema.RiskMedium},
		{"mcp_x.delete_contact", "main", "listed,risky", schema.RiskHigh},
		{"crm.cancel_invoice", "main", "risky", schema.RiskHigh},
		{"crm.unknown", "main", "risky", ""},
		{"fs.write", "main", "", schema.RiskMedium},
		{"fs.write", "writer", "writer", schema.RiskMedium},
	} {
		if got := ids(c.tool, c.agent, c.risk); got != c.want {
			t.Errorf("%s by %s: rules %q, want %q", c.tool, c.agent, got, c.want)
		}
	}
	cfg.Mode = schema.GuardOff
	if got := ids("crm.void_invoice", "main", ""); got != "" {
		t.Errorf("an off guard judges nothing, got %q", got)
	}
}

func TestUnmatchedTools_NamesTheRulesThatProtectNothing(t *testing.T) {
	cfg := &schema.GuardConfig{Rules: []schema.GuardRule{{ID: "r", Tools: []string{"crm.void_invoice", "crm.delete_*"}}}}
	if got := guard.UnmatchedTools(cfg, []string{"crm.cancel_invoice", "crm.delete_contact"}); len(got) != 1 || got[0].Tool != "crm.void_invoice" {
		t.Fatalf("got %+v, want the renamed tool only", got)
	}
}

func BenchmarkRulesFor_ToolNoRuleLists(b *testing.B) {
	cfg := &schema.GuardConfig{}
	for i := 0; i < 20; i++ {
		cfg.Rules = append(cfg.Rules, schema.GuardRule{ID: "r", Tools: []string{"crm.void_invoice", "*.delete_*", "bash.*"}})
	}
	b.ReportAllocs()
	for b.Loop() {
		guard.RulesFor(cfg, "crm.list_invoices", "main", risk(""))
	}
}
