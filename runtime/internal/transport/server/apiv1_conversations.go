package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

const (
	v1MaxWait      = 100
	v1AnswerMargin = 30 * time.Second
	v1MaxContent   = 100_000
	v1MaxContext   = 16 << 10
	v1MaxTitle     = 200
	v1PollInterval = 400 * time.Millisecond
)

var (
	v1ConversationRe = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)
	v1AgentRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	v1ModelRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,127}$`)
	v1ApprovalRe     = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
)

type v1Message struct {
	ID          string         `json:"id"`
	Seq         uint64         `json:"seq,omitempty"`
	Role        string         `json:"role"`
	Content     string         `json:"content"`
	Attachments []v1Attachment `json:"attachments,omitempty"`
	CreatedAt   string         `json:"created_at,omitempty"`
	From        *v1From        `json:"from,omitempty"`
	ClientID    string         `json:"client_message_id,omitempty"`
}

// v1From names the agent that wrote a message another agent sent through
// agent messaging, and the conversation it wrote from.
type v1From struct {
	Agent        string `json:"agent"`
	Conversation string `json:"conversation,omitempty"`
	Kind         string `json:"kind,omitempty"`
}

func v1FromOf(a *sessionstore.AgentAuthor) *v1From {
	if a == nil || a.App == "" {
		return nil
	}
	f := &v1From{Agent: a.App, Kind: a.Kind}
	if a.Session != "" {
		f.Conversation = v1PublicID(a.Session)
	}
	return f
}

type v1Approval struct {
	ID            string         `json:"id"`
	Kind          string         `json:"kind,omitempty"`
	ResponseType  string         `json:"response_type,omitempty"`
	Action        string         `json:"action"`
	Tool          string         `json:"tool,omitempty"`
	Server        string         `json:"server,omitempty"`
	CallID        string         `json:"call_id,omitempty"`
	Params        map[string]any `json:"params,omitempty"`
	Risk          string         `json:"risk,omitempty"`
	Card          string         `json:"card,omitempty"`
	Reason        string         `json:"reason,omitempty"`
	Guard         any            `json:"guard,omitempty"`
	Question      string         `json:"question,omitempty"`
	Content       string         `json:"content,omitempty"`
	Steps         any            `json:"steps,omitempty"`
	ApproveLabel  string         `json:"approve_label,omitempty"`
	DenyLabel     string         `json:"deny_label,omitempty"`
	Choices       any            `json:"choices,omitempty"`
	Recommended   string         `json:"recommended,omitempty"`
	AllowMultiple *bool          `json:"allow_multiple,omitempty"`
	AllowCustom   *bool          `json:"allow_custom,omitempty"`
	MinSelect     int            `json:"min_select,omitempty"`
	MaxSelect     int            `json:"max_select,omitempty"`
	Default       string         `json:"default,omitempty"`
	Placeholder   string         `json:"placeholder,omitempty"`
	Multiline     bool           `json:"multiline,omitempty"`
	AcceptFiles   bool           `json:"accept_files,omitempty"`
	Connector     string         `json:"connector,omitempty"`
	SecretKey     string         `json:"secret_key,omitempty"`
	HelpURL       string         `json:"help_url,omitempty"`
	Form          any            `json:"form,omitempty"`
	From          string         `json:"from,omitempty"`
	To            string         `json:"to,omitempty"`
	FromLabel     string         `json:"from_label,omitempty"`
	ToLabel       string         `json:"to_label,omitempty"`
	TimeoutMs     int64          `json:"timeout_ms,omitempty"`
	CreatedAt     string         `json:"created_at,omitempty"`
	// TurnEnded says that no turn waits for this decision any more. It can still be given: it starts a new turn.
	TurnEnded bool `json:"turn_ended,omitempty"`

	requestSeq uint64
	targetApp  string
}

// v1WaitedFor leaves out the approvals that an earlier turn asked for and stopped waiting on: what came after seq does
// not depend on them.
func v1WaitedFor(pending []v1Approval, seq uint64) []v1Approval {
	var out []v1Approval
	for _, a := range pending {
		if !a.TurnEnded || seq == 0 || a.requestSeq > seq {
			out = append(out, a)
		}
	}
	return out
}

// v1Caller is the internal user id conversations belong to; empty when a
// project key calls without naming one of its users.
func v1Caller(p *v1Principal) string {
	switch {
	case p.Kind == v1Account:
		return p.Account
	case p.User != nil:
		return embedUserPrefix + p.User.ID
	}
	return ""
}

func v1NeedUser(w http.ResponseWriter, r *http.Request) bool {
	if v1Caller(v1PrincipalOf(r.Context())) != "" {
		return true
	}
	v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "user_required", Message: "conversations belong to a user: name them with the " + v1UserHeader + " header", Fields: map[string]string{v1UserHeader: "required"}})
	return false
}

// v1Conversation resolves the conversation in the path, refusing anything the
// caller does not own with the same 404 as an unknown id.
func (d *Daemon) v1Conversation(w http.ResponseWriter, r *http.Request) (sid, agent string, ok bool) {
	if !v1NeedUser(w, r) {
		return "", "", false
	}
	sid, known := v1InternalID(chi.URLParam(r, "conversation"))
	notFound := v1Problem{Status: http.StatusNotFound, Code: "conversation_not_found", Message: "no conversation with this id for this key"}
	if !known || d.sessionStore == nil {
		v1Fail(w, r, notFound)
		return "", "", false
	}
	owner, app, err := d.sessionOwnerApp(sid)
	p := v1PrincipalOf(r.Context())
	if err != nil || owner == "" || owner != v1Caller(p) || (p.Kind == v1Project && !v1ProjectHas(p, app)) || !v1AgentAllowed(r, app) {
		v1Fail(w, r, notFound)
		return "", "", false
	}
	return sid, app, true
}

func v1ProjectHas(p *v1Principal, app string) bool {
	for _, a := range publicapi.AgentsOf(p.Project) {
		if a == app {
			return true
		}
	}
	return false
}

const (
	v1MaxFocus     = 100
	v1MaxFocusName = 128
)

func v1Focus(w http.ResponseWriter, r *http.Request, f *harness.FocusRequest) bool {
	if f == nil {
		return true
	}
	for field, names := range map[string][]string{"focus.required": f.Required, "focus.preferred": f.Preferred, "focus.skills": f.Skills} {
		if len(names) > v1MaxFocus {
			v1Invalid(w, r, field, "at most 100 names")
			return false
		}
		for _, name := range names {
			if strings.TrimSpace(name) == "" || len(name) > v1MaxFocusName {
				v1Invalid(w, r, field, "names of 1 to 128 characters")
				return false
			}
		}
	}
	return true
}

func v1Context(w http.ResponseWriter, r *http.Request, c map[string]any) bool {
	if c == nil {
		return true
	}
	raw, _ := json.Marshal(c)
	if len(raw) > v1MaxContext {
		v1Invalid(w, r, "context", "at most 16 KB of JSON")
		return false
	}
	return true
}

// v1Progress reads a conversation's live state: whether the agent works, the
// agent's answers after seq, and the actions waiting for a decision.
func (d *Daemon) v1Progress(sid string, after uint64) (running bool, replies []v1Message, pending []v1Approval) {
	running = d.sessionRunner != nil && d.sessionRunner.IsRunning(sid)
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return running, nil, nil
	}
	st.RLock()
	for i := range st.Messages {
		m := st.Messages[i]
		if m.Seq <= after || m.Role != "assistant" || m.Internal || sessionstore.SilentReply(m.Content) {
			continue
		}
		if strings.TrimSpace(m.Content) != "" {
			replies = append(replies, v1MessageOf(m))
		}
	}
	st.RUnlock()
	return running, replies, d.v1PendingApprovals(sid, st)
}

func (d *Daemon) v1PendingApprovals(sid string, st *sessionstore.SessionState) (pending []v1Approval) {
	var rawPending []*sessionstore.ApprovalState
	st.RLock()
	for _, a := range st.Approvals {
		if a.Status == "pending" || a.Status == "" {
			cp := *a
			if a.Payload != nil {
				pm := make(map[string]any, len(a.Payload))
				for k, v := range a.Payload {
					pm[k] = v
				}
				cp.Payload = pm
			}
			rawPending = append(rawPending, &cp)
		}
	}
	st.RUnlock()

	if len(rawPending) > 0 {
		folder := d.sessionFolder(sid)
		pending = make([]v1Approval, 0, len(rawPending))
		for _, a := range rawPending {
			view := v1BuildApprovalView(a, folder)
			view.TurnEnded, view.requestSeq = !d.approvalRegistry.Live(a.ID), a.RequestSeq
			pending = append(pending, view)
		}
		sort.Slice(pending, func(i, j int) bool { return pending[i].CreatedAt < pending[j].CreatedAt })
	}
	return pending
}

var v1RetryableErrors = map[string]bool{
	"rate_limited": true, "service_unavailable": true, "network_error": true, "timeout": true,
	"provider_error": true, "session_busy": true, "turn_stalled": true, "daemon_restarted": true,
}

func v1PublicErrorMessage(code, raw string) string {
	if code == "daemon_restarted" {
		return "The runtime restarted before this turn finished."
	}
	msg := strings.TrimSpace(raw)
	if msg == "" {
		return "the agent stopped on an error"
	}
	if len([]rune(msg)) > 500 {
		msg = string([]rune(msg)[:500])
	}
	return msg
}

func (d *Daemon) v1LastError(sid string, after uint64, replies []v1Message) map[string]any {
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return nil
	}
	var last sessionstore.ErrorEntry
	hasLast := false
	st.RLock()
	for i := range st.Errors {
		if st.Errors[i].Seq > after {
			last = st.Errors[i]
			hasLast = true
		}
	}
	st.RUnlock()
	if !hasLast {
		return nil
	}
	if n := len(replies); n > 0 {
		if seq, _ := strconv.ParseUint(replies[n-1].ID, 10, 64); seq > last.Seq {
			return nil
		}
	}
	code := last.Code
	if code == "" {
		code = "agent_error"
	}
	msg := v1PublicErrorMessage(code, last.Message)
	return map[string]any{"code": code, "message": msg, "retryable": v1RetryableErrors[code], "at": v1Nano(last.TsUnixNano)}
}

func v1MessageOf(m sessionstore.Message) v1Message {
	return v1Message{ID: strconv.FormatUint(m.Seq, 10), Seq: m.Seq, Role: m.Role, Content: m.Content, Attachments: v1AttachmentsOut(m.Attachments), CreatedAt: v1Nano(m.TsUnixNano), From: v1FromOf(m.Author)}
}

func v1Nano(ns int64) string {
	if ns <= 0 {
		return ""
	}
	return v1Time(time.Unix(0, ns))
}

func v1Status(running bool, pending []v1Approval) string {
	blocking := false
	for i := range pending {
		if pending[i].Kind != "mode_switch" {
			blocking = true
			break
		}
	}
	switch {
	case blocking:
		return "waiting_approval"
	case running:
		return "running"
	}
	return "idle"
}

func (d *Daemon) v1ConversationView(sid, agent string) map[string]any {
	return d.v1ConversationViewFor(nil, sid, agent)
}

func (d *Daemon) v1ConversationViewFor(r *http.Request, sid, agent string) map[string]any {
	return d.v1ConversationViewWithSnap(r, sid, agent, nil)
}

func (d *Daemon) v1ConversationViewWithSnap(r *http.Request, sid, agent string, preSnap *sessionstore.SessionSnapshot) map[string]any {
	running, replies, pending := d.v1Progress(sid, 0)
	out := map[string]any{"id": v1PublicID(sid), "agent": agent, "status": v1Status(running, pending), "pending_approvals": nonNil(pending)}
	if root, _, isRun := v1SplitRun(sid); isRun {
		run := d.v1RunOf(sid)
		out["parent"], out["run"] = root, run
		if s, _ := run["status"].(string); s != "" && len(pending) == 0 {
			out["status"] = s
		}
	} else {
		out["child_approvals"] = d.v1ChildApprovals(sid)
	}
	if !running && len(pending) == 0 {
		if failure := d.v1LastError(sid, 0, replies); failure != nil {
			out["status"], out["last_error"] = "failed", failure
		}
	}
	if st, err := d.sessionStore.State(sid); err == nil {
		if running {
			if retry := st.CurrentRetrySnapshot(); retry != nil {
				rMap := map[string]any{
					"attempt":     retry.Attempt,
					"max":         retry.Max,
					"message":     v1PublicRetryMessage(retry.Code, retry.Message),
					"retry_in_ms": retry.RetryInMs,
				}
				if retry.Code != "" {
					rMap["code"] = retry.Code
				}
				out["active_retry"] = rMap
			}
		}
		var snap sessionstore.SessionSnapshot
		if preSnap != nil {
			snap = *preSnap
		} else {
			snap = st.Snapshot()
		}
		if !running && len(pending) == 0 && snap.Interrupted && out["status"] == "idle" {
			out["turn_status"] = "interrupted"
		}
		out["title"] = snap.Title
		out["created_at"] = v1Nano(snap.StartedAtNano)
		out["last_seq"] = snap.LastSeq
		if snap.ActiveMode != "" {
			out["mode"] = snap.ActiveMode
		} else if r != nil {
			if dm := d.v1DefaultAgentMode(r.Context(), agent); dm != "" {
				out["mode"] = dm
			}
		}
		if snap.ReasoningEffort != "" {
			out["reasoning_effort"] = snap.ReasoningEffort
		}
		if r != nil && snap.Workdir != "" {
			if p := v1PrincipalOf(r.Context()); d.v1PrincipalAllowsWorkdir(r.Context(), p) {
				out["workdir"] = snap.Workdir
				if gitInfo := v1InspectGitRepo(snap.Workdir); gitInfo != nil {
					out["git"] = gitInfo
				}
			}
		}
		if len(snap.ModelOverrides) > 0 {
			if m := snap.ModelOverrides[snap.EntryAgent]; m != "" {
				out["model"] = m
			} else {
				for _, v := range snap.ModelOverrides {
					if v != "" {
						out["model"] = v
						break
					}
				}
			}
		}
		if cw := d.v1ContextWindowFor(r, snap); cw != nil {
			out["context_window"] = cw
		}
		if snap.TokensIn > 0 || snap.TokensOut > 0 || snap.ReasoningTokens > 0 || snap.CacheReadTokens > 0 || snap.LLMCalls > 0 {
			usage := map[string]any{
				"input_tokens":  snap.TokensIn,
				"output_tokens": snap.TokensOut,
			}
			if snap.ReasoningTokens > 0 {
				usage["reasoning_tokens"] = snap.ReasoningTokens
			}
			if snap.CacheReadTokens > 0 {
				usage["cache_read_tokens"] = snap.CacheReadTokens
			}
			if snap.LLMCalls > 0 {
				usage["llm_calls"] = snap.LLMCalls
			}
			out["usage"] = usage
		}
		st.RLock()
		qRows := append([]sessionstore.QueueEntry(nil), st.Queue...)
		st.RUnlock()
		if q := v1QueueOf(qRows); len(q) > 0 {
			out["queue"] = q
		}
		if !d.appHidesWork(agent) {
			if snap.Goal != "" {
				out["goal"] = snap.Goal
			}
			if todos := v1TodosOf(snap.Todos); len(todos) > 0 {
				out["todos"] = todos
			}
			if len(snap.Widgets) > 0 {
				out["widgets"] = snap.Widgets
			}
			if len(snap.Previews) > 0 {
				out["previews"] = snap.Previews
			}
		}
	}
	return out
}

// v1GivenFiles lists the files the tools gave to the user after seq, in order.
func (d *Daemon) v1GivenFiles(sid string, after uint64) []sessionstore.BlobRef {
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return nil
	}
	var calls []*sessionstore.ToolCallState
	st.RLock()
	for _, c := range st.ToolCalls {
		if c.CompletedSeq > after && len(c.Files) > 0 {
			cp := *c
			calls = append(calls, &cp)
		}
	}
	st.RUnlock()
	sort.Slice(calls, func(i, j int) bool { return calls[i].CompletedSeq < calls[j].CompletedSeq })
	var out []sessionstore.BlobRef
	for _, c := range calls {
		out = append(out, c.Files...)
	}
	return out
}

// v1EndedByTool says that a tool ended the turn: nothing was written after its result.
func (d *Daemon) v1EndedByTool(sid string, after uint64, replies []v1Message) bool {
	if n := len(replies); n > 0 {
		after = max(after, replies[n-1].Seq)
	}
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return false
	}
	st.RLock()
	defer st.RUnlock()
	for _, c := range st.ToolCalls {
		if c.EndsTurn && c.CompletedSeq > after {
			return true
		}
	}
	return false
}

// v1TurnCalls lists the calls made or ended after seq, in order, without their results. Nothing when the app hides its work.
func (d *Daemon) v1TurnCalls(sid string, after uint64, running bool) []map[string]any {
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return nil
	}
	var calls []*sessionstore.ToolCallState
	st.RLock()
	app := st.AppID
	for _, c := range st.ToolCalls {
		if c.StartedSeq > after || c.CompletedSeq > after {
			cp := *c
			cp.Output, cp.UnifiedDiff, cp.PreviousContent, cp.NewContent, cp.Files = nil, "", "", "", nil
			calls = append(calls, &cp)
		}
	}
	st.RUnlock()
	if len(calls) == 0 || d.appHidesWork(app) {
		return nil
	}
	sort.Slice(calls, func(i, j int) bool { return calls[i].StartedSeq < calls[j].StartedSeq })
	folder := d.sessionFolder(sid)
	var out []map[string]any
	for _, c := range calls {
		if part := v1ToolPartOf(c, folder, running); part != nil {
			delete(part, "type")
			out = append(out, part)
		}
	}
	return out
}

func (d *Daemon) v1LastSeq(sid string) uint64 {
	if d.sessionStore == nil {
		return 0
	}
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return 0
	}
	st.RLock()
	seq := st.LastSeq
	st.RUnlock()
	return seq
}

func nonNil[T any](xs []T) []T {
	if xs == nil {
		return []T{}
	}
	return xs
}

// v1Await waits, at most wait seconds, for the agent to finish the turn that
// follows seq or to stop on an action that needs a decision.
func (d *Daemon) v1Await(r *http.Request, sid string, seq uint64, clientID string, wait int) map[string]any {
	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	started := time.Now()
	changed, stop := d.v1Watch(sid)
	defer stop()
	wasQueued := false
	for {
		if seq == 0 && clientID != "" {
			if seq = d.v1TakenUp(sid, clientID); seq > 0 {
				started = time.Now()
			}
		}
		running, replies, pending := d.v1Progress(sid, seq)
		if seq == 0 && clientID != "" {
			queued := d.v1Queued(sid, clientID)
			if wasQueued && !queued {
				started = time.Now()
			}
			wasQueued = queued
			replies = nil
			running = running || queued
		}
		byTool := !running && (seq > 0 || clientID == "") && d.v1EndedByTool(sid, seq, replies)
		settled := !running && (len(replies) > 0 || byTool || time.Since(started) > 3*time.Second)
		waitedFor := v1WaitedFor(pending, seq)
		if len(waitedFor) > 0 || settled || time.Now().After(deadline) || r.Context().Err() != nil {
			out := map[string]any{"status": v1Status(running, waitedFor), "replies": nonNil(replies), "pending_approvals": nonNil(pending)}
			if settled && len(waitedFor) == 0 {
				out["status"] = "completed"
				if failure := d.v1LastError(sid, seq, replies); failure != nil && (seq > 0 || clientID == "") {
					out["status"], out["error"] = "failed", failure
				}
			}
			if files := d.v1GivenFiles(sid, seq); len(files) > 0 && (seq > 0 || clientID == "") {
				out["files"] = files
			}
			if calls := d.v1TurnCalls(sid, seq, running); len(calls) > 0 && (seq > 0 || clientID == "") {
				out["tool_calls"] = calls
			}
			if n := len(replies); n > 0 {
				out["reply"] = replies[n-1].Content
			}
			if byTool {
				out["ended_by_tool"] = true
			}
			return out
		}
		select {
		case <-r.Context().Done():
		case <-changed:
		case <-time.After(v1PollInterval):
		}
	}
}

func (d *Daemon) v1TakenUp(sid, clientID string) uint64 {
	st, err := d.sessionStore.State(sid)
	if err != nil {
		return 0
	}
	seq, _ := st.SeenClientMessage(clientID)
	return seq
}

func (d *Daemon) v1QueueEntryOf(sid, clientID string) (sessionstore.QueueEntry, bool) {
	st, err := d.sessionStore.State(sid)
	if err != nil {
		return sessionstore.QueueEntry{}, false
	}
	st.RLock()
	defer st.RUnlock()
	for _, e := range st.Queue {
		if e.Status == "queued" && e.CorrelationID == clientID {
			return e, true
		}
	}
	return sessionstore.QueueEntry{}, false
}

func (d *Daemon) v1Queued(sid, clientID string) bool {
	st, err := d.sessionStore.State(sid)
	if err != nil {
		return false
	}
	st.RLock()
	defer st.RUnlock()
	return slices.ContainsFunc(st.Queue, func(e sessionstore.QueueEntry) bool {
		return e.Status == "queued" && e.CorrelationID == clientID
	})
}

// v1Watch signals when something happens in a conversation, until stopped.
func (d *Daemon) v1Watch(sid string) (<-chan struct{}, func()) {
	changed := make(chan struct{}, 1)
	signal := func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	idle := d.sessionRunner.OnIdle(sid, signal)
	sub, err := d.sessionStore.Subscribe(sid, func(sessionstore.Event) { signal() })
	if err != nil {
		return changed, idle
	}
	return changed, func() {
		sub.Cancel()
		idle()
	}
}

type v1CreateConversationReq struct {
	Agent           string                `json:"agent"`
	Model           string                `json:"model"`
	Title           string                `json:"title"`
	Workdir         string                `json:"workdir"`
	Mode            string                `json:"mode"`
	Skill           string                `json:"skill"`
	Message         string                `json:"message"`
	ClientMessageID string                `json:"client_message_id"`
	Context         map[string]any        `json:"context"`
	Focus           *harness.FocusRequest `json:"focus"`
	Client          *v1ClientInfo         `json:"client"`
	Wait            int                   `json:"wait"`
	Stream          bool                  `json:"stream"`
	Agents          string                `json:"agents"`
	Attachments     []v1Attachment        `json:"attachments"`
}

func (d *Daemon) v1CreateConversation(w http.ResponseWriter, r *http.Request) {
	var req v1CreateConversationReq
	if !v1NeedUser(w, r) || !v1Decode(w, r, &req) {
		return
	}
	switch {
	case !v1AgentRe.MatchString(req.Agent):
		v1Invalid(w, r, "agent", "the id of an agent from GET /v1/agents")
		return
	case req.Model != "" && !v1ModelRe.MatchString(req.Model):
		v1Invalid(w, r, "model", "a model id the gateway knows, such as anthropic/claude-haiku-5.5")
		return
	case len(req.Title) > v1MaxTitle:
		v1Invalid(w, r, "title", "at most 200 characters")
		return
	case len(req.Workdir) > 1024:
		v1Invalid(w, r, "workdir", "at most 1024 characters")
		return
	case len(req.Mode) > 64:
		v1Invalid(w, r, "mode", "at most 64 characters")
		return
	case len(req.Skill) > 128:
		v1Invalid(w, r, "skill", "at most 128 characters")
		return
	case req.ClientMessageID != "" && !v1ClientIDRe.MatchString(req.ClientMessageID):
		v1Invalid(w, r, "client_message_id", "1 to 128 visible ASCII characters")
		return
	case len(req.Message) > v1MaxContent:
		v1Invalid(w, r, "message", "at most 100000 characters")
		return
	case req.Wait < 0 || req.Wait > v1MaxWait:
		v1Invalid(w, r, "wait", "0 to 100 seconds")
		return
	case !v1ValidateClient(w, r, req.Client):
		return
	case !v1Context(w, r, v1MergeClientContext(req.Context, req.Client)):
		return
	case !v1Focus(w, r, req.Focus):
		return
	case req.Agents != "" && req.Agents != "all":
		v1Invalid(w, r, "agents", "omit or set to all")
		return
	case req.Stream && req.Message == "" && len(req.Attachments) == 0:
		v1Invalid(w, r, "stream", "needs a message or attachments to answer")
		return
	case req.Stream && req.Wait > 0:
		v1Invalid(w, r, "wait", "not with stream: the stream ends when the turn does")
		return
	}
	mergedCtx := v1MergeClientContext(req.Context, req.Client)
	opening := req.Message != "" || len(req.Attachments) > 0
	if opening && d.v1RefuseRestarting(w, r) {
		return
	}
	if !req.Stream {
		v1HoldOpen(w, req.Wait)
	}
	files, ok := d.v1Attachments(w, r, req.Attachments)
	if !ok {
		return
	}
	p := v1PrincipalOf(r.Context())
	if (p.Kind == v1Project && !v1ProjectHas(p, req.Agent)) || !v1AgentAllowed(r, req.Agent) {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "agent_not_found", Message: "no agent with this id for this key"})
		return
	}
	if strings.TrimSpace(req.Workdir) != "" && !d.v1PrincipalAllowsWorkdir(r.Context(), p) {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "workdir_forbidden", Message: "working directories are managed by the server for project users"})
		return
	}
	if wd := strings.TrimSpace(req.Workdir); wd != "" && v1HiddenPath(filepath.Clean(wd)) {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "workdir_forbidden", Message: "a hidden directory cannot be a working directory"})
		return
	}
	if !d.v1ValidateAgentMode(w, r, req.Agent, strings.TrimSpace(req.Mode)) {
		return
	}
	if req.Model != "" && p.ClientToken && !d.v1ClientModelAllowed(r.Context(), req.Agent, req.Model) {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "model_not_allowed", Message: "this model is not offered by this agent"})
		return
	}
	body := map[string]any{"title": req.Title}
	if req.Model != "" {
		body["model"] = req.Model
	}
	if wdir := strings.TrimSpace(req.Workdir); wdir != "" {
		body["workdir"] = wdir
	}
	if m := strings.TrimSpace(req.Mode); m != "" {
		body["mode"] = m
	}
	if sk := strings.TrimSpace(req.Skill); sk != "" {
		body["skill"] = sk
	}
	if mergedCtx != nil {
		body["client_context"] = mergedCtx
	}
	creator := r
	if strings.TrimSpace(req.Workdir) != "" && d.v1PrincipalAllowsWorkdir(r.Context(), p) {
		creator = creator.WithContext(withTrustedWorkdir(creator.Context()))
	}
	if opening {
		creator = creator.WithContext(withFirstMessageFollowing(creator.Context()))
	}
	if req.Model != "" {
		creator = creator.WithContext(withCheckedModel(creator.Context()))
	}
	x := d.v1Call(creator, http.MethodPost, "/api/apps/"+url.PathEscape(req.Agent)+"/sessions", nil, body)
	if x.Status != http.StatusCreated && x.Status != http.StatusOK {
		if x.Status == http.StatusForbidden && strings.TrimSpace(req.Workdir) != "" {
			v1Relay(w, r, x)
			return
		}
		if x.Status == http.StatusForbidden || x.Status == http.StatusNotFound {
			v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "agent_not_found", Message: "no agent with this id for this key"})
			return
		}
		v1Relay(w, r, x)
		return
	}
	var made struct {
		SessionID string `json:"session_id"`
	}
	if err := x.decode(&made); err != nil || made.SessionID == "" {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	out := d.v1ConversationViewFor(r, made.SessionID, req.Agent)
	if p.User != nil {
		out["user"] = v1UserOf(p.User, p.UserCreated)
	}
	postOpts := v1PostOpts{
		ClientMessageID: req.ClientMessageID,
		Mode:            strings.TrimSpace(req.Mode),
		Skill:           strings.TrimSpace(req.Skill),
	}
	if req.Stream {
		family := req.Agents == "all" || r.URL.Query().Get("agents") == "all"
		d.v1StreamFromStartOpts(w, r, made.SessionID, out, family, func() (map[string]any, map[string]any) {
			res, fail := d.v1PostWithOpts(r, made.SessionID, req.Agent, req.Message, postOpts, mergedCtx, req.Focus, 0, files)
			if fail != nil {
				delete(fail, "status")
			}
			return res, fail
		})
		return
	}
	if opening {
		res, fail := d.v1PostWithOpts(r, made.SessionID, req.Agent, req.Message, postOpts, mergedCtx, req.Focus, req.Wait, files)
		if fail != nil {
			delete(fail, "status")
			out["message_error"] = fail
		} else {
			for k, v := range res {
				out[k] = v
			}
		}
	}
	v1OK(w, http.StatusCreated, out)
}

func (d *Daemon) v1ListConversations(w http.ResponseWriter, r *http.Request) {
	if !v1NeedUser(w, r) {
		return
	}
	agent := r.URL.Query().Get("agent")
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(query) > 200 {
		v1Invalid(w, r, "q", "at most 200 characters")
		return
	}
	limit := 20
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			v1Invalid(w, r, "limit", "1 to 100")
			return
		}
		limit = n
	}
	offset := 0
	if c := r.URL.Query().Get("cursor"); c != "" {
		n, err := strconv.Atoi(c)
		if err != nil || n < 0 || n > 1_000_000 {
			v1Invalid(w, r, "cursor", "use next_cursor from the previous page")
			return
		}
		offset = n
	}
	var agents []string
	if agent != "" {
		if !v1AgentRe.MatchString(agent) {
			v1Invalid(w, r, "agent", "an agent id")
			return
		}
		if !v1AgentAllowed(r, agent) {
			v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "agent_not_found", Message: "no agent with this id for this key"})
			return
		}
		agents = []string{agent}
	} else {
		list, fail := d.v1Agents(r, false)
		if fail != nil {
			v1Relay(w, r, *fail)
			return
		}
		for _, a := range list {
			agents = append(agents, a.ID)
		}
	}
	type row struct {
		ID        string `json:"id"`
		Agent     string `json:"agent"`
		Title     string `json:"title"`
		Status    string `json:"status"`
		UpdatedAt string `json:"updated_at,omitempty"`
		updated   string
	}
	lq := strings.ToLower(query)
	var rows []row
	for _, a := range agents {
		matched := map[string]bool{}
		if query != "" {
			sx := d.v1Call(r, http.MethodGet, "/api/apps/"+url.PathEscape(a)+"/sessions/search", url.Values{"q": {query}, "limit": {"100"}}, nil)
			if sx.Status == http.StatusOK {
				var sbody struct {
					Results  []map[string]any `json:"results"`
					Sessions []map[string]any `json:"sessions"`
				}
				_ = sx.decode(&sbody)
				for _, hit := range append(sbody.Results, sbody.Sessions...) {
					if sid, _ := hit["session_id"].(string); sid != "" {
						matched[sid] = true
					}
				}
			}
		}
		x := d.v1Call(r, http.MethodGet, "/api/apps/"+url.PathEscape(a)+"/sessions", url.Values{"limit": {"200"}}, nil)
		if x.Status != http.StatusOK {
			if agent != "" {
				v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "agent_not_found", Message: "no agent with this id for this key"})
				return
			}
			continue
		}
		var body struct {
			Sessions []map[string]any `json:"sessions"`
		}
		_ = x.decode(&body)
		for _, s := range body.Sessions {
			id, _ := s["session_id"].(string)
			if id == "" {
				continue
			}
			title, _ := s["title"].(string)
			upd, _ := s["updated_at"].(string)
			turnActive, _ := s["turn_active"].(bool)
			if query != "" && !matched[id] && !strings.Contains(strings.ToLower(title), lq) && !d.v1SessionContainsQuery(id, lq) {
				continue
			}
			rows = append(rows, row{ID: id, Agent: a, Title: title, Status: d.v1ListStatus(id, turnActive), UpdatedAt: upd, updated: upd})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].updated > rows[j].updated })
	var next any
	if offset > len(rows) {
		offset = len(rows)
	}
	end := min(offset+limit, len(rows))
	if end < len(rows) {
		next = strconv.Itoa(end)
	}
	v1OKCompressed(w, r, http.StatusOK, map[string]any{"data": nonNil(rows[offset:end]), "next_cursor": next})
}

func (d *Daemon) v1ListStatus(sid string, turnActive bool) string {
	running := turnActive || (d.sessionRunner != nil && d.sessionRunner.IsRunning(sid))
	if !running {
		return "idle"
	}
	if d.sessionStore != nil {
		if st, ok := d.sessionStore.LoadedState(sid); ok && st != nil {
			blocking := false
			st.RLock()
			for _, a := range st.Approvals {
				if (a.Status == "pending" || a.Status == "") && a.Kind != "mode_switch" {
					blocking = true
					break
				}
			}
			st.RUnlock()
			if blocking {
				return "waiting_approval"
			}
			return "running"
		}
		_, _, pending := d.v1Progress(sid, 0)
		return v1Status(running, pending)
	}
	return "running"
}

var v1SearchScanPool = sync.Pool{
	New: func() any {
		b := make([]byte, 64*1024)
		return &b
	},
}

func v1MessagesMatchQuery(msgs []sessionstore.Message, lq string) bool {
	for i := range msgs {
		m := &msgs[i]
		if m.Role == "system" || m.Internal || (m.Role == "assistant" && sessionstore.SilentReply(m.Content)) {
			continue
		}
		if containsFold(m.Content, lq) {
			return true
		}
	}
	return false
}

// v1SessionContainsQuery reads the visible messages in place, without a
// snapshot copy, and without keeping a conversation it had to read from disk.
func (d *Daemon) v1SessionContainsQuery(sid, lq string) bool {
	if lq == "" || d.sessionStore == nil {
		return false
	}
	if st, ok := d.sessionStore.LoadedState(sid); ok && st != nil {
		st.RLock()
		matched := v1MessagesMatchQuery(st.Messages, lq)
		st.RUnlock()
		return matched
	}
	if d.sessionPaths.Root != "" {
		eventsPath := d.sessionPaths.EventsFile(sid)
		if matched, scanned := v1EventsFileContainsQuery(eventsPath, lq); matched {
			return true
		} else if scanned {
			dir := d.sessionPaths.SessionDir(sid)
			if _, errJ := os.Stat(dir + "/snapshot.json"); errJ != nil {
				if _, errB := os.Stat(dir + "/snapshot.bin"); errB != nil {
					return false
				}
			}
		}
	}
	st, err := d.sessionStore.Peek(sid)
	if err != nil || st == nil {
		return false
	}
	st.RLock()
	matched := v1MessagesMatchQuery(st.Messages, lq)
	st.RUnlock()
	d.noteMemoryActivity()
	return matched
}

func v1EventsFileContainsQuery(eventsPath, lq string) (matched bool, scanned bool) {
	f, err := os.Open(eventsPath)
	if err != nil {
		return false, false
	}
	defer f.Close()

	bufPtr := v1SearchScanPool.Get().(*[]byte)
	defer v1SearchScanPool.Put(bufPtr)

	sc := bufio.NewScanner(f)
	sc.Buffer(*bufPtr, 4*1024*1024)
	userMarker := []byte(`"user_message"`)
	asstMarker := []byte(`"assistant_message"`)
	supersededMarker := []byte(`"message_superseded"`)
	for sc.Scan() {
		line := sc.Bytes()
		if bytes.Contains(line, supersededMarker) {
			return false, false
		}
		if !bytes.Contains(line, userMarker) && !bytes.Contains(line, asstMarker) {
			continue
		}
		var ev sessionstore.Event
		if json.Unmarshal(line, &ev) != nil || ev.Message == nil {
			continue
		}
		if ev.Message.Role == "system" || ev.Message.Extra[sessionstore.ExtraInternalNote] == true {
			continue
		}
		txt := ev.Message.Content
		if txt == "" {
			var sb strings.Builder
			for _, p := range ev.Message.Parts {
				sb.WriteString(p.Text)
			}
			txt = sb.String()
		}
		if ev.Message.Role == "assistant" && sessionstore.SilentReply(txt) {
			continue
		}
		if containsFold(txt, lq) {
			return true, true
		}
	}
	return false, sc.Err() == nil
}

func containsFold(s, lower string) bool {
	if len(lower) > len(s) {
		return false
	}
	if strings.Contains(s, lower) {
		return true
	}
	return strings.Contains(strings.ToLower(s), lower)
}

func (d *Daemon) v1GetConversation(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	v1OKCompressed(w, r, http.StatusOK, d.v1ConversationViewFor(r, sid, agent))
}

func (d *Daemon) v1DeleteConversation(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok || v1RefuseRun(w, r, sid, "delete") {
		return
	}
	x := d.v1Call(r, http.MethodDelete, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+url.PathEscape(sid), nil, nil)
	if x.Status >= 300 {
		v1Relay(w, r, x)
		return
	}
	if d.replays != nil {
		d.replays.Drop(sid)
	}
	v1OK(w, http.StatusOK, map[string]any{"id": sid, "deleted": true})
}

type v1SendReq struct {
	Content            string                `json:"content"`
	Message            string                `json:"message"`
	Mode               string                `json:"mode"`
	Skill              string                `json:"skill"`
	MidTurnMode        string                `json:"mid_turn_mode"`
	Context            map[string]any        `json:"context"`
	Focus              *harness.FocusRequest `json:"focus"`
	Client             *v1ClientInfo         `json:"client"`
	ClientMessageID    string                `json:"client_message_id"`
	SupersedeApprovals bool                  `json:"supersede_approvals"`
	KeepApprovals      bool                  `json:"keep_approvals"`
	Wait               int                   `json:"wait"`
	Stream             bool                  `json:"stream"`
	Agents             string                `json:"agents"`
	Attachments        []v1Attachment        `json:"attachments"`
}

type v1PostOpts struct {
	ClientMessageID string
	Mode            string
	Skill           string
	MidTurnMode     string
	KeepApprovals   bool
}

func (d *Daemon) v1Post(r *http.Request, sid, agent, content, clientMsgID string, ctx map[string]any, focus *harness.FocusRequest, wait int, files []sessionstore.BlobRef) (map[string]any, map[string]any) {
	return d.v1PostWithOpts(r, sid, agent, content, v1PostOpts{ClientMessageID: clientMsgID}, ctx, focus, wait, files)
}

func (d *Daemon) v1PostWithOpts(r *http.Request, sid, agent, content string, opts v1PostOpts, ctx map[string]any, focus *harness.FocusRequest, wait int, files []sessionstore.BlobRef) (map[string]any, map[string]any) {
	cid := opts.ClientMessageID
	if cid == "" {
		cid = uuid.NewString()
	}
	body := map[string]any{"content": content, "client_message_id": cid}
	if opts.Mode != "" {
		body["mode"] = opts.Mode
	}
	if opts.Skill != "" {
		body["skill"] = opts.Skill
	}
	if opts.MidTurnMode != "" {
		body["mid_turn_mode"] = opts.MidTurnMode
	}
	if opts.KeepApprovals {
		body["keep_approvals"] = true
	}
	if len(files) > 0 {
		body["attachments"] = files
	}
	if ctx != nil {
		body["client_context"] = ctx
	}
	if focus != nil {
		body["focus"] = focus
	}
	x := d.v1Call(r, http.MethodPost, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+url.PathEscape(sid)+"/messages", nil, body)
	if x.Status != http.StatusCreated && x.Status != http.StatusAccepted && x.Status != http.StatusOK {
		rec := &v1Recorder{h: http.Header{}}
		v1Relay(rec, r, x)
		var e struct {
			Error map[string]any `json:"error"`
		}
		_ = json.Unmarshal(rec.body, &e)
		e.Error["status"] = x.Status
		return nil, e.Error
	}
	var sent struct {
		Seq    uint64 `json:"seq"`
		Status string `json:"status"`
		// Idempotent says the message was already recorded: it was sent before.
		Idempotent bool `json:"idempotent"`
	}
	_ = x.decode(&sent)
	if sent.Idempotent {
		d.v1CloseCutTurn(r.Context(), agent, sid, userIDOf(r.Context()), sent.Seq)
	}
	msgView := map[string]any{"id": strconv.FormatUint(sent.Seq, 10), "role": "user", "queued": sent.Status == "queued", "client_message_id": cid}
	if sent.Status == "queued" {
		if entry, ok := d.v1QueueEntryOf(sid, cid); ok {
			msgView["queue_id"] = entry.ID
			msgView["position"] = entry.Position
		}
	}
	out := map[string]any{"message": msgView}
	queuedID := ""
	if sent.Seq == 0 {
		queuedID = cid
	}
	if wait > 0 {
		for k, v := range d.v1Await(r, sid, sent.Seq, queuedID, wait) {
			out[k] = v
		}
	} else {
		out["status"] = "running"
	}
	return out, nil
}

// v1MessageKnown says whether this message was already sent: the approvals that wait may then be its own.
func (d *Daemon) v1MessageKnown(sid, clientID string) bool {
	if clientID == "" {
		return false
	}
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return false
	}
	_, known := st.SeenClientMessage(clientID)
	return known
}

// v1DecidedAt is where the conversation recorded this same decision, or 0.
func (d *Daemon) v1DecidedAt(sid, id, decision string) uint64 {
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return 0
	}
	st.RLock()
	defer st.RUnlock()
	ap := st.Approvals[id]
	if ap == nil || (decision == "deny" && ap.Status != "denied") || (decision != "deny" && ap.Status != "granted") {
		return 0
	}
	return ap.ResolvedSeq
}

// v1CloseCutTurn records that a restart cut the turn of the message at seq, so that a caller who sends it again reads that
// rather than a success with no answer. Nothing else closes that turn before the next one starts.
func (d *Daemon) v1CloseCutTurn(ctx context.Context, appID, sid, userID string, seq uint64) {
	ctx, cancel := appendCtx(ctx)
	defer cancel()
	d.sessionRunner.WhileIdle(sid, func() {
		st, err := d.sessionStore.State(sid)
		if err != nil || st == nil {
			return
		}
		st.RLock()
		cut := st.CurrentTurnID != ""
		// The process died between recording the message and starting its turn.
		neverStarted := !cut && st.LastSeq == seq
		for _, a := range st.Approvals {
			if a.Status == "pending" || a.Status == "" {
				cut = false // the decision resumes the turn
			}
		}
		st.RUnlock()
		switch rec, ok := d.engine.(harness.TurnRecoverer); {
		case cut && ok:
			err = rec.RecoverInterruptedTurn(ctx, sid)
		case neverStarted:
			_, err = d.sessionStore.AppendDurable(ctx, sessionstore.Event{
				Type: sessionstore.EventError, SessionID: sid, AppID: appID, UserID: userID,
				Error: &sessionstore.ErrorPayload{Code: "daemon_restarted", Source: "turn.recovery", Message: "the message was recorded and its turn never started"},
			})
		}
		if err != nil {
			d.logger.Warn("v1: a turn cut by a restart was not closed", "session_id", sid, "err", err.Error())
		}
	})
}

type v1Recorder struct {
	h      http.Header
	status int
	body   []byte
}

func (x *v1Recorder) Header() http.Header         { return x.h }
func (x *v1Recorder) WriteHeader(s int)           { x.status = s }
func (x *v1Recorder) Write(b []byte) (int, error) { x.body = append(x.body, b...); return len(b), nil }

func v1HoldOpen(w http.ResponseWriter, wait int) {
	if wait > 0 {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Duration(wait)*time.Second + v1AnswerMargin))
	}
}

func v1WritePostFail(w http.ResponseWriter, fail map[string]any) {
	status, _ := fail["status"].(int)
	if status == 0 {
		status = http.StatusBadGateway
	}
	cp := make(map[string]any, len(fail))
	for k, v := range fail {
		if k != "status" {
			cp[k] = v
		}
	}
	if ra, ok := cp["retry_after_seconds"].(float64); ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(ra)))
	}
	writeJSON(w, status, map[string]any{"error": cp})
}

func (d *Daemon) v1SendMessage(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	if v1IsRun(sid) {
		d.v1SendToRun(w, r, sid, agent)
		return
	}
	if d.v1RefuseRestarting(w, r) {
		return
	}
	var req v1SendReq
	if !v1Decode(w, r, &req) {
		return
	}
	if req.Content != "" && req.Message != "" && req.Content != req.Message {
		v1Invalid(w, r, "message", "provide message or content, not two different values")
		return
	}
	text := req.Content
	field := "content"
	if text == "" {
		text = req.Message
		field = "message"
	}
	switch {
	case strings.TrimSpace(text) == "" && len(req.Attachments) == 0:
		v1Invalid(w, r, "message", "required, unless attachments are sent")
		return
	case len(text) > v1MaxContent:
		v1Invalid(w, r, field, "at most 100000 characters")
		return
	case req.ClientMessageID != "" && !v1ClientIDRe.MatchString(req.ClientMessageID):
		v1Invalid(w, r, "client_message_id", "1 to 128 visible ASCII characters")
		return
	case req.Wait < 0 || req.Wait > v1MaxWait:
		v1Invalid(w, r, "wait", "0 to 100 seconds")
		return
	case req.Stream && req.Wait > 0:
		v1Invalid(w, r, "wait", "not with stream: the stream ends when the turn does")
		return
	case req.Agents != "" && req.Agents != "all":
		v1Invalid(w, r, "agents", "omit or set to all")
		return
	case len(req.Mode) > 64:
		v1Invalid(w, r, "mode", "at most 64 characters")
		return
	case len(req.Skill) > 128:
		v1Invalid(w, r, "skill", "at most 128 characters")
		return
	case req.MidTurnMode != "" && req.MidTurnMode != "queue" && req.MidTurnMode != "inject" && req.MidTurnMode != "answer":
		v1Invalid(w, r, "mid_turn_mode", "queue, inject or answer")
		return
	case req.KeepApprovals && (req.SupersedeApprovals || req.MidTurnMode == "answer"):
		v1Invalid(w, r, "keep_approvals", "not with a message that answers or closes the approvals")
		return
	case !v1ValidateClient(w, r, req.Client):
		return
	case !v1Context(w, r, v1MergeClientContext(req.Context, req.Client)):
		return
	case !v1Focus(w, r, req.Focus):
		return
	}
	files, ok := d.v1Attachments(w, r, req.Attachments)
	if !ok {
		return
	}
	if !d.v1ValidateAgentMode(w, r, agent, strings.TrimSpace(req.Mode)) {
		return
	}
	if req.KeepApprovals && !d.v1MessageKnown(sid, req.ClientMessageID) {
		if _, _, pending := d.v1Progress(sid, 0); slices.ContainsFunc(pending, func(a v1Approval) bool { return !a.TurnEnded }) {
			v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "answer_pending", Message: "a turn waits for a decision: send this message again once it is given, or once the turn has ended"})
			return
		}
	}
	mergedCtx := v1MergeClientContext(req.Context, req.Client)
	if req.SupersedeApprovals && !d.v1MessageKnown(sid, req.ClientMessageID) {
		d.v1SupersedePendingApprovals(r, sid, agent)
	}
	postOpts := v1PostOpts{
		ClientMessageID: req.ClientMessageID,
		Mode:            strings.TrimSpace(req.Mode),
		Skill:           strings.TrimSpace(req.Skill),
		MidTurnMode:     strings.TrimSpace(req.MidTurnMode),
		KeepApprovals:   req.KeepApprovals,
	}
	if req.Stream {
		family := req.Agents == "all" || r.URL.Query().Get("agents") == "all"
		beforeSeq := d.v1LastSeq(sid)
		l, stop, ok := d.v1PrepareStream(w, r, sid, family)
		if !ok {
			return
		}
		defer stop()
		res, fail := d.v1PostWithOpts(r, sid, agent, text, postOpts, mergedCtx, req.Focus, 0, files)
		if fail != nil {
			v1WritePostFail(w, fail)
			return
		}
		header := d.v1ConversationViewFor(r, sid, agent)
		header["status"] = "running"
		header["message"] = res["message"]
		d.v1RunPreparedStream(w, r, sid, beforeSeq, family, header, l)
		return
	}
	v1HoldOpen(w, req.Wait)
	res, fail := d.v1PostWithOpts(r, sid, agent, text, postOpts, mergedCtx, req.Focus, req.Wait, files)
	if fail != nil {
		v1WritePostFail(w, fail)
		return
	}
	res["conversation"] = sid
	v1OK(w, http.StatusOK, res)
}

func (d *Daemon) v1ListMessages(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	include := strings.TrimSpace(r.URL.Query().Get("include"))
	if include != "" && include != "parts" && include != "all" {
		v1Invalid(w, r, "include", "omit or set to parts")
		return
	}
	var after uint64
	if v := r.URL.Query().Get("after"); v != "" {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			v1Invalid(w, r, "after", "a message id")
			return
		}
		after = n
	}
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			v1Invalid(w, r, "limit", "1 to 100")
			return
		}
		limit = n
	}
	st, err := d.sessionStore.State(sid)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "conversation_not_found", Message: "no conversation with this id for this key"})
		return
	}
	snap := st.Snapshot()
	clientIDs := st.ClientMessageIDs()
	d.noteMemoryActivity()
	if include == "parts" || include == "all" {
		data, next := d.v1BuildRichMessages(sid, agent, snap, after, limit)
		for _, item := range data {
			if seq, ok := item["seq"].(uint64); ok && clientIDs[seq] != "" {
				item["client_message_id"] = clientIDs[seq]
			}
		}
		out := d.v1ConversationViewWithSnap(r, sid, agent, &snap)
		out["data"] = data
		out["next_cursor"] = next
		v1OKCompressed(w, r, http.StatusOK, out)
		return
	}
	var out []v1Message
	more := false
	for _, m := range d.v1History(sid, &snap) {
		if m.Seq <= after || (m.Role != "user" && m.Role != "assistant") || strings.TrimSpace(m.Content) == "" && len(m.Attachments) == 0 {
			continue
		}
		if len(out) == limit {
			more = true
			break
		}
		msg := v1MessageOf(m)
		msg.ClientID = clientIDs[m.Seq]
		out = append(out, msg)
	}
	var next any
	if more {
		next = out[len(out)-1].ID
	}
	v1OKCompressed(w, r, http.StatusOK, map[string]any{"data": nonNil(out), "next_cursor": next})
}

func (d *Daemon) v1Cancel(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	if v1IsRun(sid) {
		d.v1CancelRun(sid)
		v1OK(w, http.StatusOK, d.v1ConversationView(sid, agent))
		return
	}
	d.v1SupersedePendingApprovals(r, sid, agent)
	x := d.v1Call(r, http.MethodPost, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+url.PathEscape(sid)+"/abort", nil, map[string]any{})
	if x.Status >= 300 {
		v1Relay(w, r, x)
		return
	}
	v1OK(w, http.StatusOK, d.v1ConversationView(sid, agent))
}

type v1DecisionReq struct {
	Decision string          `json:"decision"`
	Reason   string          `json:"reason"`
	Answer   json.RawMessage `json:"answer"`
	Output   any             `json:"output"`
	Error    string          `json:"error"`
	Secret   *string         `json:"secret"`
	Mode     string          `json:"mode"`
	Wait     int             `json:"wait"`
	Stream   bool            `json:"stream"`
	Agents   string          `json:"agents"`
}

func (d *Daemon) v1Approve(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "approval")
	var req v1DecisionReq
	if !v1Decode(w, r, &req) {
		return
	}
	answer, ok := v1ParseAnswer(req.Answer)
	if !ok {
		v1Invalid(w, r, "answer", "a string, an array of strings (several choices) or an object (a form)")
		return
	}
	if answer == nil {
		req.Answer = nil
	}
	decision := req.Decision
	reason := req.Reason
	if decision == "" {
		if req.Answer != nil {
			decision = "approve"
			reason = answer.text
		} else if req.Output != nil {
			decision = "approve"
		} else if req.Error != "" {
			decision = "deny"
			reason = req.Error
		} else if req.Secret != nil {
			decision = "approve"
		}
	}
	if reason == "" && req.Answer != nil {
		reason = answer.text
	}
	if req.Output != nil && reason == "" {
		switch v := req.Output.(type) {
		case string:
			reason = v
		default:
			raw, err := json.Marshal(v)
			if err != nil {
				v1Invalid(w, r, "output", "valid JSON value")
				return
			}
			reason = string(raw)
		}
	}
	if decision == "approved_always" {
		decision = "approve_always"
	}
	if decision != "approve" && decision != "approve_always" && decision != "deny" {
		v1Invalid(w, r, "decision", "approve, approve_always or deny (or provide answer / output)")
		return
	}
	if req.Wait < 0 || req.Wait > v1MaxWait {
		v1Invalid(w, r, "wait", "0 to 100 seconds")
		return
	}
	if req.Stream && req.Wait > 0 {
		v1Invalid(w, r, "wait", "not with stream: the stream ends when the turn does")
		return
	}
	if req.Agents != "" && req.Agents != "all" {
		v1Invalid(w, r, "agents", "omit or set to all")
		return
	}
	if len(req.Mode) > 64 {
		v1Invalid(w, r, "mode", "at most 64 characters")
		return
	}
	if _, delegated := v1Scopes(v1PrincipalOf(r.Context())); delegated && (decision == "approve" || decision == "approve_always") {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "approve_in_app", Message: "a connected application may deny an action but never approve it; the person approves it in the app"})
		return
	}
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	trimmedMode := strings.TrimSpace(req.Mode)
	if !d.v1ValidateAgentMode(w, r, agent, trimmedMode) {
		return
	}
	maxReason := 1000
	if req.Answer != nil || req.Output != nil {
		maxReason = v1MaxContent
	}
	if len(reason) > maxReason {
		field := "reason"
		switch {
		case req.Reason != "":
		case req.Answer != nil:
			field = "answer"
		case req.Output != nil:
			field = "output"
		case req.Error != "":
			field = "error"
		}
		v1Invalid(w, r, field, "at most "+strconv.Itoa(maxReason)+" characters")
		return
	}
	if d.sessionStore != nil {
		_ = d.sessionStore.FlushPending(r.Context())
	}
	_, _, pending := d.v1Progress(sid, 0)
	var target *v1Approval
	for i := range pending {
		if pending[i].ID == id {
			target = &pending[i]
		}
	}
	if seq := d.v1DecidedAt(sid, id, decision); target == nil && seq > 0 && !req.Stream {
		// The same decision sent again, by a caller that did not read the first answer.
		v1HoldOpen(w, req.Wait)
		d.v1CloseCutTurn(r.Context(), agent, sid, userIDOf(r.Context()), seq)
		out := d.v1ConversationViewFor(r, sid, agent)
		if req.Wait > 0 {
			for k, v := range d.v1Await(r, sid, seq, "", req.Wait) {
				out[k] = v
			}
		}
		v1OK(w, http.StatusOK, out)
		return
	}
	if !v1ApprovalRe.MatchString(id) || target == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "approval_not_found", Message: "no action waiting with this id in this conversation"})
		return
	}
	if trimmedMode != "" && target.ResponseType != "plan" && target.Kind != "mode_switch" {
		v1Invalid(w, r, "mode", "only a plan approval switches modes")
		return
	}
	if req.Secret != nil && target.ResponseType != "secret" {
		v1Invalid(w, r, "secret", "only on a question with response_type secret")
		return
	}
	if answer != nil {
		if field, why := answer.fits(target); field != "" {
			v1Invalid(w, r, field, why)
			return
		}
	}
	if target.ResponseType == "secret" && decision != "deny" {
		if req.Answer != nil {
			v1Invalid(w, r, "answer", "send the value in secret: an answer is recorded in the conversation")
			return
		}
		if req.Secret == nil || strings.TrimSpace(*req.Secret) == "" {
			v1Invalid(w, r, "secret", "the value to store, required to approve a question with response_type secret")
			return
		}
		if len(*req.Secret) > v1MaxSecret {
			v1Invalid(w, r, "secret", "at most "+strconv.Itoa(v1MaxSecret)+" bytes")
			return
		}
		app := target.targetApp
		if app == "" {
			app = agent
		}
		uid, _, err := d.sessionOwnerApp(sid)
		if err != nil || uid == "" {
			v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "conversation_not_found", Message: "no conversation with this id for this key"})
			return
		}
		d.ensureSecretStore().set(uid, app, target.SecretKey, *req.Secret)
		d.repushChannelTriggers(app, uid, bearerToken(r))
		reason = ""
	}
	if target.ResponseType == "connect" && decision != "deny" {
		app := target.targetApp
		if app == "" {
			app = agent
		}
		if declared, connected := d.v1ConnectorConnected(r, app, target.Connector); declared && !connected {
			v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "connector_not_connected",
				Message: "connect " + target.Connector + " first with POST /v1/agents/" + app + "/connectors/" + target.Connector + "/connect, then approve"})
			return
		}
	}
	internalAction := decision
	if decision == "approve_always" {
		internalAction = "approved_always"
	}
	beforeSeq := d.v1LastSeq(sid)
	switches := trimmedMode != "" && (decision == "approve" || decision == "approve_always") && d.sessionStore != nil
	previousMode := ""
	if switches {
		if st, err := d.sessionStore.State(sid); err == nil && st != nil {
			st.RLock()
			previousMode = st.ActiveMode
			st.RUnlock()
		}
		if previousMode == "" && d.appMgr != nil {
			if def, derr := d.appMgr.GetManifest(r.Context(), agent); derr == nil && def != nil && def.Runtime != nil {
				previousMode = def.Runtime.DefaultMode
			}
		}
	}
	switchMode := func(to string) {
		modeLabel := to
		if d.appMgr != nil {
			if def, derr := d.appMgr.GetManifest(r.Context(), agent); derr == nil && def != nil && def.Runtime != nil {
				modeLabel = labelOf(def.Runtime.Modes, to)
			}
		}
		_, _ = d.sessionStore.AppendDurable(r.Context(), sessionstore.Event{
			Type:      sessionstore.EventSystemMessage,
			SessionID: sid,
			AppID:     agent,
			UserID:    v1Caller(v1PrincipalOf(r.Context())),
			Message: &sessionstore.MessagePayload{
				Role:    "system",
				Content: "Mode switched to: " + to,
				Extra: map[string]any{
					"source":     "mode_switch",
					"mode_id":    to,
					"mode_label": modeLabel,
					"position":   "append",
				},
			},
		})
	}
	approve := func() v1Reply {
		if switches {
			switchMode(trimmedMode)
		}
		x := d.v1Call(r, http.MethodPost, "/api/apps/"+url.PathEscape(agent)+"/approve", nil,
			map[string]any{"session_id": sid, "approval_id": id, "action": internalAction, "reason": reason})
		if x.Status >= 300 && switches && previousMode != "" && previousMode != trimmedMode {
			switchMode(previousMode)
		}
		return x
	}
	if req.Stream {
		family := req.Agents == "all" || r.URL.Query().Get("agents") == "all"
		l, stop, ok := d.v1PrepareStream(w, r, sid, family)
		if !ok {
			return
		}
		defer stop()
		x := approve()
		if x.Status >= 300 {
			v1Relay(w, r, x)
			return
		}
		header := d.v1ConversationViewFor(r, sid, agent)
		d.v1RunPreparedStream(w, r, sid, beforeSeq, family, header, l)
		return
	}
	v1HoldOpen(w, req.Wait)
	x := approve()
	if x.Status >= 300 {
		v1Relay(w, r, x)
		return
	}
	out := d.v1ConversationViewFor(r, sid, agent)
	if req.Wait > 0 {
		for k, v := range d.v1Await(r, sid, beforeSeq, "", req.Wait) {
			out[k] = v
		}
	}
	v1OK(w, http.StatusOK, out)
}

const v1MaxSecret = 16384

func (d *Daemon) v1ConnectorConnected(r *http.Request, appID, connector string) (declared, connected bool) {
	sc, ok := d.mcpServers(appID)[connector]
	if !ok || !sc.Auth.PerUser() {
		return false, false
	}
	if d.mcpOAuth == nil {
		return true, false
	}
	provider := d.mcpOAuth.ProviderKeyResolved(r.Context(), sc.Auth, appID, connector)
	return true, d.mcpOAuth.HasValidToken(r.Context(), v1Caller(v1PrincipalOf(r.Context())), provider)
}

type v1Answer struct {
	text  string
	picks []string
	form  map[string]any
}

func v1ParseAnswer(raw json.RawMessage) (*v1Answer, bool) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" {
		return nil, true
	}
	switch t[0] {
	case '"':
		var text string
		if json.Unmarshal(t, &text) != nil {
			return nil, false
		}
		return &v1Answer{text: text}, true
	case '[':
		var picks []string
		if json.Unmarshal(t, &picks) != nil {
			return nil, false
		}
		out, _ := json.Marshal(picks)
		return &v1Answer{text: string(out), picks: nonNil(picks)}, true
	case '{':
		var form map[string]any
		if json.Unmarshal(t, &form) != nil {
			return nil, false
		}
		out, _ := json.Marshal(form)
		return &v1Answer{text: string(out), form: form}, true
	}
	return nil, false
}

func (a *v1Answer) fits(q *v1Approval) (field, why string) {
	switch {
	case a.picks != nil:
		choices := v1Strings(q.Choices)
		if q.Kind != "question" || len(choices) == 0 || q.AllowMultiple == nil || !*q.AllowMultiple {
			return "answer", "an array answers a question with allow_multiple choices; send a string otherwise"
		}
		if q.MinSelect > 0 && len(a.picks) < q.MinSelect {
			return "answer", "at least " + strconv.Itoa(q.MinSelect) + " choices"
		}
		if q.MaxSelect > 0 && len(a.picks) > q.MaxSelect {
			return "answer", "at most " + strconv.Itoa(q.MaxSelect) + " choices"
		}
		if q.AllowCustom != nil && !*q.AllowCustom {
			for _, p := range a.picks {
				if !slices.Contains(choices, p) {
					return "answer", strconv.Quote(p) + " is not one of the choices"
				}
			}
		}
	case a.form != nil:
		var fields []map[string]any
		if raw, err := json.Marshal(q.Form); err == nil {
			_ = json.Unmarshal(raw, &fields)
		}
		if q.Kind != "question" || len(fields) == 0 {
			return "answer", "an object answers a question with a form; send a string otherwise"
		}
		for _, m := range fields {
			name, _ := m["name"].(string)
			if name == "" {
				continue
			}
			v := a.form[name]
			if v1FormValueEmpty(v) {
				if required, _ := m["required"].(bool); required {
					return "answer." + name, "required"
				}
				continue
			}
			if why := v1FormFieldFits(m, v); why != "" {
				return "answer." + name, why
			}
		}
	}
	return "", ""
}

func v1Strings(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s, ok := it.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
