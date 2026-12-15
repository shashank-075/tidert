package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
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
	ID        string  `json:"id"`
	Role      string  `json:"role"`
	Content   string  `json:"content"`
	CreatedAt string  `json:"created_at,omitempty"`
	From      *v1From `json:"from,omitempty"`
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
	ID        string         `json:"id"`
	Kind      string         `json:"kind,omitempty"`
	Action    string         `json:"action"`
	Params    map[string]any `json:"params,omitempty"`
	Risk      string         `json:"risk,omitempty"`
	CreatedAt string         `json:"created_at,omitempty"`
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
	if err != nil {
		return running, nil, nil
	}
	snap := st.Snapshot()
	for _, m := range sessionstore.ClientMessages(snap.Messages) {
		if m.Seq > after && m.Role == "assistant" && strings.TrimSpace(m.Content) != "" {
			replies = append(replies, v1MessageOf(m))
		}
	}
	folder := d.sessionFolder(sid)
	for _, a := range snap.Approvals {
		if a.Status == "pending" || a.Status == "" {
			params, _ := paramsInFolder(a.ToolParams, folder).(map[string]any)
			pending = append(pending, v1Approval{ID: a.ID, Kind: a.Kind, Action: a.ToolName, Params: params, Risk: a.RiskLevel, CreatedAt: v1Nano(a.CreatedAt)})
		}
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i].CreatedAt < pending[j].CreatedAt })
	return running, replies, pending
}

var v1RetryableErrors = map[string]bool{
	"rate_limited": true, "service_unavailable": true, "network_error": true, "timeout": true,
	"provider_error": true, "session_busy": true, "turn_stalled": true,
}

func (d *Daemon) v1LastError(sid string, after uint64, replies []v1Message) map[string]any {
	st, err := d.sessionStore.State(sid)
	if err != nil {
		return nil
	}
	snap := st.Snapshot()
	var last *sessionstore.ErrorEntry
	for i := range snap.Errors {
		if snap.Errors[i].Seq > after {
			last = &snap.Errors[i]
		}
	}
	if last == nil {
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
	msg := strings.TrimSpace(last.Message)
	if msg == "" {
		msg = "the agent stopped on an error"
	}
	if len([]rune(msg)) > 500 {
		msg = string([]rune(msg)[:500])
	}
	return map[string]any{"code": code, "message": msg, "retryable": v1RetryableErrors[code], "at": v1Nano(last.TsUnixNano)}
}

func v1MessageOf(m sessionstore.Message) v1Message {
	return v1Message{ID: strconv.FormatUint(m.Seq, 10), Role: m.Role, Content: m.Content, CreatedAt: v1Nano(m.TsUnixNano), From: v1FromOf(m.Author)}
}

func v1Nano(ns int64) string {
	if ns <= 0 {
		return ""
	}
	return v1Time(time.Unix(0, ns))
}

func v1Status(running bool, pending []v1Approval) string {
	switch {
	case len(pending) > 0:
		return "waiting_approval"
	case running:
		return "running"
	}
	return "idle"
}

func (d *Daemon) v1ConversationView(sid, agent string) map[string]any {
	running, _, pending := d.v1Progress(sid, 0)
	out := map[string]any{"id": v1PublicID(sid), "agent": agent, "status": v1Status(running, pending), "pending_approvals": nonNil(pending)}
	if root, _, isRun := v1SplitRun(sid); isRun {
		run := d.v1RunOf(sid)
		out["parent"], out["run"] = root, run
		if s, _ := run["status"].(string); s != "" && len(pending) == 0 {
			out["status"] = s
		}
	}
	if !running && len(pending) == 0 {
		_, replies, _ := d.v1Progress(sid, 0)
		if failure := d.v1LastError(sid, 0, replies); failure != nil {
			out["status"], out["last_error"] = "failed", failure
		}
	}
	if st, err := d.sessionStore.State(sid); err == nil {
		st.RLock()
		out["title"] = st.Title
		out["created_at"] = v1Nano(st.StartedAtNano)
		st.RUnlock()
	}
	return out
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
		settled := !running && (len(replies) > 0 || time.Since(started) > 3*time.Second)
		if len(pending) > 0 || settled || time.Now().After(deadline) || r.Context().Err() != nil {
			out := map[string]any{"status": v1Status(running, pending), "replies": nonNil(replies), "pending_approvals": nonNil(pending)}
			if settled && len(pending) == 0 {
				out["status"] = "completed"
				if failure := d.v1LastError(sid, seq, replies); failure != nil && (seq > 0 || clientID == "") {
					out["status"], out["error"] = "failed", failure
				}
			}
			if n := len(replies); n > 0 {
				out["reply"] = replies[n-1].Content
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
	Agent   string                `json:"agent"`
	Model   string                `json:"model"`
	Title   string                `json:"title"`
	Message string                `json:"message"`
	Context map[string]any        `json:"context"`
	Focus   *harness.FocusRequest `json:"focus"`
	Wait    int                   `json:"wait"`
	Stream  bool                  `json:"stream"`

	Attachments []v1Attachment `json:"attachments"`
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
	case len(req.Message) > v1MaxContent:
		v1Invalid(w, r, "message", "at most 100000 characters")
		return
	case req.Wait < 0 || req.Wait > v1MaxWait:
		v1Invalid(w, r, "wait", "0 to 100 seconds")
		return
	case !v1Context(w, r, req.Context):
		return
	case !v1Focus(w, r, req.Focus):
		return
	case req.Stream && req.Message == "":
		v1Invalid(w, r, "stream", "needs a message to answer")
		return
	case req.Stream && req.Wait > 0:
		v1Invalid(w, r, "wait", "not with stream: the stream ends when the turn does")
		return
	}
	if req.Message != "" && d.v1RefuseRestarting(w, r) {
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
	body := map[string]any{"title": req.Title}
	if req.Model != "" {
		body["model"] = req.Model
	}
	if req.Context != nil {
		body["client_context"] = req.Context
	}
	creator := r
	if req.Message != "" {
		creator = r.WithContext(withFirstMessageFollowing(r.Context()))
	}
	x := d.v1Call(creator, http.MethodPost, "/api/apps/"+url.PathEscape(req.Agent)+"/sessions", nil, body)
	if x.Status != http.StatusCreated && x.Status != http.StatusOK {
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
	out := d.v1ConversationView(made.SessionID, req.Agent)
	if p.User != nil {
		out["user"] = v1UserOf(p.User, p.UserCreated)
	}
	if req.Stream {
		d.v1StreamFromStart(w, r, made.SessionID, out, func() map[string]any {
			_, fail := d.v1Post(r, made.SessionID, req.Agent, req.Message, req.Context, req.Focus, 0, files)
			if fail != nil {
				delete(fail, "status")
			}
			return fail
		})
		return
	}
	if req.Message != "" {
		res, fail := d.v1Post(r, made.SessionID, req.Agent, req.Message, req.Context, req.Focus, req.Wait, files)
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
		UpdatedAt string `json:"updated_at,omitempty"`
		updated   string
	}
	var rows []row
	for _, a := range agents {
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
			rows = append(rows, row{ID: id, Agent: a, Title: title, UpdatedAt: upd, updated: upd})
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
	v1OK(w, http.StatusOK, map[string]any{"data": nonNil(rows[offset:end]), "next_cursor": next})
}

func (d *Daemon) v1GetConversation(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	v1OK(w, http.StatusOK, d.v1ConversationView(sid, agent))
}

func (d *Daemon) v1DeleteConversation(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok || v1RefuseRun(w, r, sid, "delete") {
		return
	}
	x := d.v1Call(r, http.MethodDelete, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+sid, nil, nil)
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
	Content     string                `json:"content"`
	Context     map[string]any        `json:"context"`
	Focus       *harness.FocusRequest `json:"focus"`
	Wait        int                   `json:"wait"`
	Attachments []v1Attachment        `json:"attachments"`
}

// v1Post sends one user message through the app's own route (plans, quotas and
// visitor limits apply), then waits for the answer if asked.
func (d *Daemon) v1Post(r *http.Request, sid, agent, content string, ctx map[string]any, focus *harness.FocusRequest, wait int, files []sessionstore.BlobRef) (map[string]any, map[string]any) {
	body := map[string]any{"content": content, "client_message_id": uuid.NewString()}
	if len(files) > 0 {
		body["attachments"] = files
	}
	if ctx != nil {
		body["client_context"] = ctx
	}
	if focus != nil {
		body["focus"] = focus
	}
	x := d.v1Call(r, http.MethodPost, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+sid+"/messages", nil, body)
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
	}
	_ = x.decode(&sent)
	out := map[string]any{"message": map[string]any{"id": strconv.FormatUint(sent.Seq, 10), "role": "user", "queued": sent.Status == "queued"}}
	queuedID := ""
	if sent.Seq == 0 {
		queuedID, _ = body["client_message_id"].(string)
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

type v1Recorder struct {
	h      http.Header
	status int
	body   []byte
}

func (x *v1Recorder) Header() http.Header         { return x.h }
func (x *v1Recorder) WriteHeader(s int)           { x.status = s }
func (x *v1Recorder) Write(b []byte) (int, error) { x.body = append(x.body, b...); return len(b), nil }

// v1HoldOpen keeps the connection open while the answer is awaited: the
// server's write timeout can be shorter than what the caller asked to wait.
func v1HoldOpen(w http.ResponseWriter, wait int) {
	if wait > 0 {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Duration(wait)*time.Second + v1AnswerMargin))
	}
}

func (d *Daemon) v1SendMessage(w http.ResponseWriter, r *http.Request) {
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok || v1RefuseRun(w, r, sid, "write to") || d.v1RefuseRestarting(w, r) {
		return
	}
	var req v1SendReq
	if !v1Decode(w, r, &req) {
		return
	}
	switch {
	case strings.TrimSpace(req.Content) == "":
		v1Invalid(w, r, "content", "required")
		return
	case len(req.Content) > v1MaxContent:
		v1Invalid(w, r, "content", "at most 100000 characters")
		return
	case req.Wait < 0 || req.Wait > v1MaxWait:
		v1Invalid(w, r, "wait", "0 to 100 seconds")
		return
	case !v1Context(w, r, req.Context):
		return
	case !v1Focus(w, r, req.Focus):
		return
	}
	files, ok := d.v1Attachments(w, r, req.Attachments)
	if !ok {
		return
	}
	v1HoldOpen(w, req.Wait)
	res, fail := d.v1Post(r, sid, agent, req.Content, req.Context, req.Focus, req.Wait, files)
	if fail != nil {
		status, _ := fail["status"].(int)
		delete(fail, "status")
		if ra, ok := fail["retry_after_seconds"].(float64); ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(ra)))
		}
		writeJSON(w, status, map[string]any{"error": fail})
		return
	}
	res["conversation"] = sid
	v1OK(w, http.StatusOK, res)
}

func (d *Daemon) v1ListMessages(w http.ResponseWriter, r *http.Request) {
	sid, _, ok := d.v1Conversation(w, r)
	if !ok {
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
	var out []v1Message
	more := false
	for _, m := range sessionstore.ClientMessages(snap.Messages) {
		if m.Seq <= after || (m.Role != "user" && m.Role != "assistant") || strings.TrimSpace(m.Content) == "" {
			continue
		}
		if len(out) == limit {
			more = true
			break
		}
		out = append(out, v1MessageOf(m))
	}
	var next any
	if more {
		next = out[len(out)-1].ID
	}
	v1OK(w, http.StatusOK, map[string]any{"data": nonNil(out), "next_cursor": next})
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
	x := d.v1Call(r, http.MethodPost, "/api/apps/"+url.PathEscape(agent)+"/sessions/"+sid+"/abort", nil, map[string]any{})
	if x.Status >= 300 {
		v1Relay(w, r, x)
		return
	}
	v1OK(w, http.StatusOK, d.v1ConversationView(sid, agent))
}

type v1DecisionReq struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func (d *Daemon) v1Approve(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "approval")
	var req v1DecisionReq
	if !v1Decode(w, r, &req) {
		return
	}
	if req.Decision != "approve" && req.Decision != "deny" {
		v1Invalid(w, r, "decision", "approve or deny")
		return
	}
	if _, delegated := v1Scopes(v1PrincipalOf(r.Context())); delegated && req.Decision == "approve" {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "approve_in_app", Message: "a connected application may deny an action but never approve it; the person approves it in the app"})
		return
	}
	sid, agent, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	if len(req.Reason) > 1000 {
		v1Invalid(w, r, "reason", "at most 1000 characters")
		return
	}
	_, _, pending := d.v1Progress(sid, 0)
	found := false
	for _, a := range pending {
		found = found || a.ID == id
	}
	if !v1ApprovalRe.MatchString(id) || !found {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "approval_not_found", Message: "no action waiting with this id in this conversation"})
		return
	}
	x := d.v1Call(r, http.MethodPost, "/api/apps/"+url.PathEscape(agent)+"/approve", nil,
		map[string]any{"session_id": sid, "approval_id": id, "action": req.Decision, "reason": req.Reason})
	if x.Status >= 300 {
		v1Relay(w, r, x)
		return
	}
	v1OK(w, http.StatusOK, d.v1ConversationView(sid, agent))
}
