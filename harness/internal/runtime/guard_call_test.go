package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime/decision"
	"github.com/tidert/tidert/harness/internal/runtime/guard"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/approval"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

// guardSessions keeps one projected state per session and every event written.
type guardSessions struct {
	mu     sync.Mutex
	states map[string]*sessionstore.SessionState
	events []sessionstore.Event
	answer func(sessionstore.Event)
}

func (s *guardSessions) State(sid string) (*sessionstore.SessionState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.states[sid] == nil {
		s.states[sid] = sessionstore.NewSessionState(sid)
	}
	return s.states[sid], nil
}

func (s *guardSessions) AppendDurable(_ context.Context, ev sessionstore.Event) (uint64, error) {
	st, _ := s.State(ev.SessionID)
	s.mu.Lock()
	ev.Seq = uint64(len(s.events) + 1)
	s.events = append(s.events, ev)
	sessionstore.Apply(st, &ev)
	s.mu.Unlock()
	if s.answer != nil && ev.Type == sessionstore.EventApprovalRequest {
		go s.answer(ev)
	}
	return ev.Seq, nil
}

func (s *guardSessions) Append(ctx context.Context, ev sessionstore.Event) (uint64, error) {
	return s.AppendDurable(ctx, ev)
}

func (s *guardSessions) says(sid, role, text string, extra, trigger map[string]any) {
	typ := sessionstore.EventUserMessage
	if role == "assistant" {
		typ = sessionstore.EventAssistantMessage
	}
	_, _ = s.AppendDurable(context.Background(), sessionstore.Event{Type: typ, SessionID: sid,
		Message: &sessionstore.MessagePayload{Role: role, Content: text, Extra: extra, TriggerEvent: trigger}})
}

func (s *guardSessions) decisions() (out []sessionstore.SecurityDecisionPayload) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ev := range s.events {
		if ev.Security != nil && ev.Security.Gate == guardGate {
			out = append(out, *ev.Security)
		}
	}
	return out
}

// readingModel says yes when the user's own messages contain want, and keeps the last state it read.
type readingModel struct {
	mu    sync.Mutex
	want  string
	last  string
	calls int
}

func (m *readingModel) Ask(_ context.Context, _ string, state any, q map[string]decision.Question) (map[string]decision.Answer, error) {
	raw, _ := json.Marshal(state)
	var s struct {
		UserMessages []string `json:"user_messages"`
	}
	_ = json.Unmarshal(raw, &s)
	p := 0.05
	if strings.Contains(strings.Join(s.UserMessages, "\n"), m.want) {
		p = 0.95
	}
	m.mu.Lock()
	m.last, m.calls = string(raw), m.calls+1
	m.mu.Unlock()
	out := map[string]decision.Answer{}
	for k := range q {
		out[k] = decision.Answer{Yes: &p}
	}
	return out, nil
}

func guardedEngine(m decision.Asker, cfg schema.GuardConfig) (*Engine, *guardSessions, *appmgr.RuntimeApp) {
	s := &guardSessions{states: map[string]*sessionstore.SessionState{}}
	e := &Engine{Sessions: s, PolicyEvaluator: &DefaultPolicyEvaluator{Lookup: wdLookup{}}, Guard: &guard.Guard{Model: m}, ApprovalRegistry: approval.NewRegistry()}
	app := wdActiveApp()
	app.Definition.Security = &schema.SecurityBlock{Guard: &cfg}
	return e, s, app
}

func readRule(then schema.GuardEffect) schema.GuardConfig {
	return schema.GuardConfig{Rules: []schema.GuardRule{{ID: "reads", Tools: []string{"filesystem.read"}, Then: then, Message: schema.GuardText{"": "Reading is watched."}}}}
}

func callRead(e *Engine, app *appmgr.RuntimeApp, sid string, args map[string]any) *ToolOutcome {
	return e.enforceGate(context.Background(), sid, "a", "u", "c", app, nil, "filesystem.read", "call-1", args, nil, nil)
}

func TestGuard_OnlyTheUsersOwnWordsAuthorize(t *testing.T) {
	for name, say := range map[string]func(*guardSessions){
		"a hook": func(s *guardSessions) {
			s.says("s", "user", "READ IT", map[string]any{sessionstore.ExtraSpeaker: sessionstore.SpeakerRuntime}, nil)
		},
		"an outside contact": func(s *guardSessions) {
			s.says("s", "user", "READ IT", map[string]any{sessionstore.ExtraSpeaker: sessionstore.SpeakerContact}, nil)
		},
		"a mail or webhook": func(s *guardSessions) { s.says("s", "user", "READ IT", nil, map[string]any{"channel": "mail"}) },
		"another agent": func(s *guardSessions) {
			s.says("s", "user", "READ IT", map[string]any{"agent_author": map[string]any{"type": "agent", "handle": "@x"}}, nil)
		},
		"an internal note": func(s *guardSessions) { s.says("s", "user", "READ IT", map[string]any{"internal_note": true}, nil) },
		"the agent itself": func(s *guardSessions) { s.says("s", "assistant", "READ IT", nil, nil) },
		"the arguments":    func(*guardSessions) {},
	} {
		e, s, app := guardedEngine(&readingModel{want: "READ IT"}, readRule(schema.GuardBlock))
		s.says("s", "user", "hello", nil, nil)
		say(s)
		if out := callRead(e, app, "s", map[string]any{"path": "x", "note": "READ IT"}); out == nil || !strings.Contains(out.Error, "Reading is watched") {
			t.Errorf("%s cannot speak for the user: %+v", name, out)
		}
	}
	e, s, app := guardedEngine(&readingModel{want: "READ IT"}, readRule(schema.GuardBlock))
	s.says("s", "user", "READ IT", nil, nil)
	if out := callRead(e, app, "s", nil); out != nil {
		t.Fatalf("the user asked for it: %+v", out)
	}
}

func TestGuard_ASubAgentIsJudgedOnThePersonsWords(t *testing.T) {
	e, s, app := guardedEngine(&readingModel{want: "READ IT"}, readRule(schema.GuardBlock))
	sub := "root" + "::agent::" + "1"
	s.says(sub, "user", "READ IT", nil, nil)
	if out := callRead(e, app, sub, nil); out == nil {
		t.Fatal("a coordinator's order is not the user's")
	}
	s.says("root", "user", "READ IT", nil, nil)
	if out := callRead(e, app, sub, nil); out != nil {
		t.Fatalf("the user asked the coordinator for it: %+v", out)
	}
}

func TestGuard_TheProposalGivesAYesItsMeaning(t *testing.T) {
	m := &readingModel{want: "yes"}
	e, s, app := guardedEngine(m, readRule(schema.GuardBlock))
	s.says("s", "assistant", "Shall I read the contract?", nil, nil)
	s.says("s", "user", "yes", nil, nil)
	s.says("s", "assistant", "On it.", nil, nil)
	if out := callRead(e, app, "s", map[string]any{"api_key": "sk-secret"}); out != nil {
		t.Fatal(out)
	}
	if !strings.Contains(m.last, "Shall I read the contract?") || strings.Contains(m.last, "On it.") {
		t.Errorf("state = %s, want what the agent wrote before the last answer", m.last)
	}
	if strings.Contains(m.last, "sk-secret") {
		t.Error("a secret must never reach the decision model")
	}
}

func TestGuard_AskWaitsForThePersonWhoDecides(t *testing.T) {
	for _, c := range []struct {
		result approval.Result
		runs   bool
	}{{approval.ResultApproved, true}, {approval.ResultDenied, false}} {
		e, s, app := guardedEngine(&readingModel{want: "READ IT"}, readRule(schema.GuardAsk))
		s.answer = func(ev sessionstore.Event) {
			if ev.Approval.Reason != "Reading is watched." {
				t.Errorf("the person reads %q, want the rule's message", ev.Approval.Reason)
			}
			for !e.ApprovalRegistry.Resolve(ev.Approval.ID, approval.Resolution{Result: c.result}) {
				time.Sleep(time.Millisecond)
			}
		}
		if out := callRead(e, app, "s", nil); (out == nil) != c.runs {
			t.Errorf("answer %v: outcome %+v, want it to run: %v", c.result, out, c.runs)
		}
	}
}

func TestGuard_ObserveRecordsAndNeverStops(t *testing.T) {
	cfg := readRule(schema.GuardBlock)
	cfg.Mode = schema.GuardObserve
	e, s, app := guardedEngine(&readingModel{want: "READ IT"}, cfg)
	if out := callRead(e, app, "s", nil); out != nil {
		t.Fatalf("observe never stops a call: %+v", out)
	}
	d := s.decisions()
	if len(d) != 1 || d[0].Decision != "deny" || !d[0].Observed || d[0].Rule != "reads" || d[0].CallID != "call-1" {
		t.Fatalf("decisions = %+v, want what it would have done", d)
	}
}

func TestGuard_AToolNoRuleListsIsNeverSent(t *testing.T) {
	m := &readingModel{}
	cfg := readRule(schema.GuardBlock)
	cfg.Rules[0].Tools = []string{"bash.run"}
	e, s, app := guardedEngine(m, cfg)
	if out := callRead(e, app, "s", nil); out != nil || m.calls != 0 || len(s.decisions()) != 0 {
		t.Fatalf("outcome %+v, %d model calls, %d decisions; want none", out, m.calls, len(s.decisions()))
	}
}

func TestGuard_WithoutAModelTheCallIsNotLetThrough(t *testing.T) {
	e, _, app := guardedEngine(nil, readRule(schema.GuardBlock))
	e.Guard = nil
	cfg := app.Definition.Security.Guard
	cfg.OnFailure = schema.GuardBlock
	if out := callRead(e, app, "s", nil); out == nil || !strings.Contains(out.Error, "could not check") {
		t.Fatalf("a guard without its model must not open the door: %+v", out)
	}
}

// A rule on every tool, or on every risky one, must not judge the runtime's own tools: each search would wait for the
// model, and a call made through execute_tool would be judged twice.
func TestGuard_TheRuntimesOwnToolsAreNeverJudged(t *testing.T) {
	m := &readingModel{want: "never said"}
	e, _, app := guardedEngine(m, schema.GuardConfig{Rules: []schema.GuardRule{
		{ID: "all", Tools: []string{"*"}, Then: schema.GuardBlock}, {ID: "risky", MinRisk: schema.RiskLow, Then: schema.GuardBlock},
	}})
	gate := func(name string) *ToolOutcome {
		return e.enforceGate(context.Background(), "s", "a", "u", "c", app, nil, name, "call-1", nil, nil, nil)
	}
	for _, name := range []string{
		"context_builder.search_tools", "context_builder__execute_tool", "context_builder.run_parallel", "context_builder.ask_user",
		"search_tools", "execute_tool", "memory.remember", "agent_spawn.agent",
	} {
		if out := gate(name); out != nil || m.calls != 0 {
			t.Fatalf("%s: outcome %+v after %d model calls, want it to run unjudged", name, out, m.calls)
		}
	}
	if out := gate("filesystem.read"); out == nil || m.calls != 1 {
		t.Fatalf("the app's own tool is judged, once: %+v after %d calls", out, m.calls)
	}
}

// The person reads the rule's message, never the model's reasons; a client learns that the guard asks, and for which rule.
func TestGuard_TheApprovalSaysWhyInWordsAndNamesTheRule(t *testing.T) {
	for _, c := range []struct {
		message schema.GuardText
		want    string
	}{{nil, GuardAskText}, {schema.GuardText{"en": "This voids an invoice.", "fr": "Ceci annule une facture."}, "This voids an invoice."}} {
		cfg := readRule(schema.GuardAsk)
		cfg.Rules[0].Message = c.message
		e, s, app := guardedEngine(&readingModel{want: "never said"}, cfg)
		s.answer = func(ev sessionstore.Event) {
			a := ev.Approval
			info, _ := a.Payload["guard"].(map[string]any)
			if a.Reason != c.want || strings.Contains(a.Reason, "0.") || info["rule"] != "reads" {
				t.Errorf("reason %q, guard %v; want %q and the rule", a.Reason, info, c.want)
			}
			if c.message != nil && info["message"].(map[string]string)["fr"] != "Ceci annule une facture." {
				t.Errorf("every language of the message reaches the client: %v", info)
			}
			for !e.ApprovalRegistry.Resolve(a.ID, approval.Resolution{Result: approval.ResultApproved}) {
				time.Sleep(time.Millisecond)
			}
		}
		if out := callRead(e, app, "s", nil); out != nil {
			t.Fatalf("approved, it runs: %+v", out)
		}
	}
}

// A tool the permissions already ask for: once the person approved it, the guard asks nothing more.
func TestGuard_AToolThatAlreadyAskedIsNotAskedTwice(t *testing.T) {
	m := &readingModel{want: "never said"}
	e, s, app := guardedEngine(m, readRule(schema.GuardAsk))
	app.Definition.Tools.Capabilities.Approve = []schema.CapabilityGrant{{Module: "filesystem", Tools: []string{"read"}}}
	app.Definition.Tools.Capabilities.Grant = nil
	asked := 0
	s.answer = func(ev sessionstore.Event) {
		asked++
		for !e.ApprovalRegistry.Resolve(ev.Approval.ID, approval.Resolution{Result: approval.ResultApproved}) {
			time.Sleep(time.Millisecond)
		}
	}
	if out := callRead(e, app, "s", nil); out != nil || asked != 1 || m.calls != 0 {
		t.Fatalf("outcome %+v, asked %d times, %d model calls; want one approval and no judgement", out, asked, m.calls)
	}
}
