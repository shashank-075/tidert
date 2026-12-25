package bgtask

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/toolname"
	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

const DefaultPromoteThreshold = 2 * time.Minute

var promotableTools = map[string]bool{"bash.run": true, "http.download": true}

const (
	stateRunning   = "running"
	stateCompleted = "completed"
	stateErrored   = "errored"
	stateCancelled = "cancelled"
)

type PromotingDispatcher struct {
	inner     harness.ToolDispatcher
	mgr       *Manager
	threshold time.Duration
}

func NewPromotingDispatcher(inner harness.ToolDispatcher, mgr *Manager, threshold time.Duration) *PromotingDispatcher {
	if threshold <= 0 {
		threshold = DefaultPromoteThreshold
	}
	return &PromotingDispatcher{inner: inner, mgr: mgr, threshold: threshold}
}

func (p *PromotingDispatcher) Dispatch(ctx context.Context, call harness.ToolInvocation) harness.ToolOutcome {
	name := toolname.ResolveAlias(toolname.Canonicalize(call.Name))
	forced := forcedBackground(call.Args)
	if !p.eligible(ctx, name, forced) {
		return p.inner.Dispatch(ctx, call)
	}
	began := time.Now()
	timed := func(out harness.ToolOutcome) harness.ToolOutcome {
		if out.DurationMs == 0 {
			out.DurationMs = max(time.Since(began).Milliseconds(), 1)
		}
		return out
	}
	taskID, err := p.mgr.Launch(ctx, harness.LaunchRequest{
		SessionID: call.SessionID,
		AppID:     call.AppID,
		UserID:    call.UserID,
		AgentID:   call.AgentID,
		Tool:      name,
		Args:      call.Args,
	})
	if err != nil {
		return p.inner.Dispatch(context.WithoutCancel(ctx), call)
	}
	// An explicit background=true detaches on the spot - there's nothing to
	// wait out a threshold for, the caller already asked to not be blocked.
	if forced {
		return timed(p.promotedOutcome(taskID, true))
	}
	st, werr := p.mgr.Wait(ctx, call.SessionID, taskID, p.threshold.Seconds())
	switch {
	case werr == nil:
		return timed(outcomeFromStatus(st))
	case errors.Is(werr, context.DeadlineExceeded) && st.State == stateRunning:
		return timed(p.promotedOutcome(taskID, false))
	default:
		if st.State == stateRunning {
			return timed(p.promotedOutcome(taskID, false))
		}
		return timed(outcomeFromStatus(st))
	}
}

func (p *PromotingDispatcher) eligible(ctx context.Context, canonicalName string, forced bool) bool {
	if p.mgr == nil || p.inner == nil {
		return false
	}
	if tool.IsBackground(ctx) {
		return false
	}
	return forced || promotableTools[canonicalName]
}

// forcedBackground reports whether the call itself asked to detach right
// away (e.g. http.download's `background` param) instead of only being
// swept up by the after-threshold auto-promote below.
func forcedBackground(args map[string]any) bool {
	b, _ := args["background"].(bool)
	return b
}

func outcomeFromStatus(st harness.BackgroundStatus) harness.ToolOutcome {
	status := stateCompleted
	if st.State == stateErrored || st.State == stateCancelled {
		status = stateErrored
	}
	text, _ := st.Result.(string)
	if text == "" {
		text = st.Log
	}
	return harness.ToolOutcome{
		Status: status,
		Error:  st.Error,
		Parts:  []sessionstore.MessagePart{{Type: "text", Text: text}},
	}
}

func (p *PromotingDispatcher) promotedOutcome(taskID string, forced bool) harness.ToolOutcome {
	var lead string
	if forced {
		lead = fmt.Sprintf("Started in the background as task_id=%q, as requested.", taskID)
	} else {
		mins := int(p.threshold.Round(time.Minute).Minutes())
		if mins < 1 {
			mins = 1
		}
		lead = fmt.Sprintf("The command is still running after %dm, so it was moved to the background as task_id=%q.", mins, taskID)
	}
	msg := fmt.Sprintf(
		"%s It is NOT killed — it keeps running, and you will be NOTIFIED automatically when it finishes (success or failure).\n"+
			"Don't wait idly:\n"+
			"  - check its progress / captured logs anytime: background_run(task_id=%q)\n"+
			"  - cancel it if needed: background_run(task_id=%q, cancel:true)\n"+
			"Get on with other work meanwhile; the result will arrive as a system notification.",
		lead, taskID, taskID)
	return harness.ToolOutcome{
		Status:   stateCompleted,
		Parts:    []sessionstore.MessagePart{{Type: "text", Text: msg}},
		Metadata: map[string]any{"promoted": true, "promoted_task_id": taskID},
	}
}

func (p *PromotingDispatcher) CallAppWired() bool {
	if pa, ok := p.inner.(interface{ CallAppWired() bool }); ok {
		return pa.CallAppWired()
	}
	return false
}

func (p *PromotingDispatcher) AskUserWired() bool {
	if pa, ok := p.inner.(interface{ AskUserWired() bool }); ok {
		return pa.AskUserWired()
	}
	return false
}

func (p *PromotingDispatcher) UseSkillWired() bool {
	if pa, ok := p.inner.(interface{ UseSkillWired() bool }); ok {
		return pa.UseSkillWired()
	}
	return false
}

func (p *PromotingDispatcher) AgentMsgWired() bool {
	if pa, ok := p.inner.(interface{ AgentMsgWired() bool }); ok {
		return pa.AgentMsgWired()
	}
	return false
}

func (p *PromotingDispatcher) ResolveToolName(appID, agentID, userID, name string) string {
	if r, ok := p.inner.(interface {
		ResolveToolName(appID, agentID, userID, name string) string
	}); ok {
		return r.ResolveToolName(appID, agentID, userID, name)
	}
	return name
}

func (p *PromotingDispatcher) IndexFQNs(appID, agentID, userID string) []string {
	if r, ok := p.inner.(interface {
		IndexFQNs(appID, agentID, userID string) []string
	}); ok {
		return r.IndexFQNs(appID, agentID, userID)
	}
	return nil
}
