package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/subagent"
)

type v1RunInbox interface {
	Deliver(root, runID string, put func() error) error
	AttachUnread(fn func(root, runID string))
}

var errRunNotStarted = errors.New("the run has not started yet")

func (d *Daemon) v1SendToRun(w http.ResponseWriter, r *http.Request, sid, agent string) {
	inbox, ok := d.agents.(v1RunInbox)
	if !ok || d.agents == nil {
		v1RefuseRun(w, r, sid, "write to")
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
	text, field := req.Content, "content"
	if text == "" {
		text, field = req.Message, "message"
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
	case req.Stream:
		v1Invalid(w, r, "stream", "not on a sub-agent's run: follow GET /v1/conversations/{conversation}/events")
		return
	case req.Wait != 0:
		v1Invalid(w, r, "wait", "not on a sub-agent's run: follow GET /v1/conversations/{conversation}/events")
		return
	case req.Mode != "":
		v1Invalid(w, r, "mode", "not on a sub-agent's run")
		return
	case req.Skill != "":
		v1Invalid(w, r, "skill", "not on a sub-agent's run")
		return
	case req.MidTurnMode != "" && req.MidTurnMode != "inject":
		v1Invalid(w, r, "mid_turn_mode", "inject or omitted on a sub-agent's run: the run reads the message at its next step")
		return
	case req.SupersedeApprovals:
		v1Invalid(w, r, "supersede_approvals", "not on a sub-agent's run")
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
	cid := req.ClientMessageID
	if cid == "" {
		cid = uuid.NewString()
	}
	if done, ok := d.v1RunMessageAgain(sid, cid); ok {
		v1OK(w, http.StatusOK, done)
		return
	}
	root, runID, _ := v1SplitRun(sid)
	uid := v1Caller(v1PrincipalOf(r.Context()))
	err := inbox.Deliver(root, runID, func() error {
		st, err := d.sessionStore.State(sid)
		if err != nil || st == nil {
			return errRunNotStarted
		}
		st.RLock()
		started := len(st.Messages) > 0
		st.RUnlock()
		if !started {
			return errRunNotStarted
		}
		if _, ok := d.v1RunMessageAgain(sid, cid); ok {
			return nil
		}
		return d.appendInject(sid, agent, uid, cid, text, "", len(files), nil, files)
	})
	switch {
	case errors.Is(err, subagent.ErrNotFound), errors.Is(err, subagent.ErrNotRunning), errors.Is(err, errRunNotStarted):
		v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "run_not_running",
			Message: "this sub-agent's run is not running: it has not started yet or it has ended. Write to its parent conversation instead"})
		return
	case err != nil:
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	if done, ok := d.v1RunMessageAgain(sid, cid); ok {
		v1OK(w, http.StatusOK, done)
		return
	}
	v1OK(w, http.StatusOK, v1RunMessageView(sid, map[string]any{"id": "0", "role": "user", "queued": true, "client_message_id": cid}))
}

func (d *Daemon) v1RunMessageAgain(sid, cid string) (map[string]any, bool) {
	if entry, ok := d.v1QueueEntryOf(sid, cid); ok {
		return v1RunMessageView(sid, map[string]any{"id": "0", "role": "user", "queued": true, "client_message_id": cid,
			"queue_id": entry.ID, "position": entry.Position}), true
	}
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return nil, false
	}
	if seq, ok := st.SeenClientMessage(cid); ok {
		return v1RunMessageView(sid, map[string]any{"id": strconv.FormatUint(seq, 10), "role": "user", "queued": false, "client_message_id": cid}), true
	}
	return nil, false
}

func v1RunMessageView(sid string, msg map[string]any) map[string]any {
	return map[string]any{"message": msg, "status": "running", "conversation": v1PublicID(sid)}
}

func (d *Daemon) cancelUnreadRunMessages(root, runID string) {
	if d == nil || d.sessionStore == nil {
		return
	}
	sid := root + sessionstore.SubAgentSep + runID
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return
	}
	type unread struct{ app, uid, cid string }
	var todo []unread
	st.RLock()
	for _, e := range st.Queue {
		if e.Inject && e.Status == "queued" {
			cid := e.CorrelationID
			if cid == "" {
				cid = e.ID
			}
			todo = append(todo, unread{st.AppID, st.UserID, cid})
		}
	}
	st.RUnlock()
	for _, u := range todo {
		d.emitQueueCancelled(sid, u.app, u.uid, u.cid)
	}
}

func (d *Daemon) v1ChildApprovals(root string) []map[string]any {
	out := []map[string]any{}
	st, err := d.sessionStore.State(root)
	if err != nil || st == nil {
		return out
	}
	var live []sessionstore.ChildAgent
	st.RLock()
	for _, c := range st.Children {
		if s := v1RunStatus(c.Status); c.ChildSessionID != "" && (s == "running" || s == "queued") {
			live = append(live, c)
		}
	}
	st.RUnlock()
	for _, c := range live {
		cst, err := d.sessionStore.State(c.ChildSessionID)
		if err != nil || cst == nil {
			continue
		}
		for _, a := range d.v1PendingApprovals(c.ChildSessionID, cst) {
			out = append(out, map[string]any{"conversation": v1PublicID(c.ChildSessionID), "run": c.RunID, "agent": c.Kind, "approval": a})
		}
	}
	return out
}
