package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/workdir"
	persistdb "github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

// Inter-agent messaging substrate. An agent asks another agent's session a
// question (AskAgent) and that agent answers a specific request (ReplyToAgent).
// Delivery reuses the existing mid-turn inject path, so no new authenticated
// turn is launched. Workspace isolation is the spine: every hop is checked
// against the principal (the session owner), so a message can never cross a
// workspace boundary. This file is additive and wired to nothing yet — the
// agent-facing tools that call it land in a later step.

// startAgentMsgGC runs a periodic sweep that times out orphaned correlations.
// Tick, honor ctx.Done.
func (d *Daemon) startAgentMsgGC(ctx context.Context) {
	if d.gdb == nil || d.agentMsgTimeout() <= 0 {
		return
	}
	go func() {
		defer safego.Recover("server.startAgentMsgGC")
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !d.leads(ctx, "agent-msg-gc", 30*time.Minute) {
					continue
				}
				d.sweepAgentMsgCorrelations(ctx)
			}
		}
	}()
}

// sweepAgentMsgCorrelations finds correlations older than the TTL, notifies each
// asker of the timeout, and deletes the row. Best-effort and workspace-safe: the
// failure reply is routed only within the asker's own session/principal.
func (d *Daemon) sweepAgentMsgCorrelations(ctx context.Context) {
	if d.gdb == nil {
		return
	}
	// UTC to match how rows are created (time.Now().UTC()); a local-time cutoff
	// would mis-compare against UTC-stored timestamps in SQLite.
	ttl := d.agentMsgTimeout()
	if ttl <= 0 {
		return
	}
	cutoff := time.Now().UTC().Add(-ttl)
	var rows []models.AgentMsgCorrelation
	if err := d.gdb.WithContext(ctx).
		Where("created_at < ?", cutoff).Find(&rows).Error; err != nil || len(rows) == 0 {
		return
	}
	for _, row := range rows {
		originOwner, originApp, oerr := d.sessionOwnerApp(row.OriginSession)
		if oerr == nil && originOwner == row.Principal {
			framed := fmt.Sprintf("[task timed out] the agent you asked (message %s) did not respond within %s.",
				row.MessageID, ttl)
			author := &sessionstore.AgentAuthor{
				Type: "agent", Handle: "@" + row.TargetApp, App: row.TargetApp,
				Kind: "agent_reply", MessageID: uuid.NewString(), InReplyTo: row.MessageID, Thread: row.OriginSession,
				Session: row.TargetSession,
			}
			if d.sessionRunner != nil && d.sessionRunner.IsRunning(row.OriginSession) {
				_ = d.enqueueMidTurnInjectAuthored(row.OriginSession, originApp, originOwner, author.MessageID, framed, 0, author)
			} else {
				ctxA, cancelA := appendCtx(context.Background())
				seq, aerr := d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
					Type:      sessionstore.EventUserMessage,
					SessionID: row.OriginSession,
					AppID:     originApp,
					UserID:    originOwner,
					Message: &sessionstore.MessagePayload{
						Role:    "user",
						Content: framed,
						Extra:   map[string]any{sessionstore.AgentAuthorExtraKey: author},
					},
				})
				cancelA()
				if aerr == nil && d.sessionRunner != nil {
					// Durable JWT minted from the asker's refresh token (survives restarts).
					d.runTurnAsyncMsg(row.OriginSession, originApp, originOwner, d.wakeJWT(ctx, originOwner, ""), "", "", "", author.MessageID, "", seq)
				}
			}
		}
		d.gdb.WithContext(ctx).Delete(&models.AgentMsgCorrelation{}, "message_id = ?", row.MessageID)
	}
	if d.logger != nil {
		d.logger.Info("agentmsg: swept timed-out correlations", slog.Int("count", len(rows)))
	}
}

// agentMsgTarget addresses the recipient of an inter-agent message. Slice 1
// requires an explicit, already-running session; addressing an agent so the
// daemon picks/creates a session is a later step (it needs the background
// launch/auth path).
type agentMsgTarget struct {
	app     string
	agent   string
	session string
}

// AgentRef is the shared agent-addressing primitive: App (+optional Agent) for a
// new session, or a specific Session to continue/resume. Tasks, channels and
// inter-agent messaging all route through it.
type AgentRef struct {
	App     string
	Agent   string
	Session string
}

// routeToTarget delivers `framed` to an AgentRef and returns the session it
// landed on: continue a running session (mid-turn inject), wake a dormant one
// (append + run), or launch a new session. A designated session that is gone or
// foreign falls back to a fresh session.
func (d *Daemon) routeToTarget(ctx context.Context, principal, callerJWT string, ref AgentRef, messageID, framed, question string, author *sessionstore.AgentAuthor) (string, error) {
	if sid := strings.TrimSpace(ref.Session); sid != "" {
		owner, appID, err := d.sessionOwnerApp(sid)
		if err == nil && owner == principal {
			if d.sessionRunner != nil && d.sessionRunner.IsRunning(sid) {
				if ierr := d.enqueueMidTurnInjectAuthored(sid, appID, owner, messageID, framed, 0, author); ierr == nil {
					return sid, nil
				}
			} else {
				ctxA, cancelA := appendCtx(context.Background())
				seq, aerr := d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
					Type: sessionstore.EventUserMessage, SessionID: sid, AppID: appID, UserID: owner,
					Message: &sessionstore.MessagePayload{
						Role: "user", Content: framed, ClientMessageID: messageID,
						Extra: map[string]any{sessionstore.AgentAuthorExtraKey: author},
					},
				})
				cancelA()
				if aerr == nil {
					d.runTurnAsyncMsg(sid, appID, owner, d.wakeJWT(ctx, owner, callerJWT), "", "", "", messageID, "", seq)
					return sid, nil
				}
			}
		}
	}
	return d.launchAgentSession(ctx, principal, callerJWT, ref.App, ref.Agent, messageID, framed, question, author)
}

// messagingAllows enforces the caller app's messaging allowlist: an app may
// declare messaging.allowed_targets to restrict which apps it can address. Empty
// or absent → any app is allowed (the workspace boundary is enforced separately
// and always). A self-message (callerApp == targetApp) is always fine.
func (d *Daemon) messagingAllows(ctx context.Context, callerApp, targetApp string) bool {
	if targetApp == "" || callerApp == targetApp || d.appMgr == nil {
		return true
	}
	def, err := d.appMgr.GetManifest(ctx, callerApp)
	if err != nil || def == nil || def.Messaging == nil || len(def.Messaging.AllowedTargets) == 0 {
		return true // permissive default (workspace-bounded)
	}
	for _, t := range def.Messaging.AllowedTargets {
		if t == targetApp {
			return true
		}
	}
	return false
}

// agentMsgIsolationOK is the single workspace-isolation invariant, factored out
// so it is trivially unit-testable: a message is allowed only between two
// principals that are the same non-empty owner. Everything else fails closed.
func agentMsgIsolationOK(callerPrincipal, targetPrincipal string) bool {
	return callerPrincipal != "" && callerPrincipal == targetPrincipal
}

// sessionOwnerApp reads a session's owner (principal) and app id, read-only.
// Mirrors the read requireOwnedSession does, but keyed by an explicit caller
// identity rather than an HTTP context.
func (d *Daemon) sessionOwnerApp(sid string) (owner, appID string, err error) {
	if sid == "" {
		return "", "", fmt.Errorf("session id required")
	}
	if st, ok := d.sessionStore.LoadedState(sid); ok && st != nil {
		st.RLock()
		owner = st.UserID
		appID = st.AppID
		first := st.FirstSeq
		st.RUnlock()
		if first == 0 {
			return "", "", fmt.Errorf("session %q not found", sid)
		}
		return owner, appID, nil
	}
	if d.sessionPaths.Root != "" {
		if meta, merr := sessionstore.ReadMetaCached(d.sessionPaths.MetaFile(sid)); merr == nil && meta != nil && meta.FirstSeq > 0 && meta.UserID != "" && meta.AppID != "" {
			return meta.UserID, meta.AppID, nil
		}
	}
	state, err := d.sessionStore.State(sid)
	if err != nil {
		return "", "", fmt.Errorf("load session: %w", err)
	}
	state.RLock()
	owner = state.UserID
	appID = state.AppID
	first := state.FirstSeq
	state.RUnlock()
	if first == 0 {
		return "", "", fmt.Errorf("session %q not found", sid)
	}
	return owner, appID, nil
}

// agentHandle formats an agent's @-handle for framing: "@app" for the entry
// agent, "@app/agent" when a specific non-entry agent is named. This is the
// designation format the Slack-of-agents UI will build on.
func agentHandle(app, agent string) string {
	if agent == "" || agent == "main" {
		return app
	}
	return app + "/" + agent
}

// resolveRunningAgentSession resolves an agent address (app id) to a currently
// RUNNING session of that app owned by the same principal, excluding the
// caller's own session. Cheap and workspace-isolated: it scans only running
// sessions and matches on owner==principal. Slice 2a delivers only to a running
// session (the message rides its live turn); waking an idle/absent session needs
// the authenticated turn-launch path and is intentionally not done here.
func (d *Daemon) resolveRunningAgentSession(principal, appID, excludeSession string) (string, error) {
	if principal == "" || appID == "" {
		return "", fmt.Errorf("principal and app id required")
	}
	if d.sessionRunner == nil {
		return "", fmt.Errorf("no session runner")
	}
	for _, sid := range d.sessionRunner.runningSessions() {
		if sid == excludeSession {
			continue
		}
		owner, app, err := d.sessionOwnerApp(sid)
		if err != nil {
			continue
		}
		if owner == principal && app == appID {
			return sid, nil
		}
	}
	return "", fmt.Errorf("no running session for app %q in this workspace — provide a session_id, or ask when that agent is running", appID)
}

// AskAgent delivers question from a caller agent to another agent in the SAME
// workspace and registers a correlation so the target can reply back. Three
// addressing modes, always workspace-isolated (owner == principal):
//   - newSession=true      → launch a NEW session of target.app and run it
//     (e.g. chat asks Slides to build a site); returns its id.
//   - target.session set   → deliver into that specific running session.
//   - target.app only      → resolve that app's running session.
//
// callerJWT is the asker's gateway token, reused to run a launched session's
// first turn (same principal — never crosses the workspace). Returns
// (messageID, status, sessionID).
func (d *Daemon) AskAgent(ctx context.Context, callerUser, callerApp, callerAgent, callerSession, callerJWT string, target agentMsgTarget, question string, hops int, newSession bool) (messageID, status, sessionID string, err error) {
	if callerSession == "" || callerApp == "" {
		return "", "", "", fmt.Errorf("caller identity required")
	}
	if hops <= 0 {
		hops = d.agentMsgHopsLeft(ctx, callerSession)
	}
	if hops >= 0 && hops <= 1 {
		return "", "hops_exhausted", "", fmt.Errorf("agent message hop budget exhausted")
	}
	messageID = uuid.NewString()
	framed := fmt.Sprintf("[@%s asks you (message_id %s) — reply with your result when done]\n\n%s",
		agentHandle(callerApp, callerAgent), messageID, question)
	author := &sessionstore.AgentAuthor{
		Type:      "agent",
		Handle:    "@" + agentHandle(callerApp, callerAgent),
		App:       callerApp,
		Agent:     callerAgent,
		Kind:      "agent_message",
		MessageID: messageID,
		Thread:    callerSession, // conversation grouping seed for the multi-agent thread
		Session:   callerSession,
	}
	registerCorrelation := func(targetSession, targetApp string) error {
		if d.gdb == nil {
			return nil
		}
		return d.gdb.WithContext(ctx).Create(&models.AgentMsgCorrelation{
			MessageID:     messageID,
			Principal:     callerUser,
			OriginApp:     callerApp,
			OriginAgent:   callerAgent,
			OriginSession: callerSession,
			TargetSession: targetSession,
			TargetApp:     targetApp,
			Hops:          hops - 1,
			CreatedAt:     time.Now().UTC(),
		}).Error
	}
	dropCorrelation := func() {
		if d.gdb != nil {
			d.gdb.WithContext(context.WithoutCancel(ctx)).Where("message_id = ?", messageID).Delete(&models.AgentMsgCorrelation{})
		}
	}

	// Launch a NEW session in the target app (same workspace) and run its first
	// turn with the question. The target agent works, then reply()s back to the
	// asker — the asker gets the new session id now to hand the user a link.
	if newSession {
		if target.app == "" {
			return "", "", "", fmt.Errorf("app_id is required to launch a new session")
		}
		if !d.messagingAllows(ctx, callerApp, target.app) {
			return "", "denied", "", fmt.Errorf("this app is not allowed to message %q", target.app)
		}
		// A launched session is HEADLESS — no human is present to approve plans or
		// answer clarifying questions, so tell the agent to run autonomously:
		// make reasonable decisions itself, never wait for confirmation/approval,
		// finish the task end to end, then reply. Without this the agent can block
		// forever on an approval nobody can grant.
		framedLaunch := fmt.Sprintf(
			"[@%s delegated this task to you (message_id %s). You are running in a DELEGATED session with NO human present: do NOT ask for approval or clarification and do NOT wait for confirmation — make sensible assumptions, complete the whole task autonomously, then call reply(message_id=%q, ...) with your result.]\n\n%s",
			agentHandle(callerApp, callerAgent), messageID, messageID, question)
		newSid := uuid.NewString()
		if cerr := registerCorrelation(newSid, target.app); cerr != nil {
			return "", "", "", fmt.Errorf("register correlation: %w", cerr)
		}
		if _, lerr := d.launchAgentSessionWith(ctx, callerUser, callerJWT, target.app, target.agent, messageID, framedLaunch, question, author, agentLaunch{SessionID: newSid}); lerr != nil {
			dropCorrelation()
			return "", "launch_failed", "", lerr
		}
		return messageID, "launched", newSid, nil
	}

	// Address by name: no session_id → resolve the target app's running session.
	if target.session == "" {
		if target.app == "" {
			return "", "", "", fmt.Errorf("target app_id or session_id required")
		}
		if !d.messagingAllows(ctx, callerApp, target.app) {
			return "", "denied", "", fmt.Errorf("this app is not allowed to message %q", target.app)
		}
		sid, rerr := d.resolveRunningAgentSession(callerUser, target.app, callerSession)
		if rerr != nil {
			return "", "no_session", "", rerr
		}
		target.session = sid
	}
	if target.session == callerSession {
		return "", "self", "", fmt.Errorf("an agent cannot ask_agent its own session")
	}
	targetOwner, targetApp, err := d.sessionOwnerApp(target.session)
	if err != nil {
		return "", "", "", err
	}
	if !agentMsgIsolationOK(callerUser, targetOwner) {
		return "", "denied", "", fmt.Errorf("agent message refused: target session belongs to a different workspace")
	}
	if !d.messagingAllows(ctx, callerApp, targetApp) {
		return "", "denied", "", fmt.Errorf("this app is not allowed to message %q", targetApp)
	}
	if cerr := registerCorrelation(target.session, targetApp); cerr != nil {
		return "", "", "", fmt.Errorf("register correlation: %w", cerr)
	}
	status = "delivered"
	if d.sessionRunner != nil && d.sessionRunner.IsRunning(target.session) {
		// Running: ride the live turn (mid-turn inject).
		if ierr := d.enqueueMidTurnInjectAuthored(target.session, targetApp, targetOwner, messageID, framed, 0, author); ierr != nil {
			dropCorrelation()
			return "", "", "", fmt.Errorf("deliver: %w", ierr)
		}
	} else {
		// Idle: append the message durably, then run a turn that reads it. We pass
		// the ASKER's JWT (same principal → valid, stays in the workspace) so the
		// woken turn can reach the gateway even when the target session has no
		// remembered JWT (e.g. it went idle before a daemon restart) — the cause
		// of "bifrost: gateway mode requires UserJWT" if we relied on WakeSession's
		// remembered token. runTurnAsyncMsg falls back to the remembered JWT when
		// callerJWT is empty.
		ctxA, cancelA := appendCtx(context.Background())
		seq, aerr := d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
			Type:      sessionstore.EventUserMessage,
			SessionID: target.session,
			AppID:     targetApp,
			UserID:    targetOwner,
			Message: &sessionstore.MessagePayload{
				Role:            "user",
				Content:         framed,
				ClientMessageID: messageID,
				Extra:           map[string]any{sessionstore.AgentAuthorExtraKey: author},
			},
		})
		cancelA()
		if aerr != nil {
			dropCorrelation()
			return "", "", "", fmt.Errorf("deliver (idle): %w", aerr)
		}
		d.runTurnAsyncMsg(target.session, targetApp, targetOwner, d.wakeJWT(ctx, targetOwner, callerJWT), "", "", "", messageID, "", seq)
		status = "woken"
	}
	return messageID, status, target.session, nil
}

// agentTaskTitle builds a readable session title from the requesting agent's
// handle and a short excerpt of the task, so the receiver's history shows the
// actual task instead of a repetitive "From @x".
func agentTaskTitle(handle, question string) string {
	q := strings.TrimSpace(question)
	if q == "" {
		return handle
	}
	if i := strings.IndexAny(q, "\n"); i >= 0 {
		q = strings.TrimSpace(q[:i])
	}
	const max = 60
	if len(q) > max {
		q = strings.TrimSpace(q[:max]) + "…"
	}
	return handle + ": " + q
}

// launchAgentSession creates a new session of targetApp OWNED BY the principal
// (so it stays inside the user's workspace) and runs its first turn with the
// framed question, authenticated by the asker's JWT (same principal). Mirrors
// createSession's core (resolve workdir → session_started → first message → run)
// without the HTTP layer. Returns the new session id.
type agentLaunch struct {
	SessionID    string
	Identity     string
	WorkspaceApp string
	Workdir      string
}

func (d *Daemon) launchAgentSession(ctx context.Context, principal, callerJWT, targetApp, targetAgent, messageID, framed, question string, author *sessionstore.AgentAuthor) (string, error) {
	return d.launchAgentSessionWith(ctx, principal, callerJWT, targetApp, targetAgent, messageID, framed, question, author, agentLaunch{})
}

func (d *Daemon) launchAgentSessionWith(ctx context.Context, principal, callerJWT, targetApp, targetAgent, messageID, framed, question string, author *sessionstore.AgentAuthor, opts agentLaunch) (string, error) {
	if d.appMgr == nil || d.sessionStore == nil || d.engine == nil || d.sessionRunner == nil {
		return "", fmt.Errorf("agent session launch unavailable")
	}
	// The app must be runnable FOR THIS PRINCIPAL — this is the workspace fence:
	// an agent can only launch apps its own workspace may run.
	meta, merr := d.appMgr.GetApp(ctx, targetApp)
	if merr != nil || meta == nil || !d.appRunnable(ctx, meta, principal) {
		return "", fmt.Errorf("app %q is not available in this workspace", targetApp)
	}
	newSid := opts.SessionID
	if newSid == "" {
		newSid = uuid.NewString()
	}
	var wd string
	var werr error
	if opts.Workdir != "" {
		wd = opts.Workdir
	} else if opts.WorkspaceApp != "" {
		wd, werr = d.resolveWorkspaceAppDir(ctx, opts.WorkspaceApp, principal)
		if werr != nil {
			return "", fmt.Errorf("resolve workspace: %w", werr)
		}
	} else {
		wd, werr = d.resolveWorkdir(ctx, targetApp, principal, newSid, "")
		if werr != nil && !errors.Is(werr, workdir.ErrWorkdirRequired) {
			return "", fmt.Errorf("resolve workdir: %w", werr)
		}
	}
	d.seedDocuments(ctx, targetApp, wd)
	ctxA, cancelA := appendCtx(context.Background())
	defer cancelA()
	if _, e := d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
		Type:      sessionstore.EventSessionStarted,
		SessionID: newSid,
		AppID:     targetApp,
		UserID:    principal, // owner = principal → inside the workspace
		Meta: &sessionstore.MetaPayload{
			Title:          agentTaskTitle(author.Handle, question),
			Workdir:        wd,
			WorkspaceAppID: opts.WorkspaceApp,
			EntryAgent:     targetAgent,
		},
	}); e != nil {
		return "", fmt.Errorf("start session: %w", e)
	}
	if serr := d.sessionStore.SyncMetaToDisk(newSid); serr != nil && d.logger != nil {
		d.logger.Warn("launchAgentSession: sync meta failed", "sid", newSid, "err", serr.Error())
	}
	d.baselineWorkspaceAsync(wd)
	if opts.Identity != "" {
		if berr := d.bindSessionIdentity(ctx, newSid, targetApp, principal, opts.Identity, true); berr != nil && d.logger != nil {
			d.logger.Warn("launchAgentSession: identity not bound", "sid", newSid, "identity", opts.Identity, "err", berr.Error())
		}
	}
	seq, e := d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
		Type:      sessionstore.EventUserMessage,
		SessionID: newSid,
		AppID:     targetApp,
		UserID:    principal,
		Message: &sessionstore.MessagePayload{
			Role:            "user",
			Content:         framed,
			ClientMessageID: messageID,
			Extra:           map[string]any{sessionstore.AgentAuthorExtraKey: author},
		},
	})
	if e != nil {
		return "", fmt.Errorf("seed question: %w", e)
	}
	// Run the first turn with a DURABLE gateway token minted from the principal's
	// refresh token (survives restarts, no in-memory state); the asker's token is
	// only a fallback. Same principal → stays in the workspace. Message already
	// persisted, so pass empty text like createSession does.
	d.runTurnAsyncMsg(newSid, targetApp, principal, d.wakeJWT(ctx, principal, callerJWT), "", "", "", messageID, "", seq)
	return newSid, nil
}

// ReplyToAgent routes answer back to the asker's session, correlated by
// inReplyTo. Refuses unless the replier is in the same principal that asked.
// If the asker's session is running the reply rides its live turn; if idle it is
// appended durably (seen on the asker's next turn — not proactively woken in
// slice 1). The correlation is one-shot: removed once delivered.
func (d *Daemon) ReplyToAgent(ctx context.Context, replierUser, replierApp, replierAgent, inReplyTo, answer string) (status string, err error) {
	if inReplyTo == "" {
		return "", fmt.Errorf("message_id required")
	}
	if d.gdb == nil {
		return "", fmt.Errorf("correlation store unavailable")
	}
	var row models.AgentMsgCorrelation
	if ferr := d.gdb.WithContext(ctx).First(&row, "message_id = ?", inReplyTo).Error; ferr != nil {
		return "", fmt.Errorf("no such pending message %q", inReplyTo)
	}
	if !agentMsgIsolationOK(replierUser, row.Principal) {
		return "denied", fmt.Errorf("reply refused: cross-workspace")
	}
	if member, ok := d.channelAskOf(ctx, row); ok {
		if replierApp != row.TargetApp {
			return "denied", fmt.Errorf("reply refused: this message was sent to another agent")
		}
		return d.channelAnswerAsk(ctx, row, member, answer)
	}
	originOwner, originApp, oerr := d.sessionOwnerApp(row.OriginSession)
	if oerr != nil {
		return "", oerr
	}
	if originOwner != row.Principal {
		return "denied", fmt.Errorf("reply refused: origin ownership changed")
	}
	framed := fmt.Sprintf("[@%s replied]\n\n%s", agentHandle(replierApp, replierAgent), answer)
	author := &sessionstore.AgentAuthor{
		Type:      "agent",
		Handle:    "@" + agentHandle(replierApp, replierAgent),
		App:       replierApp,
		Agent:     replierAgent,
		Kind:      "agent_reply",
		MessageID: uuid.NewString(),
		InReplyTo: inReplyTo,
		Thread:    row.OriginSession,
		Session:   row.TargetSession,
	}
	status = "delivered"
	if d.sessionRunner != nil && d.sessionRunner.IsRunning(row.OriginSession) {
		if ierr := d.enqueueMidTurnInjectAuthored(row.OriginSession, originApp, originOwner, author.MessageID, framed, 0, author); ierr != nil {
			return "", fmt.Errorf("deliver reply: %w", ierr)
		}
	} else {
		ctxA, cancelA := appendCtx(context.Background())
		seq, aerr := d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
			Type:      sessionstore.EventUserMessage,
			SessionID: row.OriginSession,
			AppID:     originApp,
			UserID:    originOwner,
			Message: &sessionstore.MessagePayload{
				Role:    "user",
				Content: framed,
				Extra:   map[string]any{sessionstore.AgentAuthorExtraKey: author},
			},
		})
		cancelA()
		if aerr != nil {
			return "", fmt.Errorf("append reply: %w", aerr)
		}
		// Wake the asker so it actually processes the reply. Use a DURABLE gateway
		// token minted from the asker's refresh token (survives restarts) — a bare
		// WakeSession would fail with "gateway mode requires UserJWT" whenever the
		// asker's session had no remembered token (e.g. after a restart).
		if d.sessionRunner != nil {
			d.runTurnAsyncMsg(row.OriginSession, originApp, originOwner, d.wakeJWT(ctx, originOwner, ""), "", "", "", author.MessageID, "", seq)
		}
	}
	d.gdb.WithContext(ctx).Delete(&models.AgentMsgCorrelation{}, "message_id = ?", inReplyTo)
	return status, nil
}

// agentDirectoryEntry is one addressable agent (app) in the workspace.
type agentDirectoryEntry struct {
	AppID       string `json:"app_id"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// ListAgents returns the apps this caller may message — the agent roster. It
// lists workspace-visible apps (via appVisible), drops the caller's own app and
// hidden/system ones, and applies the caller's messaging allowlist so the roster
// matches what ask_agent will actually accept. This is the discovery lever for
// the "team of agents": an agent finds its peers instead of hardcoding app ids.
func (d *Daemon) ListAgents(ctx context.Context, callerUser, callerApp string) ([]agentDirectoryEntry, error) {
	if d.appMgr == nil {
		return nil, fmt.Errorf("app manager unavailable")
	}
	apps, err := d.appMgr.List(ctx, false)
	if err != nil {
		return nil, err
	}
	out := make([]agentDirectoryEntry, 0, len(apps))
	for i := range apps {
		a := apps[i]
		if a.AppID == callerApp || a.Hidden {
			continue
		}
		if !d.appVisible(ctx, &a, callerUser) {
			continue
		}
		if !d.messagingAllows(ctx, callerApp, a.AppID) {
			continue
		}
		out = append(out, agentDirectoryEntry{AppID: a.AppID, Name: a.Name, Description: a.Description})
	}
	return out, nil
}

// agentSessionInfo is a compact view of one session of a target app, returned
// by ListAgentSessions so an asking agent can pick the right session_id.
type agentSessionInfo struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title,omitempty"`
	Running   bool   `json:"running"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// ListAgentSessions lists the caller's OWN sessions of targetApp (workspace-
// isolated via walkSessionMeta's userID filter), with their running state, so an
// agent can choose which session to ask. Excludes closed sessions and the
// caller's own session. Best-effort, capped.
func (d *Daemon) ListAgentSessions(ctx context.Context, callerUser, callerSession, targetApp string) ([]agentSessionInfo, error) {
	if callerUser == "" || targetApp == "" {
		return nil, fmt.Errorf("caller and app_id required")
	}
	summaries, err := d.walkSessionMeta(targetApp, callerUser)
	if err != nil {
		return nil, err
	}
	// Most-recently-active first so the agent sees the freshest sessions (and the
	// 50-cap keeps the recent ones, not an arbitrary FS-walk slice). UpdatedAt is
	// RFC3339, so lexical order == chronological order; empties sort last.
	sort.Slice(summaries, func(i, j int) bool {
		return summaries[i].UpdatedAt > summaries[j].UpdatedAt
	})
	out := make([]agentSessionInfo, 0, len(summaries))
	for _, s := range summaries {
		if s.Closed || s.SessionID == callerSession {
			continue
		}
		running := d.sessionRunner != nil && d.sessionRunner.IsRunning(s.SessionID)
		out = append(out, agentSessionInfo{
			SessionID: s.SessionID,
			Title:     s.Title,
			Running:   running || s.TurnActive,
			UpdatedAt: s.UpdatedAt,
		})
		if len(out) >= 50 {
			break
		}
	}
	return out, nil
}

// CheckAgent reports the status of a prior ask by its message_id, so the asker
// can poll instead of only waiting passively. Workspace-isolated: only the
// principal that asked can check. Status: "answered" (correlation gone → the
// target replied or the failure was reported), "running" (target session has a
// live turn), or "pending" (delivered/launched, target idle, not yet answered).
func (d *Daemon) CheckAgent(ctx context.Context, callerUser, messageID string) (status, targetSession string, err error) {
	if messageID == "" {
		return "", "", fmt.Errorf("message_id required")
	}
	if d.gdb == nil {
		return "", "", fmt.Errorf("status store unavailable")
	}
	var row models.AgentMsgCorrelation
	ferr := d.gdb.WithContext(ctx).First(&row, "message_id = ?", messageID).Error
	if ferr != nil {
		// No pending correlation: it was resolved (reply delivered or failure
		// reported) and the one-shot row was consumed.
		return "answered", "", nil
	}
	if !agentMsgIsolationOK(callerUser, row.Principal) {
		return "", "", fmt.Errorf("not your message")
	}
	if row.TargetSession != "" && d.sessionRunner != nil && d.sessionRunner.IsRunning(row.TargetSession) {
		return "running", row.TargetSession, nil
	}
	return "pending", row.TargetSession, nil
}

// lastAssistantText returns the most recent assistant message's text for a
// session (best-effort), used to synthesize a completion reply when an asked
// agent finished its work but didn't call reply itself.
func (d *Daemon) lastAssistantText(sid string) string {
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return ""
	}
	st.RLock()
	defer st.RUnlock()
	for i := len(st.Messages) - 1; i >= 0; i-- {
		m := st.Messages[i]
		if m.Role != "assistant" {
			continue
		}
		if txt := strings.TrimSpace(m.Content); txt != "" {
			return txt
		}
	}
	return ""
}

// AttachFile builds a durable, downloadable reference to a file in a session's
// workdir. Defaults to the caller's own session; an explicit target session must
// belong to the SAME workspace (owner == caller) — that is the isolation bound.
// The path is workdir-scoped (traversal is rejected), so a reference can never
// point outside the workspace's own working directory.
func (d *Daemon) AttachFile(ctx context.Context, callerUser, callerApp, callerSession, targetApp, targetSession, path, name string) (harness.FileRef, error) {
	if callerUser == "" {
		return harness.FileRef{}, fmt.Errorf("caller identity required")
	}
	if targetSession == "" {
		targetSession, targetApp = callerSession, callerApp
	}
	if targetSession == "" {
		return harness.FileRef{}, fmt.Errorf("no session to attach from")
	}
	// Owner + workdir of the target session; enforce same-workspace.
	st, err := d.sessionStore.State(targetSession)
	if err != nil {
		return harness.FileRef{}, fmt.Errorf("load session: %w", err)
	}
	st.RLock()
	owner, app, wd, first := st.UserID, st.AppID, st.Workdir, st.FirstSeq
	st.RUnlock()
	if first == 0 {
		return harness.FileRef{}, fmt.Errorf("session %q not found", targetSession)
	}
	if !agentMsgIsolationOK(callerUser, owner) {
		return harness.FileRef{}, fmt.Errorf("that session belongs to a different workspace")
	}
	if wd == "" {
		return harness.FileRef{}, fmt.Errorf("session has no workspace")
	}
	if app != "" {
		targetApp = app
	}
	// Workdir-scoped: reject traversal / daemon-internal paths, resolve to abs.
	rel := strings.TrimSpace(path)
	if isShadowRel(rel) {
		return harness.FileRef{}, fmt.Errorf("path is daemon-internal")
	}
	abs, err := workdir.NewPolicy(workdir.Options{Root: wd}).Enforce(rel)
	if err != nil {
		return harness.FileRef{}, fmt.Errorf("path not allowed: %w", err)
	}
	fi, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return harness.FileRef{}, fmt.Errorf("no such file in the workspace: %s", rel)
		}
		return harness.FileRef{}, err
	}
	if fi.IsDir() {
		return harness.FileRef{}, fmt.Errorf("path is a directory, not a file")
	}
	nm := strings.TrimSpace(name)
	if nm == "" {
		nm = filepath.Base(abs)
	}
	mt := mime.TypeByExtension(filepath.Ext(abs))
	return harness.FileRef{
		AppID: targetApp, SessionID: targetSession, Path: rel,
		Name: nm, Size: fi.Size(), Mime: mt,
	}, nil
}

// CancelAgent cancels a pending ask by its message_id: aborts the target
// session's current turn (if running) and drops the correlation, so the asker
// stops waiting. Workspace-isolated: only the principal that asked can cancel.
func (d *Daemon) CancelAgent(ctx context.Context, callerUser, messageID string) (status string, err error) {
	if messageID == "" {
		return "", fmt.Errorf("message_id required")
	}
	if d.gdb == nil {
		return "", fmt.Errorf("status store unavailable")
	}
	var row models.AgentMsgCorrelation
	if ferr := d.gdb.WithContext(ctx).First(&row, "message_id = ?", messageID).Error; ferr != nil {
		return "already_done", nil // nothing pending → already answered/failed
	}
	if !agentMsgIsolationOK(callerUser, row.Principal) {
		return "", fmt.Errorf("not your message")
	}
	aborted := false
	if row.TargetSession != "" && d.sessionRunner != nil {
		aborted = d.sessionRunner.Abort(row.TargetSession)
	}
	d.gdb.WithContext(ctx).Delete(&models.AgentMsgCorrelation{}, "message_id = ?", messageID)
	if aborted {
		return "cancelled", nil
	}
	return "cleared", nil // correlation dropped; target wasn't mid-turn
}

// wakeJWT resolves a DURABLE gateway token for running a woken/launched turn:
// it mints one from the user's persisted background refresh token
// (accessTokenForUser, survives restarts and needs no in-memory state), and only
// falls back to an ephemeral hint token if that isn't available. This is what
// keeps inter-agent wakes from failing with "gateway mode requires UserJWT"
// after a daemon restart.
func (d *Daemon) wakeJWT(ctx context.Context, userID, hint string) string {
	if userID != "" && userID != "anonymous" {
		if tok, err := d.accessTokenForUser(ctx, userID); err == nil && tok != "" {
			return tok
		}
	}
	return hint
}

// onSessionTurnEnded is wired as the runner's turnEndedHook. When a session that
// was asked/launched by another agent goes idle without having replied itself,
// this closes the loop so the asker is never left hanging:
//   - turn errored  → deliver a failure notice.
//   - turn clean    → the agent did the work but didn't call reply; synthesize a
//     completion reply from its last assistant message so the asker gets the
//     result. (If it DID call reply, the correlation is already gone → no-op.)
func (d *Daemon) onSessionTurnEnded(sessionID, appID, userID, userJWT string, turnErr error) {
	if turnErr == nil {
		d.titleSessionAfterTurn(sessionID, userJWT)
	}
	if d.gdb == nil || sessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if turnErr == nil {
		d.whatsappReplyAfterTurn(ctx, sessionID)
		d.telegramReplyAfterTurn(ctx, sessionID)
		d.metaReplyAfterTurn(ctx, sessionID)
		d.answerLateMessages(ctx, sessionID, appID, userID, userJWT)
		for _, hook := range afterTurnHooks {
			hook(d, ctx, sessionID, appID, userID, userJWT)
		}
	}
	d.turnFinished(ctx, sessionID, appID, userID, userJWT, turnErr)
	d.channelMirrorMemberReplyAfter(ctx, sessionID, !errors.Is(turnErr, errTurnAborted))
	d.channelRelayMemberFailure(ctx, sessionID, turnErr)
	d.channelMemberDone(ctx, sessionID)
	var rows []models.AgentMsgCorrelation
	if persistdb.Absent(d.gdb, "agent_msg_correlations", "target_session", sessionID) {
		return
	}
	if err := d.gdb.WithContext(ctx).
		Where("target_session = ?", sessionID).Find(&rows).Error; err != nil || len(rows) == 0 {
		return
	}
	for _, row := range rows {
		// Isolation: only ever notify within the same principal.
		if !agentMsgIsolationOK(userID, row.Principal) {
			continue
		}
		if member, ok := d.channelAskOf(ctx, row); ok {
			d.channelAskUnanswered(ctx, row, member)
			continue
		}
		originOwner, originApp, oerr := d.sessionOwnerApp(row.OriginSession)
		if oerr != nil || originOwner != row.Principal {
			continue
		}
		var framed string
		if turnErr != nil {
			framed = fmt.Sprintf("[task failed] the agent you asked (session %s) ended with an error: %s",
				sessionID, turnErr.Error())
		} else {
			// Success but no explicit reply: hand back what the agent produced.
			result := d.lastAssistantText(sessionID)
			if result == "" {
				result = "(the agent finished without a message)"
			}
			framed = result
		}
		author := &sessionstore.AgentAuthor{
			Type:      "agent",
			Handle:    "@" + row.TargetApp,
			App:       row.TargetApp,
			Kind:      "agent_reply",
			MessageID: uuid.NewString(),
			InReplyTo: row.MessageID,
			Thread:    row.OriginSession,
			Session:   row.TargetSession,
		}
		if d.sessionRunner != nil && d.sessionRunner.IsRunning(row.OriginSession) {
			_ = d.enqueueMidTurnInjectAuthored(row.OriginSession, originApp, originOwner, author.MessageID, framed, 0, author)
		} else {
			ctxA, cancelA := appendCtx(context.Background())
			seq, aerr := d.sessionStore.AppendDurable(ctxA, sessionstore.Event{
				Type:      sessionstore.EventUserMessage,
				SessionID: row.OriginSession,
				AppID:     originApp,
				UserID:    originOwner,
				Message: &sessionstore.MessagePayload{
					Role:    "user",
					Content: framed,
					Extra:   map[string]any{sessionstore.AgentAuthorExtraKey: author},
				},
			})
			cancelA()
			if aerr == nil && d.sessionRunner != nil {
				// Durable JWT (minted from the asker's refresh token) so the woken
				// turn reaches the gateway even after a restart; the ending turn's
				// token is only a fallback.
				d.runTurnAsyncMsg(row.OriginSession, originApp, originOwner, d.wakeJWT(ctx, originOwner, userJWT), "", "", "", author.MessageID, "", seq)
			}
		}
		// One-shot: the ask is resolved (as a failure) — drop the correlation.
		d.gdb.WithContext(ctx).Delete(&models.AgentMsgCorrelation{}, "message_id = ?", row.MessageID)
	}
}

// agentMessengerBridge adapts the Daemon's AskAgent/ReplyToAgent to the
// harness.AgentMessenger interface the tool dispatcher calls.
type agentMessengerBridge struct{ d *Daemon }

func (b agentMessengerBridge) Ask(ctx context.Context, callerUser, callerApp, callerAgent, callerSession, callerJWT, targetApp, targetAgent, targetSession, question string, hops int, newSession bool) (string, string, string, error) {
	return b.d.AskAgent(ctx, callerUser, callerApp, callerAgent, callerSession, callerJWT,
		agentMsgTarget{app: targetApp, agent: targetAgent, session: targetSession}, question, hops, newSession)
}

func (b agentMessengerBridge) Reply(ctx context.Context, replierUser, replierApp, replierAgent, inReplyTo, answer string) (string, error) {
	return b.d.ReplyToAgent(ctx, replierUser, replierApp, replierAgent, inReplyTo, answer)
}

func (b agentMessengerBridge) Check(ctx context.Context, callerUser, messageID string) (string, string, error) {
	return b.d.CheckAgent(ctx, callerUser, messageID)
}

func (b agentMessengerBridge) ListSessions(ctx context.Context, callerUser, callerSession, targetApp string) ([]harness.AgentSessionInfo, error) {
	rows, err := b.d.ListAgentSessions(ctx, callerUser, callerSession, targetApp)
	if err != nil {
		return nil, err
	}
	out := make([]harness.AgentSessionInfo, len(rows))
	for i, r := range rows {
		out[i] = harness.AgentSessionInfo{SessionID: r.SessionID, Title: r.Title, Running: r.Running, UpdatedAt: r.UpdatedAt}
	}
	return out, nil
}

func (b agentMessengerBridge) Cancel(ctx context.Context, callerUser, messageID string) (string, error) {
	return b.d.CancelAgent(ctx, callerUser, messageID)
}

func (b agentMessengerBridge) AttachFile(ctx context.Context, callerUser, callerApp, callerSession, targetApp, targetSession, path, name string) (harness.FileRef, error) {
	return b.d.AttachFile(ctx, callerUser, callerApp, callerSession, targetApp, targetSession, path, name)
}

func (b agentMessengerBridge) ListAgents(ctx context.Context, callerUser, callerApp string) ([]harness.AgentDirectoryEntry, error) {
	rows, err := b.d.ListAgents(ctx, callerUser, callerApp)
	if err != nil {
		return nil, err
	}
	out := make([]harness.AgentDirectoryEntry, len(rows))
	for i, r := range rows {
		out[i] = harness.AgentDirectoryEntry{AppID: r.AppID, Name: r.Name, Description: r.Description}
	}
	return out, nil
}

func (d *Daemon) agentMsgTimeout() time.Duration {
	if d.cfg == nil {
		return 0
	}
	return d.cfg.Runtime.AgentMessageTimeout
}

// agentMsgHopsLeft is the hop budget of an ask from callerSession. A session
// that is itself working on an agent's request inherits that request's
// remaining budget, so a chain A→B→A→… shrinks at every hop. Otherwise the
// chain starts with the configured budget; -1 means unbounded.
func (d *Daemon) agentMsgHopsLeft(ctx context.Context, callerSession string) int {
	max := 0
	if d.cfg != nil {
		max = d.cfg.Runtime.AgentMessageMaxHops
	}
	if max <= 0 {
		return -1
	}
	if d.gdb == nil {
		return max
	}
	var row models.AgentMsgCorrelation
	if err := d.gdb.WithContext(ctx).Where("target_session = ?", callerSession).
		Order("hops ASC").First(&row).Error; err == nil && row.Hops < max {
		return row.Hops
	}
	return max
}
