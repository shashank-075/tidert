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
		return p.promotedOutcome(taskID, true, "")
	}
	st, serverURL, werr := p.waitOrPromoteDevServer(ctx, call.SessionID, taskID)
	switch {
	case serverURL != "" && st.State == stateRunning:
		return p.promotedOutcome(taskID, false, serverURL)
	case werr == nil:
		return outcomeFromStatus(st)
	case errors.Is(werr, context.DeadlineExceeded) && st.State == stateRunning:
		return p.promotedOutcome(taskID, false, "")
	default:
		if st.State == stateRunning {
			return p.promotedOutcome(taskID, false, "")
		}
		return outcomeFromStatus(st)
	}
}

const (
	devServerPollSlice   = 250 * time.Millisecond
	devServerSettleQuiet = 600 * time.Millisecond
)

// waitOrPromoteDevServer waits up to p.threshold for taskID to finish, but if
// a running bash.run task prints a local server URL (e.g. `Listening on
// http://localhost:3000`) and then goes idle for devServerSettleQuiet without
// exiting, it promotes the server immediately instead of freezing the turn for
// the full 2-minute threshold.
func (p *PromotingDispatcher) waitOrPromoteDevServer(ctx context.Context, sessionID, taskID string) (harness.BackgroundStatus, string, error) {
	if p.threshold <= devServerSettleQuiet+devServerPollSlice {
		st, err := p.mgr.Wait(ctx, sessionID, taskID, p.threshold.Seconds())
		return st, "", err
	}
	deadline := time.Now().Add(p.threshold)
	var (
		lastLogLen int
		quietSince time.Time
	)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			st, _ := p.mgr.Status(ctx, sessionID, taskID)
			return st, "", context.DeadlineExceeded
		}
		slice := devServerPollSlice
		if rem < slice {
			slice = rem
		}
		st, err := p.mgr.Wait(ctx, sessionID, taskID, slice.Seconds())
		if err == nil || !errors.Is(err, context.DeadlineExceeded) || st.State != stateRunning {
			return st, "", err
		}
		if url := detectLocalServerURL(st.Log); url != "" {
			if len(st.Log) != lastLogLen || quietSince.IsZero() {
				lastLogLen = len(st.Log)
				quietSince = time.Now()
			} else if time.Since(quietSince) >= devServerSettleQuiet {
				return st, url, nil
			}
		} else {
			lastLogLen = len(st.Log)
			quietSince = time.Time{}
		}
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

func (p *PromotingDispatcher) promotedOutcome(taskID string, forced bool, serverURL string) harness.ToolOutcome {
	var lead string
	switch {
	case forced:
		lead = fmt.Sprintf("Started in the background as task_id=%q, as requested.", taskID)
	case serverURL != "":
		lead = fmt.Sprintf("Detected a running local server at %s, so the command was promoted to the background immediately as task_id=%q.", serverURL, taskID)
	default:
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
