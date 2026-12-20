package runtime

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/tidert/tidert/harness/internal/runtime/guard"
	"github.com/tidert/tidert/harness/internal/runtime/turn"
	"github.com/tidert/tidert/runtime/pkg/harness/appmgr"
	"github.com/tidert/tidert/runtime/pkg/harness/approval"
	"github.com/tidert/tidert/runtime/pkg/harness/policy"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/tool"
	"github.com/tidert/tidert/runtime/pkg/harness/toolname"
)

// gatedCall is a tool call the permissions let through.
type gatedCall struct {
	sessionID, appID, userID, correlationID string

	app          *appmgr.RuntimeApp
	agent        *schema.Agent
	tool, callID string
	args         map[string]any
	// approved is true when a person has just allowed this very call.
	approved bool
	tr       *turn.Turn
	in       *TurnInput
}

func guardConfig(app *appmgr.RuntimeApp) *schema.GuardConfig {
	if app == nil || app.Definition == nil || app.Definition.Security == nil {
		return nil
	}
	return app.Definition.Security.Guard
}

// enforceGuard judges the call when a rule of the app's guard covers its tool, and returns at once when none does. The
// runtime's own tools are never judged, even by a rule on every tool: the call they carry comes here by itself.
func (e *Engine) enforceGuard(ctx context.Context, c gatedCall) *ToolOutcome {
	cfg := guardConfig(c.app)
	if cfg == nil {
		return nil
	}
	name := toolname.Canonicalize(c.tool)
	module, action := splitToolName(name)
	if policy.IsRuntimeTool(module, action) {
		return nil
	}
	spec := sync.OnceValue(func() *tool.Spec { return e.toolSpec(c.appID, c.userID, module, action) })
	rules := guard.RulesFor(cfg, name, agentIDOf(c.agent), func() schema.RiskLevel {
		if s := spec(); s != nil {
			return schema.RiskLevel(s.RiskLevel)
		}
		return ""
	})
	if len(rules) == 0 {
		return nil
	}
	call := guard.Call{Tool: name, Args: policy.RedactParams(c.args, nil), Approved: c.approved}
	if s := spec(); s != nil {
		call.Description = s.Description
	}
	call.Requests, call.Proposal = e.guardRequests(c.sessionID, cfg)

	v := e.Guard.Judge(ctx, cfg, rules, call)
	if ctx.Err() != nil {
		return &ToolOutcome{Status: "errored", Error: "the turn was stopped before this call was allowed to run"}
	}
	observed := cfg.Mode == schema.GuardObserve
	e.recordGuardDecision(ctx, c, module, action, v, observed)
	if observed || v.Effect == schema.GuardAllow {
		return nil
	}
	if v.Effect == schema.GuardBlock {
		return &ToolOutcome{Status: "errored", Error: guardBlockedError(v)}
	}

	cardCtx, refused := e.serverApprovalCard(ctx, c.sessionID, c.appID, c.userID, agentIDOf(c.agent), c.tool, c.callID, module, c.args)
	if refused != nil {
		return refused
	}
	cardCtx = withGuardApproval(cardCtx, v)
	res := e.awaitApproval(cardCtx, c.sessionID, c.appID, c.userID, c.correlationID, c.app, c.agent, c.tool, c.callID, module, action, c.args, guardAskText(v), c.tr, c.in)
	switch res.Result {
	case approval.ResultApproved, approval.ResultApprovedAlways:
		return nil
	case approval.ResultDenied:
		return approvalOutcome("declined", DeniedApprovalMessage(res.Reason))
	case approval.ResultTimeout:
		return approvalOutcome("pending", ParkedApprovalMessage)
	case approval.ResultAnswered:
		return approvalOutcome("answered", AnsweredApprovalMessage)
	}
	return &ToolOutcome{Status: "errored", Error: "approval cancelled: " + res.Reason}
}

// guardBlockedError tells the agent what stopped its call and whether the user can let it through. It never carries the
// model's probabilities, which would only teach the agent to rephrase.
func guardBlockedError(v guard.Verdict) string {
	msg := "this call was stopped by the app's guard (rule " + v.Rule + ")"
	if m := v.Message.In("en"); m != "" {
		msg += ": " + strings.TrimSuffix(m, ".")
	}
	switch {
	case v.Failed:
		return msg + ". The guard could not check it. Do not retry at once: tell the user it was not done."
	case v.Appealable:
		return msg + ". It was not executed. Tell the user what you wanted to do; it goes through once they ask for it themselves."
	}
	return msg + ". It was not executed and the user cannot allow it here. Do not look for another way to do it: tell the user."
}

// guardRequests returns the latest messages of those who may authorize a call, oldest first, and what the agent wrote
// before the last one. A sub-agent is judged on the words of the person it works for, never on its coordinator's.
func (e *Engine) guardRequests(sessionID string, cfg *schema.GuardConfig) (requests []string, proposal string) {
	if root, _, ok := sessionstore.SubAgentSession(sessionID); ok {
		sessionID = root
	}
	if e.Sessions == nil {
		return nil, ""
	}
	st, err := e.Sessions.State(sessionID)
	if err != nil || st == nil {
		return nil, ""
	}
	limit := cfg.History
	if limit <= 0 {
		limit = schema.DefaultGuardHistory
	}
	st.RLock()
	defer st.RUnlock()
	for i := len(st.Messages) - 1; i >= 0 && len(requests) < limit; i-- {
		m := &st.Messages[i]
		text := strings.TrimSpace(m.Content)
		switch {
		case text == "":
		case m.Role == "assistant":
			if proposal == "" && len(requests) > 0 {
				proposal = text
			}
		case m.Role == "user" && guardTrusts(cfg, m.Speaker()):
			requests = append(requests, text)
		}
	}
	slices.Reverse(requests)
	return requests, proposal
}

func guardTrusts(cfg *schema.GuardConfig, speaker string) bool {
	if len(cfg.AuthorizedBy) == 0 {
		return speaker == string(schema.GuardSpeakerUser)
	}
	return slices.Contains(cfg.AuthorizedBy, schema.GuardSpeaker(speaker))
}

func (e *Engine) recordGuardDecision(ctx context.Context, c gatedCall, module, action string, v guard.Verdict, observed bool) {
	decision := map[schema.GuardEffect]string{
		schema.GuardAllow: policy.DecisionAllow.String(), schema.GuardAsk: policy.DecisionNeedsApproval.String(), schema.GuardBlock: policy.DecisionDeny.String(),
	}[v.Effect]
	if v.Failed && e.Logger != nil {
		e.Logger.Warn("runtime: the guard could not judge a call", slog.String("app_id", c.appID), slog.String("session_id", c.sessionID),
			slog.String("tool", module+"."+action), slog.String("decision", decision), slog.String("reason", v.Reason))
	}
	if e.Sessions == nil {
		return
	}
	_, err := e.Sessions.AppendDurable(ctx, sessionstore.Event{
		Type: sessionstore.EventSecurityDecision, SessionID: c.sessionID, AppID: c.appID, UserID: c.userID, CorrelationID: c.correlationID,
		Security: &sessionstore.SecurityDecisionPayload{
			AppID: c.appID, AgentID: agentIDOf(c.agent), SessionID: c.sessionID, UserID: c.userID, Module: module, Action: action,
			ParamsRedacted: policy.RedactParams(c.args, nil), Decision: decision, Gate: guardGate, Reason: v.Reason,
			Caller: policy.CallerLLM.String(), CallID: c.callID, Rule: v.Rule, Observed: observed, DurationMs: v.Duration.Milliseconds(),
		},
	})
	if err != nil && e.Logger != nil {
		e.Logger.Warn("runtime: a guard decision was not recorded", slog.String("session_id", c.sessionID), slog.String("err", err.Error()))
	}
}

// guardGate is the gate name of the guard's decisions in the session log and the traces.
const guardGate = "guard"

// GuardAskText is what the person reads when the guard asks and its rule has no message.
const GuardAskText = "You did not ask for this action yourself. Do you want it done?"

// guardAskText is the question put to the person: the rule's message, else GuardAskText. The model's reasons and
// probabilities stay in the trace: they would mean nothing to the person who decides.
func guardAskText(v guard.Verdict) string {
	if m := v.Message.In(""); m != "" {
		return m
	}
	return GuardAskText
}

type guardApprovalKey struct{}

// withGuardApproval marks the approval as the guard's, so that a client can say why it asks, in its user's language.
func withGuardApproval(ctx context.Context, v guard.Verdict) context.Context {
	info := map[string]any{"rule": v.Rule}
	if len(v.Message) > 0 {
		info["message"] = map[string]string(v.Message)
	}
	return context.WithValue(ctx, guardApprovalKey{}, info)
}

func guardApprovalFrom(ctx context.Context) map[string]any {
	info, _ := ctx.Value(guardApprovalKey{}).(map[string]any)
	return info
}
