package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/contextcompact"
	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/contextsvc"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/workdir"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

const turnSafetyCutoff = 5 * time.Minute

type sessionSummary struct {
	SessionID      string `json:"session_id"`
	AppID          string `json:"app_id"`
	UserID         string `json:"user_id"`
	Title          string `json:"title,omitempty"`
	LastSeq        uint64 `json:"last_seq"`
	EventCount     uint64 `json:"event_count"`
	StartedAt      string `json:"started_at,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	Workspace      string `json:"workspace,omitempty"`
	Workdir        string `json:"workdir,omitempty"`
	WorkspaceAppID string `json:"workspace_app_id,omitempty"`
	Closed         bool   `json:"closed,omitempty"`
	Interrupted    bool   `json:"interrupted,omitempty"`
	TurnActive     bool   `json:"turn_active,omitempty"`
	Preview        string `json:"preview,omitempty"`
	Origin         string `json:"origin,omitempty"`
}

func (d *Daemon) listSessions(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	userID := userIDOf(r.Context())
	limit := parseIntQuery(r, "limit", 50)
	offset := parseIntQuery(r, "offset", 0)

	summaries, err := d.walkSessionMeta(appID, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	// Scope to a target app when asked: an assistant that edits apps runs under
	// one app id ("builder-assistant") but each session edits a DIFFERENT app's
	// bundle (workspace_app_id). Without this, history mixes every app the user
	// ever built. userID is already enforced per-summary in readSessionSummary
	// (multi-tenant safe); this narrows further to the app (draft) in view.
	summaries = filterByWorkspaceApp(summaries, strings.TrimSpace(r.URL.Query().Get("workspace_app_id")))
	summaries = d.hideRetiredChannelSessions(r.Context(), summaries)
	summaries = d.filterByIdentity(r.Context(), summaries, appID, userID, r.URL.Query().Get("identity"))
	d.markSessionOrigins(r.Context(), summaries)
	if r.URL.Query().Get("direct") == "1" {
		summaries = onlyDirectSessions(summaries)
	}
	sort.Slice(summaries, func(i, j int) bool {
		return summaries[i].UpdatedAt > summaries[j].UpdatedAt
	})
	total := len(summaries)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	page := summaries[offset:end]
	if d.sessionRunner != nil {
		for i := range page {
			page[i].TurnActive = d.sessionRunner.IsRunning(page[i].SessionID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": page,
		"total":    total,
		"limit":    limit,
		"offset":   offset,
	})
}

func (d *Daemon) searchSessions(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	if q == "" {
		writeJSON(w, http.StatusOK, map[string]any{"sessions": []sessionSummary{}, "total": 0})
		return
	}
	appID := chi.URLParam(r, "app_id")
	userID := userIDOf(r.Context())
	summaries, err := d.walkSessionMeta(appID, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "search_failed", err.Error())
		return
	}
	summaries = filterByWorkspaceApp(summaries, strings.TrimSpace(r.URL.Query().Get("workspace_app_id")))
	summaries = d.hideRetiredChannelSessions(r.Context(), summaries)
	summaries = d.filterByIdentity(r.Context(), summaries, appID, userID, r.URL.Query().Get("identity"))
	d.markSessionOrigins(r.Context(), summaries)
	if r.URL.Query().Get("direct") == "1" {
		summaries = onlyDirectSessions(summaries)
	}
	out := summaries[:0]
	for _, s := range summaries {
		if strings.Contains(strings.ToLower(s.Title), q) ||
			strings.Contains(strings.ToLower(s.SessionID), q) {
			out = append(out, s)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out, "total": len(out)})
}

type createSessionRequest struct {
	Quotes    []quoteRef `json:"quotes,omitempty"`
	Identity  string     `json:"identity,omitempty"`
	Title     string     `json:"title,omitempty"`
	Workspace string     `json:"workspace,omitempty"`
	Workdir   string     `json:"workdir,omitempty"`
	// ThreadOf opens a thread of a channel session: the new session shares the
	// parent's workdir, resolved server-side after an ownership check, so the
	// client never supplies a path.
	ThreadOf string `json:"thread_of,omitempty"`
	// ContinueHandle, with ThreadOf, is the member whose message the thread is
	// opened on: the thread keeps talking to that member's own session.
	ContinueHandle string `json:"continue_handle,omitempty"`
	// WorkspaceAppID binds this session's workdir to ANOTHER app's own
	// on-disk bundle directory, resolved server-side - the caller supplies
	// only an app id, never an absolute path. Built for the Builder's
	// embedded assistant: its agent edits that app's app.yaml directly.
	// Wins over Workdir when set.
	WorkspaceAppID  string `json:"workspace_app_id,omitempty"`
	SessionID       string `json:"session_id,omitempty"`
	Message         string `json:"message,omitempty"`
	ClientMessageID string `json:"client_message_id,omitempty"`
	Mode            string `json:"mode,omitempty"`
	Skill           string `json:"skill,omitempty"`
	Template        string `json:"template_id,omitempty"`
	EntryAgent      string `json:"entry_agent,omitempty"`
	Context         string `json:"context,omitempty"`
	// ClientContext: per-session context the embedding host app declares about the
	// current visitor/page/app-state. Stamped onto turns via the runner; never
	// persisted. See ctxinject "client_context".
	ClientContext map[string]any         `json:"client_context,omitempty"`
	Focus         *harness.FocusRequest  `json:"focus,omitempty"`
	Model         string                 `json:"model,omitempty"`
	Attachments   []sessionstore.BlobRef `json:"attachments,omitempty"`
	TriggerEvent  map[string]any         `json:"trigger_event,omitempty"`
}

func (d *Daemon) overSessionCap(app *appmgr.RuntimeApp, appID, userID string) (bool, int) {
	if app == nil || app.Definition == nil || app.Definition.Runtime == nil {
		return false, 0
	}
	cap := app.Definition.Runtime.MaxSessionsPerUser
	if cap <= 0 {
		return false, 0
	}
	summaries, err := d.walkSessionMeta(appID, userID)
	if err != nil {
		d.logger.Warn("session cap: could not count sessions",
			slog.String("app", appID), slog.String("err", err.Error()))
		return false, 0
	}
	open := 0
	for _, s := range summaries {
		if !s.Closed {
			open++
		}
	}
	return open >= cap, cap
}

// visitorSessionRequest keeps what a visitor or a project's end user may choose
// when opening a conversation. Paths, threads, identities, models, entry agents
// and trigger events stay the creator's.
func visitorSessionRequest(req createSessionRequest) createSessionRequest {
	return createSessionRequest{
		Title:           req.Title,
		Message:         req.Message,
		ClientMessageID: req.ClientMessageID,
		Mode:            req.Mode,
		Skill:           req.Skill,
		Template:        req.Template,
		ClientContext:   req.ClientContext,
		Attachments:     req.Attachments,
		Quotes:          req.Quotes,
	}
}

type firstMessageFollows struct{}
type trustedWorkdirCtx struct{}

type checkedModelCtx struct{}

// withCheckedModel marks a session request whose model the /v1 surface has
// already checked against the agent's offer; a widget visitor's own choice is
// never restored without it.
func withCheckedModel(ctx context.Context) context.Context {
	return context.WithValue(ctx, checkedModelCtx{}, true)
}

func checkedModelOf(ctx context.Context) bool {
	ok, _ := ctx.Value(checkedModelCtx{}).(bool)
	return ok
}

// visitorModelChoice is the model a visitor's session may start on: the one
// asked for, only when the /v1 surface checked it and the agent offers it.
func (d *Daemon) visitorModelChoice(ctx context.Context, appID, model string) string {
	if model == "" || !checkedModelOf(ctx) || !d.v1ClientModelAllowed(ctx, appID, model) {
		return ""
	}
	return model
}

func withTrustedWorkdir(ctx context.Context) context.Context {
	return context.WithValue(ctx, trustedWorkdirCtx{}, true)
}

func trustedWorkdirOf(ctx context.Context) bool {
	ok, _ := ctx.Value(trustedWorkdirCtx{}).(bool)
	return ok
}

func withFirstMessageFollowing(ctx context.Context) context.Context {
	return context.WithValue(ctx, firstMessageFollows{}, true)
}

func creationNeedsDisk(ctx context.Context) bool {
	follows, _ := ctx.Value(firstMessageFollows{}).(bool)
	return !follows
}

func (d *Daemon) createSession(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	userID := userIDOf(r.Context())

	// Anti-abuse flood net on NEW conversations, keyed by (app + client IP) - so
	// one visitor/bot on a public embed can't spin up unbounded sessions. It runs
	// before any work (no DB, no LLM), one lock-free bucket op. Disabled by
	// default: the limiter is nil unless an operator sets limits.embed_session_rps,
	// and Allow(nil) is always true, so this is a strict no-op until then.
	if !d.embedSessionLimiter.Allow(appID + "|" + clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "rate_limited",
			"Too many new conversations from here right now — wait a moment and try again.")
		return
	}

	if d.appMgr != nil {
		meta, err := d.appMgr.GetApp(r.Context(), appID)
		if err != nil || meta == nil {
			writeError(w, http.StatusNotFound, "app_not_found",
				"app \""+appID+"\" is not installed or not enabled")
			return
		}
		if !d.appRunnable(r.Context(), meta, userID) {
			writeError(w, http.StatusNotFound, "app_not_found",
				"app \""+appID+"\" is not installed or not enabled")
			return
		}
		app, err := d.appMgr.Get(r.Context(), appID)
		if err != nil || app == nil {
			writeError(w, http.StatusNotFound, "app_not_found",
				"app \""+appID+"\" is not installed or not enabled")
			return
		}
		if over, cap := d.overSessionCap(app, appID, userID); over {
			writeError(w, http.StatusConflict, "session_limit_reached",
				fmt.Sprintf("this app allows %d open session(s) per user; close one to start another", cap))
			return
		}
	}

	var req createSessionRequest
	if r.ContentLength > 0 {
		if err := readJSONLenient(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		}
	}
	if e := embedUserOf(r.Context()); e != nil && e.valid() {
		savedWorkdir := req.Workdir
		savedModel := req.Model
		req = visitorSessionRequest(req)
		if savedWorkdir != "" && trustedWorkdirOf(r.Context()) && !d.isolatesAgents() {
			req.Workdir = savedWorkdir
		}
		if m := d.visitorModelChoice(r.Context(), appID, savedModel); m != "" {
			req.Model = m
		}
		if req.Message != "" {
			if !d.visitorMayWrite(r) {
				writeError(w, http.StatusTooManyRequests, "too_many_messages", "too many messages, wait a moment before writing again")
				return
			}
			if d.refuseVisitorMessage(w, r, e) {
				return
			}
			req.Message = customerWords(req.Message)
		}
	}
	if req.SessionID == "" && strings.TrimSpace(req.ThreadOf) == "" && strings.TrimSpace(req.WorkspaceAppID) == "" && d.isChannelApp(r.Context(), appID) {
		if main := d.channelMainSession(appID, userID); main != "" {
			d.reuseChannelMain(w, r, req, main, appID, userID)
			return
		}
	}
	sid := req.SessionID
	if sid == "" {
		sid = uuid.NewString()
		d.sessionStore.Begin(sid)
	} else if owner, _, err := d.sessionOwnerApp(sid); err == nil && owner != "" && owner != userID {
		writeError(w, http.StatusConflict, "session_id_taken", "this session id is already in use")
		return
	}
	if h := strings.TrimSpace(req.Identity); h != "" {
		if err := d.bindSessionIdentity(r.Context(), sid, appID, userID, h, false); err != nil && d.logger != nil {
			d.logger.Warn("session: identity not bound", "session", sid, "identity", h, "err", err.Error())
		}
	}

	var resolvedWD string
	if parent := strings.TrimSpace(req.ThreadOf); parent != "" {
		wd, err := d.threadWorkdir(r.Context(), appID, parent)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_thread", err.Error())
			return
		}
		resolvedWD = wd
	} else if wsAppID := strings.TrimSpace(req.WorkspaceAppID); wsAppID != "" {
		wd, err := d.resolveWorkspaceAppDir(r.Context(), wsAppID, userID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_workspace_app", err.Error())
			return
		}
		resolvedWD = wd
	} else {
		wd, err := d.resolveWorkdir(r.Context(), appID, userID, sid, req.Workdir)
		if err != nil {
			if errors.Is(err, workdir.ErrWorkdirRequired) {
				writeError(w, http.StatusBadRequest, "workdir_required",
					"this app requires a working directory; pass `workdir` when creating the session")
				return
			}
			if errors.Is(err, workdir.ErrWorkdirOutsideUserArea) {
				writeError(w, http.StatusForbidden, "workdir_forbidden",
					"on this host a session can only reuse one of your own working directories")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid_workdir", err.Error())
			return
		}
		resolvedWD = wd
	}
	d.seedDocuments(r.Context(), appID, resolvedWD)

	ev := sessionstore.Event{
		Type:      sessionstore.EventSessionStarted,
		SessionID: sid,
		AppID:     appID,
		UserID:    userID,
		Meta: &sessionstore.MetaPayload{
			Title:          req.Title,
			Workspace:      req.Workspace,
			Workdir:        resolvedWD,
			WorkspaceAppID: strings.TrimSpace(req.WorkspaceAppID),
			EntryAgent:     req.EntryAgent,
			ContextExtra:   req.Context,
			Actor:          actorOf(r.Context()),
		},
	}
	firstQuotes := d.resolveQuotes(r.Context(), userID, req.Quotes)
	ctxApp, cancelApp := appendCtx(r.Context())
	defer cancelApp()
	var seq uint64
	var err error
	if creationNeedsDisk(r.Context()) {
		seq, err = d.sessionStore.AppendDurable(ctxApp, ev)
	} else {
		seq, err = d.sessionStore.Append(ctxApp, ev)
	}
	if err != nil {
		writeError(w, appendErrStatus(err), "append_failed", err.Error())
		return
	}
	if err := d.sessionStore.SyncMetaToDisk(sid); err != nil {
		d.logger.Warn("createSession: sync meta failed",
			"sid", sid, "err", err.Error())
	}
	if parent, handle := strings.TrimSpace(req.ThreadOf), strings.TrimPrefix(strings.TrimSpace(req.ContinueHandle), "@"); parent != "" && handle != "" && d.gdb != nil {
		if cerr := d.continueMemberInThread(r.Context(), parent, sid, handle); cerr != nil && d.logger != nil {
			d.logger.Warn("createSession: thread continues a new member session", "sid", sid, "handle", handle, "err", cerr.Error())
		}
	}
	d.baselineWorkspaceAsync(resolvedWD)
	entryPinned := ""
	if req.Model != "" && d.appMgr != nil {
		if def, derr := d.appMgr.GetManifest(r.Context(), appID); derr == nil {
			if agentID, _ := resolveEntryAgent(def, req.EntryAgent); agentID != "" {
				// Freeze ONLY a real gateway window into the session entry, never the
				// app's aspirational brain.context.max_tokens fallback (1M on some
				// apps). If the 1M were frozen here while the gateway was cold, it
				// would win over the gateway's real window forever (EntryModelWindow
				// is first in PickWindow). Pass brainMax=0 so a cold lookup freezes
				// nothing and each turn re-prefers the live gateway window.
				maxCtx := d.resolveModelWindow(ctxApp, d.resolveGatewayJWT(r), req.Model, 0)
				if _, merr := d.sessionStore.AppendDurable(ctxApp, sessionstore.Event{
					Type:      sessionstore.EventModelChanged,
					SessionID: sid,
					AppID:     appID,
					UserID:    userID,
					Meta: &sessionstore.MetaPayload{
						Model:            req.Model,
						AgentID:          agentID,
						Provider:         d.directVaultProvider(r.Context(), userID, req.Model),
						MaxContextTokens: maxCtx,
					},
				}); merr != nil {
					d.logger.Warn("createSession: model override failed", "sid", sid, "err", merr.Error())
				}
				entryPinned = agentID
			}
		}
	}
	d.applyModelDefaults(ctxApp, userID, appID, sid, entryPinned, d.resolveGatewayJWT(r))
	d.followAppModel(ctxApp, userID, appID, sid, d.resolveGatewayJWT(r))
	d.ensureSessionModelWindow(ctxApp, userID, appID, sid, d.resolveGatewayJWT(r))
	var firstMsgSeq uint64
	var channelRouted bool
	if req.Message != "" && d.isChannelApp(r.Context(), appID) {
		cseq, perr := d.channelPostMsg(r.Context(), sid, req.Message, d.resolveGatewayJWT(r), req.ClientMessageID, req.Skill, firstQuotes...)
		if perr != nil {
			writeError(w, http.StatusBadRequest, "channel_post_failed", perr.Error())
			return
		}
		firstMsgSeq = cseq
		channelRouted = true
	} else if req.Message != "" && d.engine != nil {
		ctxMsg, cancelMsg := appendCtx(r.Context())
		defer cancelMsg()
		mseq, err := d.sessionStore.AppendDurable(ctxMsg, sessionstore.Event{
			Type:      sessionstore.EventUserMessage,
			SessionID: sid,
			AppID:     appID,
			UserID:    userID,
			Message: &sessionstore.MessagePayload{
				Role:            "user",
				Content:         req.Message,
				ClientMessageID: req.ClientMessageID,
				Attachments:     req.Attachments,
				TriggerEvent:    req.TriggerEvent,
				Extra:           quotesExtra(firstQuotes),
			},
		})
		if err != nil {
			writeError(w, appendErrStatus(err), "append_failed", err.Error())
			return
		}
		d.rememberQuotes(r.Context(), sid, userID, firstQuotes)
		firstMsgSeq = mseq
		// Host-app context (embed) for this session's very first turn and beyond.
		if d.sessionRunner != nil && len(req.ClientContext) > 0 {
			d.sessionRunner.SetClientContext(sid, req.ClientContext)
		}
		d.sessionRunner.SetFocus(sid, req.Focus)
		d.runTurnAsync(r.Context(), sid, appID, userID, d.resolveGatewayJWT(r), req.Mode, req.Skill, req.Template)
	} else if initialMode := strings.TrimSpace(req.Mode); initialMode != "" {
		modeLabel := initialMode
		if d.appMgr != nil {
			if def, derr := d.appMgr.GetManifest(r.Context(), appID); derr == nil && def != nil && def.Runtime != nil {
				modeLabel = labelOf(def.Runtime.Modes, initialMode)
			}
		}
		_, _ = d.sessionStore.AppendDurable(ctxApp, sessionstore.Event{
			Type:      sessionstore.EventSystemMessage,
			SessionID: sid,
			AppID:     appID,
			UserID:    userID,
			Message: &sessionstore.MessagePayload{
				Role:    "system",
				Content: "Mode switched to: " + initialMode,
				Extra: map[string]any{
					"source":     "mode_switch",
					"mode_id":    initialMode,
					"mode_label": modeLabel,
					"position":   "append",
				},
			},
		})
	}

	resp := map[string]any{
		"session_id":  sid,
		"app_id":      appID,
		"user_id":     userID,
		"seq":         seq,
		"started_at":  time.Now().UTC().Format(time.RFC3339Nano),
		"title":       req.Title,
		"workspace":   req.Workspace,
		"workdir":     resolvedWD,
		"instance_id": d.envelopeBuilder.InstanceID,
	}
	if channelRouted {
		resp["channel"] = true
	}
	if firstMsgSeq > 0 {
		resp["first_message"] = map[string]any{"seq": firstMsgSeq}
	}
	writeJSON(w, http.StatusCreated, resp)
}

// bundleWorkdirPrefix pins a fixed workdir INSIDE the app's install directory.
//
// An app that ships its own corpus cannot write an absolute path in its
// manifest: it has no idea where it will be installed, and a path that works on
// a laptop is wrong in production. `workdir: "bundle:docs"` says "the docs
// folder I shipped", and only the daemon can turn that into a real path,
// because only it knows where the app landed.
const bundleWorkdirPrefix = "bundle:"

func (d *Daemon) resolveWorkdir(ctx context.Context, appID, userID, sid, userWorkdir string) (string, error) {
	mode := workdir.ModeAuto
	var fixed string
	if d.appMgr != nil {
		if rt, err := d.appMgr.Get(ctx, appID); err == nil && rt != nil && rt.Definition != nil && rt.Definition.Runtime != nil {
			mode = workdir.NormalizeMode(string(rt.Definition.Runtime.WorkdirMode))
			fixed = rt.Definition.Runtime.Workdir
			if rel, ok := strings.CutPrefix(fixed, bundleWorkdirPrefix); ok {
				if rt.BundleDir == "" {
					return "", fmt.Errorf("workdir %q needs an installed bundle, app %q has none", fixed, appID)
				}
				fixed = filepath.Join(rt.BundleDir, filepath.FromSlash(strings.TrimPrefix(rel, "/")))
			}
		}
	}
	req := workdir.Request{
		Mode:        mode,
		FixedPath:   fixed,
		UserWorkdir: userWorkdir,
		AppID:       appID,
		UserID:      userID,
		SessionID:   sid,
		OwnAreaOnly: d.isolatesAgents() && !callerIsAdmin(ctx),
	}
	if strings.TrimSpace(userWorkdir) == "" && mode == workdir.ModeAuto && d.appMgr != nil && d.appIsChannel(ctx, appID) {
		req.Shared = true
		if !workdir.HasSharedFolder(req) {
			req.AdoptFrom = d.oldestSessionWorkdir(appID, userID)
		}
	}
	return workdir.Resolve(req)
}

func (d *Daemon) oldestSessionWorkdir(appID, userID string) string {
	summaries, err := d.walkSessionMeta(appID, userID)
	if err != nil {
		return ""
	}
	oldest := ""
	var at string
	for _, s := range summaries {
		if s.AppID != appID || s.Workdir == "" {
			continue
		}
		if oldest == "" || (s.StartedAt != "" && s.StartedAt < at) {
			oldest, at = s.Workdir, s.StartedAt
		}
	}
	return oldest
}

// resolveWorkspaceAppDir binds a session to a DIFFERENT app's own on-disk
// bundle directory - the Builder assistant's escape hatch to edit that app's
// files with bash/filesystem tools that are not its own.
//
// `RunnableByCaller` (used for the app being launched, elsewhere in this
// file) is the wrong bar here: it fails open for any non-debug app, so any
// signed-in user on a shared instance could point their own assistant
// session's bash at somebody else's published app. This always requires
// actual ownership, independent of the target app's visibility.
func (d *Daemon) resolveWorkspaceAppDir(ctx context.Context, wsAppID, userID string) (string, error) {
	if d.appMgr == nil {
		return "", fmt.Errorf("app manager unavailable")
	}
	meta, err := d.appMgr.GetApp(ctx, wsAppID)
	if err != nil || meta == nil || userID == "" || meta.OwnerUserID != userID {
		return "", fmt.Errorf("app %q is not installed or not yours", wsAppID)
	}
	rt, err := d.appMgr.Get(ctx, wsAppID)
	if err != nil || rt == nil || rt.BundleDir == "" {
		return "", fmt.Errorf("app %q has no on-disk bundle", wsAppID)
	}
	return rt.BundleDir, nil
}

func (d *Daemon) getSession(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	state, err := d.requireReadableSession(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	// The user opens a conversation whose card the daemon lost on restart: the
	// agent asks it again, live.
	safego.Go("server.reaskOrphanQuestion", func() {
		d.reaskOrphanQuestion(context.WithoutCancel(r.Context()), sid, userIDOf(r.Context()), d.resolveGatewayJWT(r))
	})
	state.RLock()
	defer state.RUnlock()

	parentID, agentID, runID := parseSubSessionID(sid)

	// The web client's mid-turn-resume check (chat.old.ts's `backendIsActive`)
	// reads this key expecting it from every getSession response - it was
	// missing here (present only on the sessions LIST endpoint, api_sessions.go
	// ~line 78), so that check was permanently dead and reopening a session
	// had no server-truth fallback for "is a turn genuinely still running"
	// beyond a single transient, socket-only join event.
	isActive := d.sessionRunner != nil && d.sessionRunner.IsRunning(sid)

	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":       state.SessionID,
		"app_id":           state.AppID,
		"user_id":          state.UserID,
		"title":            state.Title,
		"workspace":        state.Workspace,
		"workdir":          state.Workdir,
		"workspace_app_id": state.WorkspaceAppID,
		"first_seq":        state.FirstSeq,
		"last_seq":         state.LastSeq,
		"event_count":      state.EventCount,
		"message_count":    len(state.Messages),
		"started_at":       isoNano(state.StartedAtNano),
		"ended_at":         isoNano(state.EndedAtNano),
		"closed":           state.Closed,
		"interrupted":      state.Interrupted,
		"is_active":        isActive,
		"turn_count":       state.TurnCount,
		"tokens_in":        state.TokensIn,
		"tokens_out":       state.TokensOut,
		"usd_total":        state.UsdTotal,
		"partial":          state.Partial,
		"active_mode":      state.ActiveMode,
		"reasoning_effort": state.ReasoningEffort,
		"instance_id":      d.envelopeBuilder.InstanceID,
		"parent_id":        parentID,
		"agent_id":         agentID,
		"run_id":           runID,
		"is_subagent":      parentID != "",
		"context":          d.sessionContextPayload(r, state.Snapshot()),
	})
}

// sessionContextPayload is what the context panel reads on binding. The client
// used to look for it and never find it, so a freshly opened session showed
// nothing until a socket event happened to arrive.
func (d *Daemon) sessionContextPayload(r *http.Request, snap sessionstore.SessionSnapshot) map[string]any {
	brain := d.sessionWindowBrain(snap)
	// The gateway is authoritative for a model's real window. The app's
	// brain.context.max_tokens is only an aspirational fallback (some apps
	// declare 1M) — it must NEVER mask the gateway's real value. So always look
	// up the gateway window (warming the catalogue with this request's bearer,
	// the one place that can) and pass it into Resolve, where PickWindow orders
	// it ahead of the app fallback. Without this the 1M fallback made
	// WindowKnown=true, the warm was skipped, and the UI showed 1M for a 256K
	// model.
	gw := 0
	if brain.Model != "" {
		if bearer := d.resolveGatewayJWT(r); bearer != "" {
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			gw = d.resolveModelWindow(ctx, bearer, brain.Model, 0)
		} else {
			gw = d.gatewayModelWindow(brain.Model)
		}
	}
	view := contextsvc.ResolveWithRuntimeAndGateway(snap, brain, 0, gw)
	thr := d.sessionCompactionThreshold(snap)
	out := map[string]any{
		"total_estimated_tokens": view.TokensUsed,
		"system_prompt_tokens":   snap.ContextSystemTokens,
		"tools_schema_tokens":    snap.ContextToolsTokens,
		"message_history_tokens": snap.ContextMessageTokens,
		"effective_max":          view.MaxTokens,
		"max_tokens":             view.Window,
		"output_reserved":        view.OutputReserved,
		"window_known":           view.WindowKnown,
		"pressure":               view.Pressure,
		"available":              view.Remaining,
		"threshold":              thr,
		"compact_at":             contextsvc.CompactionTriggerPoint(view.MaxTokens, thr),
		"source":                 sessionstore.TokenSourceExact,
	}
	if b := d.contextBreakdown(r, snap); b != nil {
		out["breakdown"] = b
	}
	return out
}

// contextBreakdown is what a session's context is made of, as the caller may see it: the tool list names the tools,
// which a visitor, or anyone when the app hides its work, never sees.
func (d *Daemon) contextBreakdown(r *http.Request, snap sessionstore.SessionSnapshot) *contextsvc.Breakdown {
	var b contextsvc.Breakdown
	if v, ok := d.contextTracker.Get(snap.SessionID); ok && v.Breakdown != nil {
		b = *v.Breakdown
	} else if snap.ContextBreakdown != nil {
		b.ContextBreakdown = *snap.ContextBreakdown
	} else {
		return nil
	}
	if embedUserOf(r.Context()) != nil || d.appHidesWork(snap.AppID) {
		b.ToolList = nil
	}
	return &b
}

func parseSubSessionID(sid string) (parentID, agentID, runID string) {
	const marker = "::agent::"
	idx := strings.Index(sid, marker)
	if idx < 0 {
		return "", "", ""
	}
	parentID = sid[:idx]
	rest := sid[idx+len(marker):]
	if h := strings.Index(rest, "#"); h >= 0 {
		agentID = rest[:h]
		runID = rest[h+1:]
	} else {
		agentID = rest
	}
	return
}

func (d *Daemon) deleteSession(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	state, err := d.requireOwnedSession(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if d.lifecycle != nil {
		snap := state.Snapshot()
		d.lifecycle.FireLifecycle(r.Context(), schema.HookEventSessionEnd, snap.AppID, sid, snap.UserID)
	}
	if err := d.eraseSession(r.Context(), chi.URLParam(r, "app_id"), sid); err != nil {
		if errors.Is(err, errStillSaving) {
			writeError(w, http.StatusServiceUnavailable, "delete_failed", err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "delete_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session_id": sid, "deleted": true})
}

var errStillSaving = errors.New("the conversation's last messages are still being saved; retry the delete")

// eraseSession removes a conversation and the conversations of its
// sub-agents, from disk and from memory, once the events already queued for
// them are written.
func (d *Daemon) eraseSession(ctx context.Context, appID, sid string) error {
	for _, s := range d.sessionFamily(sid) {
		d.sessionStore.Erase(s)
		if err := d.sessionStore.FlushSession(ctx, s); err != nil {
			d.sessionStore.Unerase(s)
			return errStillSaving
		}
		d.sessionStore.DropFD(s)
		d.sessionStore.Drop(s)
		if d.sessionRunner != nil {
			d.sessionRunner.Forget(s)
		}
		d.ctxParts.Delete(s)
		if d.contextTracker != nil {
			d.contextTracker.Delete(s)
		}
		if d.recall != nil {
			d.recall.forget(s)
		}
		if bc, ok := d.engine.(interface{ CleanupBehaviorSession(appID, sid string) }); ok {
			bc.CleanupBehaviorSession(appID, s)
		}
		if err := removeSessionDir(d.sessionPaths.SessionDir(s)); err != nil {
			return err
		}
	}
	return nil
}

// removeSessionDir deletes a conversation's directory once nothing of the conversation is kept in memory. A write that
// was already under way when the conversation was forgotten can still create a file while the tree is being removed
// ("unlinkat …: directory not empty"): the removal is tried again until it holds, a few times at most.
func removeSessionDir(dir string) error {
	var err error
	for range 5 {
		if err = os.RemoveAll(dir); err == nil {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return err
}

// eraseUserSessions erases every conversation of a user, in every app.
func (d *Daemon) eraseUserSessions(ctx context.Context, user string) error {
	if user == "" || d.sessionStore == nil {
		return nil
	}
	sessions := d.sessionStore.LoadedSessionsOf(user)
	for _, path := range sessionstore.MetaIndexOf(d.sessionPaths.Root).Files(user) {
		if m, err := sessionstore.ReadMeta(path); err == nil && m != nil && m.UserID == user {
			sessions[m.SessionID] = m.AppID
		}
	}
	var errs []error
	for sid, app := range sessions {
		if _, _, isSub := sessionstore.SubAgentSession(sid); !isSub && d.lifecycle != nil {
			d.lifecycle.FireLifecycle(ctx, schema.HookEventSessionEnd, app, sid, user)
		}
		if err := d.eraseSession(ctx, app, sid); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// sessionFamily returns the sessions of sid's sub-agents, deepest first, then
// sid itself.
func (d *Daemon) sessionFamily(sid string) []string {
	seen := map[string]bool{sid: true}
	order := []string{sid}
	for i := 0; i < len(order); i++ {
		st, err := d.sessionStore.State(order[i])
		if err != nil {
			continue
		}
		st.RLock()
		for _, c := range st.Children {
			if c.ChildSessionID != "" && !seen[c.ChildSessionID] {
				seen[c.ChildSessionID] = true
				order = append(order, c.ChildSessionID)
			}
		}
		st.RUnlock()
	}
	slices.Reverse(order)
	return order
}

func (d *Daemon) getHistory(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	state, err := d.requireReadableSession(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	jres, err := sessionstore.ReadJSONL(d.sessionPaths.EventsFile(sid), sessionstore.JSONLBestEffort, "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "read_failed", err.Error())
		return
	}
	limit := parseIntQuery(r, "events_limit", 0)
	snap, _, _ := sessionstore.ReadSnapshot(d.sessionPaths.SessionDir(sid))
	visible := filterClientHidden(jres.Events)
	transcript := sessionstore.ClientMessages(sessionstore.TranscriptFromParts(snap, visible))
	if e := embedUserOf(r.Context()); e != nil && e.valid() {
		visible, transcript = visitorView(visible, transcript)
	}
	opts := sessionstore.ViewOptions{
		IncludePayload: true,
		MaxEvents:      limit,
		InstanceID:     d.envelopeBuilder.InstanceID,
	}
	if snap != nil {
		opts.SnapshotCutoff = snap.CutoffSeq
	}
	// before_seq (backward: "give me a page ending near X", 0 = most recent)
	// and since_seq (forward: "everything after X") are distinct pagination
	// directions the client never sends together - see chat.old.ts's
	// _loadHistory / loadMoreHistory (before_seq) vs _backfillSince
	// (since_seq). Presence of the query key selects the mode; before_seq=0
	// is itself a meaningful request (the sentinel for "from the end"), so
	// this checks whether the key was sent at all, not whether it's zero.
	if v := r.URL.Query().Get("before_seq"); v != "" {
		beforeSeq, _ := strconv.ParseUint(v, 10, 64)
		opts.Backward = true
		opts.BeforeSeq = beforeSeq
	} else {
		opts.StartSeq = parseUint64Query(r, "since_seq", 0)
	}
	resp := sessionstore.BuildHistory(state, transcript, visible, opts)
	d.logger.Info("getHistory",
		"sid", sid, "backward", opts.Backward, "before_seq", opts.BeforeSeq, "since_seq", opts.StartSeq,
		"events_limit", limit, "events_on_disk", len(visible), "events_returned", len(resp.Events),
		"messages_on_disk", len(transcript), "last_seq", resp.LastSeq, "has_more_back", resp.EventsHasMoreBack)
	writeJSON(w, http.StatusOK, resp)
}

func (d *Daemon) getEvents(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	if _, err := d.requireReadableSession(r.Context(), sid); err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	jres, err := sessionstore.ReadJSONL(d.sessionPaths.EventsFile(sid), sessionstore.JSONLBestEffort, "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "read_failed", err.Error())
		return
	}
	since := parseUint64Query(r, "since", 0)
	limit := parseIntQuery(r, "limit", 0)
	visible := filterClientHidden(jres.Events)
	if e := embedUserOf(r.Context()); e != nil && e.valid() {
		visible, _ = visitorView(visible, nil)
	}
	resp := sessionstore.BuildEvents(visible, sessionstore.ViewOptions{
		IncludePayload: true,
		StartSeq:       since,
		MaxEvents:      limit,
	})
	writeJSON(w, http.StatusOK, resp)
}

func filterClientHidden(events []sessionstore.Event) []sessionstore.Event {
	workHidden := sessionstore.WorkHidden
	changed := false
	for i := range events {
		if events[i].Type == sessionstore.EventSystemMessage || events[i].HiddenFromClient() || (workHidden != nil && events[i].AppID != "" && workHidden(events[i].AppID)) {
			changed = true
			break
		}
	}
	if !changed {
		return events
	}
	out := make([]sessionstore.Event, 0, len(events))
	for i := range events {
		if view, ok := events[i].ClientView(); ok {
			out = append(out, view)
		}
	}
	return out
}

func sanitizeMessagesWithoutWork(msgs []sessionstore.Message, filterText bool) []sessionstore.Message {
	out := make([]sessionstore.Message, 0, len(msgs))
	for i := range msgs {
		m := msgs[i]
		if m.Role == "tool" {
			continue
		}
		m.Reasoning = ""
		m.ToolCallIDs = nil
		if m.Role == "assistant" && filterText && m.Content != "" {
			m.Content = withoutInternals(m.Content)
		}
		out = append(out, m)
	}
	return out
}

func (d *Daemon) getState(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	state, err := d.requireOwnedSession(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	snap := state.Snapshot()
	snap.Messages = sessionstore.ClientMessages(snap.Messages)
	isVisitor := false
	if e := embedUserOf(r.Context()); e != nil && e.valid() {
		isVisitor = true
		snap.ContextExtra = ""
		snap.Workdir = ""
		_, snap.Messages = visitorView(nil, snap.Messages)
	}
	if d.appHidesWork(snap.AppID) {
		snap.Messages = sanitizeMessagesWithoutWork(snap.Messages, isVisitor)
		snap.ToolCalls = nil
		snap.Approvals = nil
		snap.Memory = nil
		snap.Facts = nil
		snap.AllowedSignatures = nil
		snap.Goal = ""
		snap.Todos = nil
		snap.Children = nil
		snap.BackgroundTasks = nil
		snap.Errors = nil
		snap.Compactions = nil
		snap.ContextCompaction = nil
		snap.ContextCompactions = 0
		snap.PreparedSummary = nil
		snap.SummarySegments = nil
		snap.Recalls = nil
		snap.TreeNodes = nil
		snap.ContextExtra = ""
	}
	writeJSON(w, http.StatusOK, snap)
}

func (d *Daemon) getMemory(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	state, err := d.requireOwnedSession(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	state.RLock()
	appID := state.AppID
	mem := make(map[string]string, len(state.Memory))
	for k, v := range state.Memory {
		mem[k] = v
	}
	facts := append([]string(nil), state.Facts...)
	goal := state.Goal
	state.RUnlock()
	if d.appHidesWork(appID) || (embedUserOf(r.Context()) != nil && embedUserOf(r.Context()).valid()) {
		writeJSON(w, http.StatusOK, map[string]any{
			"session_id":     sid,
			"memory":         map[string]string{},
			"semantic_facts": []string{},
			"goal":           "",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":     sid,
		"memory":         mem,
		"semantic_facts": facts,
		"goal":           goal,
	})
}

func (d *Daemon) getAgents(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	state, err := d.requireOwnedSession(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	state.RLock()
	appID := state.AppID
	children := append([]sessionstore.ChildAgent(nil), state.Children...)
	state.RUnlock()
	if d.appHidesWork(appID) {
		writeJSON(w, http.StatusOK, map[string]any{
			"session_id": sid,
			"children":   []sessionstore.ChildAgent{},
			"count":      0,
		})
		return
	}
	resp := map[string]any{
		"session_id": sid,
		"children":   children,
		"count":      len(children),
	}
	if d.agents != nil {
		resp["live"] = d.agents.List(sid)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (d *Daemon) getQueue(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	if _, err := d.requireOwnedSession(r.Context(), sid); err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	state, err := d.sessionStore.State(sid)
	if err != nil || state == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"session_id": sid, "queue": []any{}, "size": 0,
		})
		return
	}
	appID := chi.URLParam(r, "app_id")
	d.rehydrateQueue(sid, appID, userIDOf(r.Context()), d.resolveGatewayJWT(r))

	state.RLock()
	rows := append([]sessionstore.QueueEntry(nil), state.Queue...)
	state.RUnlock()
	out := make([]any, 0, len(rows))
	for i := range rows {
		out = append(out, rows[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id": sid,
		"queue":      out,
		"size":       len(out),
	})
}

type postMessageRequest struct {
	Role            string                 `json:"role,omitempty"`
	Content         string                 `json:"content,omitempty"`
	Text            string                 `json:"text,omitempty"`
	Message         string                 `json:"message,omitempty"`
	ToolCallIDs     []string               `json:"tool_call_ids,omitempty"`
	Attachments     []sessionstore.BlobRef `json:"attachments,omitempty"`
	ClientMessageID string                 `json:"client_message_id,omitempty"`
	Mode            string                 `json:"mode,omitempty"`
	Skill           string                 `json:"skill,omitempty"`
	Template        string                 `json:"template_id,omitempty"`
	// MidTurnMode "answer": written while the agent works, the message reaches
	// it at once (photos included) and answers the question it waits on,
	// instead of queuing behind the turn. Asked by a screen with no other way
	// to answer (a guided setup, for instance).
	MidTurnMode string `json:"mid_turn_mode,omitempty"`
	// KeepApprovals: these are not the words of the person, so they answer no question and close no card.
	KeepApprovals bool `json:"keep_approvals,omitempty"`
	// ClientContext: latest host-app context for this session (visitor/page/state).
	ClientContext map[string]any        `json:"client_context,omitempty"`
	Focus         *harness.FocusRequest `json:"focus,omitempty"`
	TriggerEvent  map[string]any        `json:"trigger_event,omitempty"`
	Quotes        []quoteRef            `json:"quotes,omitempty"`
}

func (d *Daemon) postMessage(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	appID := chi.URLParam(r, "app_id")
	state, err := d.requireOwnedSession(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}

	var req postMessageRequest
	if err := readJSONLenient(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	content := req.Content
	if content == "" {
		content = req.Text
	}
	if content == "" {
		content = req.Message
	}
	if content == "" && len(req.Attachments) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "content, text or message required")
		return
	}
	if req.Role == "" || req.Role == "user" {
		leave, ok := d.messages.enter()
		if !ok {
			refuseRestarting(w)
			return
		}
		defer leave()
	}
	if !d.visitorMayWrite(r) {
		writeError(w, http.StatusTooManyRequests, "too_many_messages", "too many messages, wait a moment before writing again")
		return
	}
	ownerHasIt := false
	if e := embedUserOf(r.Context()); e != nil && e.valid() {
		if req.Role != "" && req.Role != "user" {
			writeError(w, http.StatusBadRequest, "bad_request", "role must be user")
			return
		}
		req.ToolCallIDs, req.TriggerEvent = nil, nil
		if d.refuseVisitorMessage(w, r, e) {
			return
		}
		content = customerWords(content)
		d.webCustomerMessage(r.Context(), e, sid)
		if d.deskPaused(r.Context(), sid) {
			ownerHasIt = true
			d.deskHeld(e.Owner, appID, sid, "", content)
		}
	} else if (req.Role == "" || req.Role == "user") && len(req.ToolCallIDs) == 0 && req.TriggerEvent == nil && strings.TrimSpace(content) != "" {
		if owner := userIDOf(r.Context()); d.customerThreadOwner(r.Context(), sid) == owner && owner != "" {
			d.ownerWritesToContact(w, r, owner, sid, strings.TrimSpace(content))
			return
		}
	}
	role := req.Role
	if role == "" {
		role = "user"
	}
	if isScheduledWake(req.TriggerEvent) && d.isChannelMemberSession(sid) {
		if chanApp := d.channelAppForSession(sid); chanApp != "" && d.appInactive(r.Context(), chanApp) {
			writeJSON(w, http.StatusOK, map[string]any{"session_id": sid, "skipped": "channel_archived"})
			return
		}
		content = channelReminderFraming(content)
	}
	if seq, ok := state.SeenClientMessage(req.ClientMessageID); ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"session_id": sid, "seq": seq, "role": role, "idempotent": true,
		})
		return
	}
	ev := sessionstore.Event{
		Type:      sessionstore.EventUserMessage,
		SessionID: sid,
		AppID:     appID,
		UserID:    userIDOf(r.Context()),
		Message: &sessionstore.MessagePayload{
			Role:            role,
			Content:         content,
			ClientMessageID: req.ClientMessageID,
			ToolCallIDs:     req.ToolCallIDs,
			Attachments:     req.Attachments,
			TriggerEvent:    req.TriggerEvent,
		},
	}
	var quotes []quote
	if role == "user" {
		quotes = d.resolveQuotes(r.Context(), userIDOf(r.Context()), req.Quotes)
		ev.Message.Extra = quotesExtra(quotes)
	}
	if role == "user" && content != "" && d.isChannelApp(r.Context(), appID) {
		cseq, perr := d.channelPostMsg(r.Context(), sid, content, d.resolveGatewayJWT(r), req.ClientMessageID, req.Skill, quotes...)
		if perr != nil {
			writeError(w, http.StatusBadRequest, "channel_post_failed", perr.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"session_id": sid, "role": role, "channel": true, "seq": cseq,
			"ts": time.Now().UTC().Format(time.RFC3339Nano),
		})
		return
	}

	isUserTurn := role == "user" && d.engine != nil && appID != "" && d.sessionRunner != nil && !ownerHasIt
	if !isUserTurn {
		ctxApp, cancelApp := appendCtx(r.Context())
		defer cancelApp()
		seq, err := d.sessionStore.AppendDurable(ctxApp, ev)
		if err != nil {
			writeError(w, appendErrStatus(err), "append_failed", err.Error())
			return
		}
		d.touchContext(sid)
		writeJSON(w, http.StatusCreated, map[string]any{
			"session_id": sid,
			"seq":        seq,
			"role":       role,
			"ts":         time.Now().UTC().Format(time.RFC3339Nano),
		})
		return
	}

	d.rememberQuotes(r.Context(), sid, userIDOf(r.Context()), quotes)
	if !d.sessionRunner.IsRunning(sid) && !req.KeepApprovals {
		d.closeOrphanQuestions(r.Context(), appID, sid, userIDOf(r.Context()), content)
	}
	speaker := ""
	if req.TriggerEvent != nil {
		speaker = sessionstore.SpeakerTrigger
	}
	if !d.sessionRunner.IsRunning(sid) && !req.KeepApprovals {
		d.closeParkedApprovals(r.Context(), appID, sid, userIDOf(r.Context()), speaker)
	}
	effectiveMidTurn := d.midTurnMode(r.Context(), appID)
	if req.MidTurnMode != "" {
		effectiveMidTurn = schema.MidTurnMode(req.MidTurnMode).Resolved()
	}
	if req.MidTurnMode == "answer" && d.sessionRunner.IsRunning(sid) {
		uid := userIDOf(r.Context())
		answered := d.answerPendingQuestion(r.Context(), appID, sid, uid, content)
		if !answered || len(req.Attachments) > 0 {
			if ierr := d.enqueueInject(sid, appID, uid, req.ClientMessageID, content, speaker, len(req.Attachments), nil, req.Attachments); ierr != nil {
				writeError(w, appendErrStatus(ierr), "append_failed", ierr.Error())
				return
			}
			d.answerWaitingApprovals(r.Context(), appID, sid, uid, speaker)
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"session_id": sid, "role": role, "status": "delivered", "answered": answered,
			"correlation_id": req.ClientMessageID, "ts": time.Now().UTC().Format(time.RFC3339Nano),
		})
		return
	}
	// A card waits for this message: it is read in the running turn, with its files, whatever the app's mode.
	answersCard := !req.KeepApprovals && d.sessionRunner.IsRunning(sid) && d.approvalWaitsForMessage(r.Context(), appID, sid, speaker)
	if (effectiveMidTurn == schema.MidTurnInject || answersCard) && d.sessionRunner.IsRunning(sid) {
		var files []sessionstore.BlobRef
		if answersCard {
			files = req.Attachments
			if len(req.ClientContext) > 0 {
				d.sessionRunner.SetClientContext(sid, req.ClientContext)
			}
			d.sessionRunner.SetFocus(sid, req.Focus)
		}
		if ierr := d.enqueueInject(sid, appID, userIDOf(r.Context()), req.ClientMessageID, content, speaker, len(req.Attachments), nil, files); ierr != nil {
			writeError(w, appendErrStatus(ierr), "append_failed", ierr.Error())
			return
		}
		if !req.KeepApprovals {
			d.answerWaitingApprovals(r.Context(), appID, sid, userIDOf(r.Context()), speaker)
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"session_id":     sid,
			"role":           role,
			"status":         "queued",
			"correlation_id": req.ClientMessageID,
			"ts":             time.Now().UTC().Format(time.RFC3339Nano),
		})
		return
	}

	persist := func() (uint64, error) {
		if existing, ok := state.SeenClientMessage(req.ClientMessageID); ok && req.ClientMessageID != "" {
			return existing, nil
		}
		ctxA, cancelA := appendCtx(context.Background())
		defer cancelA()
		return d.sessionStore.AppendDurable(ctxA, ev)
	}
	effectiveMode := strings.TrimSpace(req.Mode)
	in := harness.TurnInput{
		AppID:           appID,
		SessionID:       sid,
		UserID:          userIDOf(r.Context()),
		UserJWT:         d.resolveGatewayJWT(r),
		Mode:            effectiveMode,
		Skill:           req.Skill,
		Template:        req.Template,
		ClientMessageID: req.ClientMessageID,
		Message:         content,
		Speaker:         speaker,
		AttachmentCount: len(req.Attachments),
	}
	// Refresh the session's host-app context (embed) before this turn — live: a
	// site that re-declares context (e.g. the visitor navigated) updates it here.
	if len(req.ClientContext) > 0 {
		d.sessionRunner.SetClientContext(sid, req.ClientContext)
	}
	d.sessionRunner.SetFocus(sid, req.Focus)
	queued, depth, seq, serr := d.sessionRunner.SubmitUserTurn(in, persist)
	if serr != nil {
		writeError(w, appendErrStatus(serr), "append_failed", serr.Error())
		return
	}
	if queued {
		if !req.KeepApprovals {
			d.answerWaitingApprovals(r.Context(), appID, sid, userIDOf(r.Context()), speaker)
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"session_id":     sid,
			"role":           role,
			"status":         "queued",
			"correlation_id": req.ClientMessageID,
			"position":       depth,
			"ts":             time.Now().UTC().Format(time.RFC3339Nano),
		})
		return
	}
	d.touchContext(sid)
	writeJSON(w, http.StatusCreated, map[string]any{
		"session_id": sid,
		"seq":        seq,
		"role":       role,
		"ts":         time.Now().UTC().Format(time.RFC3339Nano),
	})
}

func (d *Daemon) runTurnAsync(_ context.Context, sid, appID, userID, userJWT, mode, skill, template string) {
	d.runTurnAsyncMsg(sid, appID, userID, userJWT, mode, skill, template, "", "", 0)
}

func (d *Daemon) runTurnAsyncMsg(sid, appID, userID, userJWT, mode, skill, template, clientMessageID, message string, messageSeq uint64) {
	if d.sessionRunner == nil {
		return
	}
	d.sessionRunner.WakeTurn(harness.TurnInput{
		AppID:           appID,
		SessionID:       sid,
		UserID:          userID,
		UserJWT:         userJWT,
		Mode:            mode,
		Skill:           skill,
		Template:        template,
		ClientMessageID: clientMessageID,
		Message:         message,
		MessageSeq:      messageSeq,
	})
}

func (d *Daemon) cancelAgent(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	runID := chi.URLParam(r, "agent_id")
	if _, err := d.requireOwnedSession(r.Context(), sid); err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if d.agents == nil {
		writeError(w, http.StatusServiceUnavailable, "agents_unavailable", "agent manager not running")
		return
	}
	const reason = "This sub-agent was aborted by the user. Treat its task as intentionally stopped — do not silently retry it; continue without its result or ask the user how to proceed."
	stopped, err := d.agents.CancelWithReason(sid, runID, reason)
	if err != nil {
		writeError(w, http.StatusNotFound, "agent_not_found", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true, "session_id": sid, "agent_id": runID, "cancelled": true, "stopped": stopped,
	})
}

func (d *Daemon) abortTurn(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	appID := chi.URLParam(r, "app_id")
	if _, err := d.requireOwnedSession(r.Context(), sid); err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	seq, stopped, err := d.abortSession(r.Context(), sid, appID, userIDOf(r.Context()))
	if err != nil {
		writeError(w, appendErrStatus(err), "append_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id": sid, "seq": seq, "interrupted": true, "stopped": stopped,
	})
}

func (d *Daemon) abortSession(ctx context.Context, sid, appID, userID string) (uint64, map[string]any, error) {
	turnStopped := d.sessionRunner.Abort(sid)
	agentsStopped := 0
	if d.agents != nil {
		agentsStopped = d.agents.CancelAll(sid)
	}
	bgStopped := 0
	if d.background != nil {
		bgStopped = d.background.CancelAllForSession(sid)
	}

	ctxApp, cancelApp := appendCtx(ctx)
	defer cancelApp()
	seq, err := d.sessionStore.AppendDurable(ctxApp, sessionstore.Event{
		Type:      sessionstore.EventSessionInterrupt,
		SessionID: sid,
		AppID:     appID,
		UserID:    userID,
	})
	stopped := map[string]any{
		"turn":       turnStopped,
		"agents":     agentsStopped,
		"background": bgStopped,
	}
	return seq, stopped, err
}

func (d *Daemon) compactSession(w http.ResponseWriter, r *http.Request) {
	sid := sessionIDParam(r)
	state, err := d.requireOwnedSession(r.Context(), sid)
	if err != nil {
		writeError(w, errStatus(err), errCode(err), err.Error())
		return
	}
	if d.lifecycle != nil {
		snap := state.Snapshot()
		d.lifecycle.FireLifecycle(r.Context(), schema.HookEventPreCompact, snap.AppID, sid, snap.UserID)
	}
	ctxCompacted := false
	if d.compactor != nil {
		snapBefore := state.Snapshot()
		cutoffBefore := uint64(0)
		if snapBefore.ContextCompaction != nil {
			cutoffBefore = snapBefore.ContextCompaction.CutoffSeq
		}
		compactCtx, compactCancel := context.WithTimeout(
			llm.WithUserJWT(context.Background(), d.resolveGatewayJWT(r)),
			10*time.Minute,
		)
		defer compactCancel()
		compactCtx = contextcompact.WithCause(compactCtx, contextcompact.Cause{Reason: contextcompact.CauseRequested})
		if err := d.compactor.CompactSession(compactCtx, sid, "", 0); err != nil {
			writeError(w, http.StatusInternalServerError, "compact_failed", err.Error())
			return
		}
		d.touchContext(sid)
		snapAfter := state.Snapshot()
		cutoffAfter := uint64(0)
		if snapAfter.ContextCompaction != nil {
			cutoffAfter = snapAfter.ContextCompaction.CutoffSeq
		}
		ctxCompacted = cutoffAfter > cutoffBefore
	}

	out := map[string]any{
		"session_id":        sid,
		"context_compacted": ctxCompacted,
	}
	writeJSON(w, http.StatusOK, out)
}

func sessionIDParam(r *http.Request) string {
	s, _ := url.PathUnescape(chi.URLParam(r, "session_id"))
	return s
}

var errSessionNotFound = errors.New("session not found")
var errSessionForbidden = errors.New("session does not belong to this user")

func (d *Daemon) requireOwnedSession(ctx context.Context, sid string) (*sessionstore.SessionState, error) {
	if sid == "" {
		return nil, errSessionNotFound
	}
	state, err := d.sessionStore.State(sid)
	if err != nil {
		return nil, fmt.Errorf("load session: %w", err)
	}
	state.RLock()
	owner := state.UserID
	first := state.FirstSeq
	state.RUnlock()
	if first == 0 && !strings.Contains(sid, "::agent::") {
		return nil, errSessionNotFound
	}
	userID := userIDOf(ctx)
	if d.cfg != nil && d.cfg.Auth.Enabled {
		if userID == "" || userID == "anonymous" || userID != owner {
			return nil, errSessionForbidden
		}
	} else if owner != "" && userID != "" && userID != owner {
		return nil, errSessionForbidden
	}
	return state, nil
}

func errStatus(err error) int {
	switch {
	case errors.Is(err, errSessionNotFound):
		return http.StatusNotFound
	case errors.Is(err, errSessionForbidden):
		return http.StatusForbidden
	}
	return http.StatusInternalServerError
}

func errCode(err error) string {
	switch {
	case errors.Is(err, errSessionNotFound):
		return "session_not_found"
	case errors.Is(err, errSessionForbidden):
		return "forbidden"
	}
	return "internal_error"
}

func isoNano(ns int64) string {
	if ns == 0 {
		return ""
	}
	return time.Unix(0, ns).UTC().Format(time.RFC3339Nano)
}

// filterByWorkspaceApp narrows session summaries to those editing a specific
// target app's bundle. Empty wsAppID is a no-op (normal apps working in their
// own workdir keep the full list). Only sessions whose stored workspace_app_id
// matches are kept — so such an assistant's history shows only the
// sessions for the app currently open, never other apps the user has built.
func filterByWorkspaceApp(summaries []sessionSummary, wsAppID string) []sessionSummary {
	if wsAppID == "" {
		return summaries
	}
	out := summaries[:0]
	for _, s := range summaries {
		if s.WorkspaceAppID == wsAppID {
			out = append(out, s)
		}
	}
	return out
}

func (d *Daemon) walkSessionMeta(appID, userID string) ([]sessionSummary, error) {
	paths := make([]string, 0, 16)
	for _, path := range sessionstore.MetaIndexOf(d.sessionPaths.Root).Files(userID) {
		dirName := filepath.Base(filepath.Dir(path))
		if _, _, isSub := sessionstore.SubAgentSession(sessionstore.DecodeSessionDir(dirName)); !isSub {
			paths = append(paths, path)
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}
	if len(paths) <= 32 {
		out := make([]sessionSummary, 0, len(paths))
		for i := range paths {
			if s := d.readSessionSummary(paths[i], appID, userID); s != nil {
				out = append(out, *s)
			}
		}
		return out, nil
	}
	summaries := make([]*sessionSummary, len(paths))
	workers := min(4, len(paths))
	var nextIdx int
	var idxMu sync.Mutex
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer safego.Recover("server.walkSessionMeta")
			defer wg.Done()
			for {
				idxMu.Lock()
				i := nextIdx
				if i >= len(paths) {
					idxMu.Unlock()
					return
				}
				nextIdx++
				idxMu.Unlock()
				summaries[i] = d.readSessionSummary(paths[i], appID, userID)
			}
		}()
	}
	wg.Wait()
	out := make([]sessionSummary, 0, len(paths))
	for _, s := range summaries {
		if s != nil {
			out = append(out, *s)
		}
	}
	return out, nil
}

func (d *Daemon) readSessionSummary(path, appID, userID string) *sessionSummary {
	dir := filepath.Dir(path)
	meta, err := sessionstore.ReadMetaCached(path)
	if err != nil || meta == nil {
		return nil
	}
	if appID != "" && meta.AppID != "" && meta.AppID != appID {
		return nil
	}
	if userID != "" && meta.UserID != "" && meta.UserID != userID {
		return nil
	}
	sid := meta.SessionID
	if sid == "" {
		sid = sessionstore.DecodeSessionDir(filepath.Base(dir))
	}
	if _, _, isSub := sessionstore.SubAgentSession(sid); isSub {
		return nil
	}
	if meta.Preview != "" {
		return &sessionSummary{
			SessionID:      sid,
			AppID:          meta.AppID,
			UserID:         meta.UserID,
			Title:          meta.Title,
			LastSeq:        meta.LastSeq,
			EventCount:     meta.EventCount,
			StartedAt:      isoNano(meta.StartedAtNano),
			UpdatedAt:      isoNano(meta.UpdatedAtNano),
			Workspace:      meta.Workspace,
			Workdir:        meta.Workdir,
			WorkspaceAppID: meta.WorkspaceAppID,
			Preview:        meta.Preview,
		}
	}
	scan := scanSessionStats(d.sessionPaths.EventsFile(sid))
	if !scan.hasUser && scan.events <= 1 && meta.EventCount <= 1 {
		return nil
	}
	if meta.EventCount < scan.events {
		meta.EventCount = scan.events
	}
	if meta.LastSeq < scan.lastSeq {
		meta.LastSeq = scan.lastSeq
	}
	if scan.lastTsNano > 0 {
		meta.UpdatedAtNano = scan.lastTsNano
	}
	meta.Preview = scan.preview
	_ = sessionstore.WriteMetaAtomic(dir, meta, false)
	return &sessionSummary{
		SessionID:      sid,
		AppID:          meta.AppID,
		UserID:         meta.UserID,
		Title:          meta.Title,
		LastSeq:        meta.LastSeq,
		EventCount:     meta.EventCount,
		StartedAt:      isoNano(meta.StartedAtNano),
		UpdatedAt:      isoNano(meta.UpdatedAtNano),
		Workspace:      meta.Workspace,
		Workdir:        meta.Workdir,
		WorkspaceAppID: meta.WorkspaceAppID,
		Preview:        meta.Preview,
	}
}

type sessionScan struct {
	preview    string
	events     uint64
	lastSeq    uint64
	lastTsNano int64
	hasUser    bool
}

func scanSessionStats(eventsPath string) sessionScan {
	f, err := os.Open(eventsPath)
	if err != nil {
		return sessionScan{}
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	userMarker := []byte(`"type":"user_message"`)
	var res sessionScan
	var lastLine []byte
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		res.events++
		lastLine = append(lastLine[:0], line...)
		if !res.hasUser && bytes.Contains(line, userMarker) {
			var ev sessionstore.Event
			if json.Unmarshal(line, &ev) == nil && ev.Type == sessionstore.EventUserMessage && ev.Message != nil {
				res.hasUser = true
				res.preview = previewText(ev.Message)
			}
		}
	}
	if len(lastLine) > 0 {
		var ev sessionstore.Event
		if json.Unmarshal(lastLine, &ev) == nil {
			res.lastSeq = ev.Seq
			res.lastTsNano = ev.TsUnixNano
		}
	}
	return res
}

func previewText(msg *sessionstore.MessagePayload) string {
	txt := msg.Content
	if txt == "" {
		for _, p := range msg.Parts {
			txt += p.Text
		}
	}
	txt = strings.Join(strings.Fields(txt), " ")
	if r := []rune(txt); len(r) > 80 {
		txt = string(r[:79]) + "…"
	}
	return txt
}

func (d *Daemon) appConcurrencyCap(appID string) int {
	if d.appMgr == nil || appID == "" {
		return 0
	}
	app, err := d.appMgr.Get(context.Background(), appID)
	if err != nil || app == nil || app.Definition == nil || app.Definition.Runtime == nil {
		return 0
	}
	return app.Definition.Runtime.MaxConcurrentActivations
}
