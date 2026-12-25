package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/toolname"
)

const (
	v1EventsHeartbeat = 15 * time.Second
	v1EventsMaxLife   = 30 * time.Minute
)

func v1PartsText(parts []sessionstore.MessagePart) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func v1PublicEvent(ev sessionstore.Event) (string, map[string]any, bool) {
	view, ok := ev.ClientView()
	if !ok {
		return "", nil, false
	}
	switch view.Type {
	case sessionstore.EventSystemMessage:
		if view.Message == nil || view.Message.Extra == nil {
			return "", nil, false
		}
		if src, _ := view.Message.Extra["source"].(string); src == "mode_switch" {
			modeID, _ := view.Message.Extra["mode_id"].(string)
			if modeID == "" {
				return "", nil, false
			}
			out := map[string]any{"mode": modeID}
			if label, _ := view.Message.Extra["mode_label"].(string); label != "" {
				out["label"] = label
			}
			return "mode.changed", out, true
		}
		return "", nil, false
	case sessionstore.EventUserMessage, sessionstore.EventAssistantMessage:
		m := view.Message
		if m == nil {
			return "", nil, false
		}
		content := m.Content
		if content == "" {
			content = v1PartsText(m.Parts)
		}
		if strings.TrimSpace(content) == "" && len(m.Attachments) == 0 {
			return "", nil, false
		}
		out := map[string]any{"role": m.Role, "content": content}
		if m.ClientMessageID != "" {
			out["client_message_id"] = m.ClientMessageID
		}
		if atts := v1AttachmentsOut(m.Attachments); len(atts) > 0 {
			out["attachments"] = atts
		}
		if from := v1FromOf(sessionstore.AgentAuthorOf(m.Extra)); from != nil {
			out["from"] = from
		}
		if m.Role == "assistant" && strings.TrimSpace(m.Reasoning) != "" {
			out["reasoning"] = m.Reasoning
		}
		return "message", out, true
	case sessionstore.EventAssistantReasoningDelta:
		if view.Message == nil {
			return "", nil, false
		}
		text := view.Message.Content + v1PartsText(view.Message.Parts)
		if text == "" {
			return "", nil, false
		}
		return "thinking.delta", map[string]any{"text": text}, true
	case sessionstore.EventAssistantDelta:
		if view.Message == nil {
			return "", nil, false
		}
		text := view.Message.Content + v1PartsText(view.Message.Parts)
		if text == "" {
			return "", nil, false
		}
		return "text.delta", map[string]any{"text": text}, true
	case sessionstore.EventToolCall:
		t := view.Tool
		if t == nil {
			return "", nil, false
		}
		if t.Status == "streaming" {
			name, _ := v1ShownTool(t.Name, t.Arguments)
			if name == "" || toolname.Canonicalize(name) == "context_builder.execute_tool" {
				return "", nil, false
			}
			out := map[string]any{"id": t.CallID, "name": name, "status": "streaming"}
			if t.Detail != "" {
				out["detail"] = t.Detail
			}
			if t.LiveTokens > 0 {
				out["live_tokens"] = t.LiveTokens
			}
			return "tool.progress", out, true
		}
		if t.Status != "pending" {
			return "", nil, false
		}
		name, args := v1ShownTool(t.Name, t.Arguments)
		return "tool.call", map[string]any{"id": t.CallID, "name": name, "arguments": nonNilMap(args)}, true
	case sessionstore.EventToolProgress:
		t := view.Tool
		if t == nil {
			return "", nil, false
		}
		name, _ := v1ShownTool(t.Name, t.Arguments)
		out := map[string]any{"id": t.CallID, "name": name}
		if t.Status != "" {
			out["status"] = t.Status
		}
		if t.Detail != "" {
			out["detail"] = t.Detail
		}
		if t.LiveTokens > 0 {
			out["live_tokens"] = t.LiveTokens
		}
		for _, k := range []string{"progress", "total"} {
			if n, ok := t.Metadata[k].(float64); ok {
				out[k] = n
			}
		}
		return "tool.progress", out, true
	case sessionstore.EventToolResult:
		t := view.Tool
		if t == nil {
			return "", nil, false
		}
		name, _ := v1ShownTool(t.Name, t.Arguments)
		out := map[string]any{"id": t.CallID, "name": name, "status": t.Status}
		if t.DurationMs > 0 {
			out["duration_ms"] = t.DurationMs
		}
		if text := v1PartsText(t.Parts); text != "" {
			out["output"] = text
		}
		if t.UnifiedDiff != "" {
			out["diff"] = t.UnifiedDiff
		} else if t.Diff != "" {
			out["diff"] = t.Diff
		}
		if len(t.Files) > 0 {
			out["files"] = t.Files
		}
		if screen := t.Screen(); screen != nil {
			out["screen"] = screen
		}
		if t.Error != "" {
			out["error"] = t.Error
		}
		return "tool.result", out, true
	case sessionstore.EventApprovalRequest:
		a := view.Approval
		if a == nil {
			return "", nil, false
		}
		out := map[string]any{"id": a.ID, "kind": a.Kind, "action": a.ToolName, "params": nonNilMap(a.ToolParams)}
		if a.RiskLevel != "" {
			out["risk"] = a.RiskLevel
		}
		if a.CallID != "" {
			out["call_id"] = a.CallID
		}
		if card, ok := a.Payload["card"].(string); ok && card != "" {
			out["card"] = card
		}
		if g, ok := a.Payload["guard"]; ok {
			out["guard"] = g
		}
		if a.Reason != "" && a.Kind != "question" {
			out["reason"] = a.Reason
		}
		if a.Kind == "question" {
			out["question"] = a.Reason
			for _, k := range []string{"response_type", "content", "steps", "approve_label", "deny_label", "choices", "recommended", "allow_multiple", "allow_custom", "min_select", "max_select", "default", "placeholder", "multiline", "accept_files", "connector", "secret_key", "help_url", "form"} {
				if v, ok := a.Payload[k]; ok {
					out[k] = v
				}
			}
		}
		if a.Kind == "mode_switch" {
			for _, k := range []string{"from", "to", "from_label", "to_label", "timeout_ms"} {
				if v, ok := a.Payload[k]; ok {
					out[k] = v
				}
			}
		}
		return "approval.requested", out, true
	case sessionstore.EventApprovalGranted, sessionstore.EventApprovalDenied:
		if view.Approval == nil {
			return "", nil, false
		}
		decision := "approved"
		if view.Type == sessionstore.EventApprovalDenied {
			decision = "denied"
			if view.Approval.Status == sessionstore.ApprovalAnswered {
				decision = "answered"
			}
		}
		out := map[string]any{"id": view.Approval.ID, "decision": decision}
		if view.Type == sessionstore.EventApprovalGranted && view.Approval.Status == "approved_always" {
			out["scope"] = "session"
		}
		if view.Approval.Reason != "" {
			out["reason"] = view.Approval.Reason
		}
		return "approval.resolved", out, true
	case sessionstore.EventTurnStarted:
		return "turn.started", map[string]any{}, true
	case sessionstore.EventSessionInterrupt:
		return "turn.ended", map[string]any{"status": "interrupted"}, true
	case sessionstore.EventTurnEnded:
		out := map[string]any{}
		if view.Turn != nil && view.Turn.Status != "" {
			out["status"] = view.Turn.Status
		}
		return "turn.ended", out, true
	case sessionstore.EventAgentSpawn, sessionstore.EventAgentProgress, sessionstore.EventAgentResult:
		return v1AgentEvent(view)
	case sessionstore.EventWorkspaceWrite, sessionstore.EventWorkspaceEdit, sessionstore.EventWorkspaceDelete:
		if view.Workspace == nil || view.Workspace.Path == "" {
			return "", nil, false
		}
		action := "modified"
		switch view.Type {
		case sessionstore.EventWorkspaceWrite:
			if view.Workspace.BaselineHash == "" {
				action = "created"
			}
		case sessionstore.EventWorkspaceDelete:
			action = "deleted"
		}
		out := map[string]any{"path": view.Workspace.Path, "action": action}
		if view.Workspace.Bytes > 0 {
			out["size"] = view.Workspace.Bytes
		}
		return "file.changed", out, true
	case sessionstore.EventGoalSet:
		if view.Message == nil || strings.TrimSpace(view.Message.Content) == "" {
			return "", nil, false
		}
		return "plan.updated", map[string]any{"goal": view.Message.Content}, true
	case sessionstore.EventTodoAdded, sessionstore.EventTodoUpdated:
		if view.Todo == nil || view.Todo.ID == "" {
			return "", nil, false
		}
		todo := map[string]any{"id": view.Todo.ID, "status": view.Todo.Status}
		if view.Todo.Text != "" {
			todo["title"] = view.Todo.Text
		}
		return "plan.updated", map[string]any{"todo": todo}, true
	case sessionstore.EventContextCompacting:
		out := map[string]any{}
		if view.CtxCompact != nil {
			if view.CtxCompact.CutoffSeq > 0 {
				out["cutoff_seq"] = view.CtxCompact.CutoffSeq
			}
			if view.CtxCompact.Reason != "" {
				out["reason"] = view.CtxCompact.Reason
			}
			if view.CtxCompact.Strategy != "" {
				out["strategy"] = view.CtxCompact.Strategy
			}
			if view.CtxCompact.TokensBefore > 0 {
				out["used_tokens"] = view.CtxCompact.TokensBefore
			} else if view.CtxCompact.MeasuredTokens > 0 {
				out["used_tokens"] = view.CtxCompact.MeasuredTokens
			}
		}
		return "context.compacting", out, true
	case sessionstore.EventContextCompacted:
		if view.CtxCompact == nil {
			return "", nil, false
		}
		out := map[string]any{"cutoff_seq": view.CtxCompact.CutoffSeq}
		if view.CtxCompact.NewContextTokens > 0 {
			out["used_tokens"] = view.CtxCompact.NewContextTokens
		}
		if view.CtxCompact.TokensFreed > 0 {
			out["tokens_freed"] = view.CtxCompact.TokensFreed
		}
		return "context.compacted", out, true
	case sessionstore.EventCostUpdate, sessionstore.EventTokenUsage:
		if view.Cost == nil {
			return "", nil, false
		}
		out := map[string]any{}
		if view.Cost.TokensIn > 0 {
			out["input_tokens"] = view.Cost.TokensIn
		}
		if view.Cost.TokensOut > 0 {
			out["output_tokens"] = view.Cost.TokensOut
		}
		if view.Cost.ReasoningTokens > 0 {
			out["reasoning_tokens"] = view.Cost.ReasoningTokens
		}
		if view.Cost.CacheReadTokens > 0 {
			out["cache_read_tokens"] = view.Cost.CacheReadTokens
		}
		if view.Cost.CacheWriteTokens > 0 {
			out["cache_write_tokens"] = view.Cost.CacheWriteTokens
		}
		if view.Cost.ContextTokens > 0 {
			out["used_tokens"] = view.Cost.ContextTokens
		}
		if len(out) == 0 {
			return "", nil, false
		}
		return "usage.updated", out, true
	case sessionstore.EventContextTokens:
		return v1ContextEvent(view.CtxTokens)
	case sessionstore.EventSessionRenamed:
		if view.Meta == nil || strings.TrimSpace(view.Meta.Title) == "" {
			return "", nil, false
		}
		return "conversation.updated", map[string]any{"title": strings.TrimSpace(view.Meta.Title)}, true
	case sessionstore.EventBackgroundTask:
		if view.Background == nil || view.Background.TaskID == "" {
			return "", nil, false
		}
		out := map[string]any{"task_id": view.Background.TaskID, "status": view.Background.State}
		if view.Background.Tool != "" {
			out["tool"] = view.Background.Tool
		}
		if view.Background.Label != "" {
			out["label"] = view.Background.Label
		}
		if view.Background.Error != "" {
			out["error"] = view.Background.Error
		}
		return "task.updated", out, true
	case sessionstore.EventTurnRetry:
		if view.Retry == nil {
			return "", nil, false
		}
		out := map[string]any{
			"attempt":     view.Retry.Attempt,
			"max":         view.Retry.Max,
			"message":     v1PublicRetryMessage(view.Retry.Code, view.Retry.Message),
			"retry_in_ms": view.Retry.RetryInMs,
		}
		if view.Retry.Code != "" {
			out["code"] = view.Retry.Code
		}
		return "turn.retry", out, true
	case sessionstore.EventWidget:
		if view.Widget == nil || view.Widget.ID == "" {
			return "", nil, false
		}
		return "widget.updated", map[string]any{"id": view.Widget.ID, "kind": view.Widget.Kind, "state": nonNilMap(view.Widget.State)}, true
	case sessionstore.EventPreview:
		if view.Preview == nil || view.Preview.ID == "" {
			return "", nil, false
		}
		out := map[string]any{"id": view.Preview.ID}
		if view.Preview.URL != "" {
			out["url"] = view.Preview.URL
		}
		if view.Preview.Status != "" {
			out["status"] = view.Preview.Status
		}
		if len(view.Preview.Payload) > 0 {
			out["payload"] = view.Preview.Payload
		}
		return "preview.updated", out, true
	case sessionstore.EventMessageQueued:
		if view.Queue == nil || view.Queue.ID == "" {
			return "", nil, false
		}
		out := map[string]any{
			"action":   "queued",
			"id":       view.Queue.ID,
			"message":  view.Queue.Message,
			"position": view.Queue.Position,
		}
		if view.Queue.CorrelationID != "" {
			out["client_message_id"] = view.Queue.CorrelationID
		}
		if view.Queue.Inject {
			out["inject"] = true
		}
		if view.Queue.AttachmentCount > 0 {
			out["attachment_count"] = view.Queue.AttachmentCount
		}
		return "queue.updated", out, true
	case sessionstore.EventMessageStarted, sessionstore.EventMessageDone:
		cid := view.CorrelationID
		id := ""
		if view.Queue != nil {
			id = view.Queue.ID
			if cid == "" {
				cid = view.Queue.CorrelationID
			}
		}
		if id == "" && cid == "" {
			return "", nil, false
		}
		out := map[string]any{"action": "started"}
		if id != "" {
			out["id"] = id
		}
		if cid != "" {
			out["client_message_id"] = cid
		}
		return "queue.updated", out, true
	case sessionstore.EventMessageCancelled:
		cid := view.CorrelationID
		id := ""
		if view.Queue != nil {
			id = view.Queue.ID
			if cid == "" {
				cid = view.Queue.CorrelationID
			}
		}
		if id == "" && cid == "" {
			return "", nil, false
		}
		out := map[string]any{"action": "cancelled"}
		if id != "" {
			out["id"] = id
		}
		if cid != "" {
			out["client_message_id"] = cid
		}
		return "queue.updated", out, true
	case sessionstore.EventQueueCleared:
		return "queue.updated", map[string]any{"action": "cleared"}, true
	case sessionstore.EventError:
		e := view.Error
		if e == nil {
			return "", nil, false
		}
		code := e.Code
		if code == "" {
			code = "agent_error"
		}
		return "error", map[string]any{"code": code, "message": v1PublicErrorMessage(code, e.Message), "retryable": v1RetryableErrors[code]}, true
	}
	return "", nil, false
}

// v1ShownTool names the tool a call runs. An agent that finds its tools by
// search runs them through context_builder.execute_tool; a client wants the
// tool it ran (arguments.name) with its own parameters (arguments.params, an
// object or the JSON text of one), not the runtime's means of running it.
func v1ShownTool(name string, args map[string]any) (string, map[string]any) {
	if toolname.Canonicalize(name) != "context_builder.execute_tool" {
		return name, args
	}
	inner, _ := args["name"].(string)
	if inner == "" {
		return name, args
	}
	params := map[string]any{}
	switch p := args["params"].(type) {
	case map[string]any:
		params = p
	case string:
		_ = json.Unmarshal([]byte(p), &params)
	}
	return inner, params
}

func nonNilMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

func (d *Daemon) v1ConversationEvents(w http.ResponseWriter, r *http.Request) {
	sid, _, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	since, settled := v1Since(r), r.URL.Query().Get("until") == "settled"
	if r.URL.Query().Get("agents") == "all" {
		d.v1StreamFamily(w, r, sid, since, settled)
		return
	}
	d.v1StreamEvents(w, r, sid, since, settled)
}

type v1Live struct {
	mu   sync.Mutex
	evs  []sessionstore.Event
	wake chan struct{}
	stop func()
}

func (d *Daemon) v1Listen(sid string) (*v1Live, error) {
	l := &v1Live{wake: make(chan struct{}, 1)}
	sub, err := d.sessionStore.Subscribe(sid, func(ev sessionstore.Event) {
		l.mu.Lock()
		l.evs = append(l.evs, ev)
		l.mu.Unlock()
		select {
		case l.wake <- struct{}{}:
		default:
		}
	})
	if err != nil {
		return nil, err
	}
	l.stop = sub.Cancel
	return l, nil
}

func (l *v1Live) take() []sessionstore.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	batch := l.evs
	l.evs = nil
	return batch
}

func v1OpenStream(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(v1EventsMaxLife))
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
}

func v1EventSender(w io.Writer, sid, folder string, since uint64, settled bool) func(sessionstore.Event) bool {
	return v1EventSenderOpts(w, sid, folder, since, settled, false)
}

func v1EventSenderOpts(w io.Writer, sid, folder string, since uint64, settled, showInternal bool) func(sessionstore.Event) bool {
	last := since
	return func(ev sessionstore.Event) bool {
		if ev.Seq <= last || ev.SessionID != sid {
			return false
		}
		last = ev.Seq
		kind, data, ok := v1PublicEvent(ev)
		if !ok {
			return false
		}
		if !v1DecorateEventData(kind, data, folder, showInternal) {
			return false
		}
		v1ConversationEnvelope(data, ev)
		raw, err := json.Marshal(data)
		if err != nil {
			return false
		}
		fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, kind, raw)
		return settled && (kind == "turn.ended" || (kind == "approval.requested" && data["kind"] != "mode_switch"))
	}
}

func (d *Daemon) v1Pump(w http.ResponseWriter, r *http.Request, flusher http.Flusher, l *v1Live, send func(sessionstore.Event) bool) {
	heartbeat := time.NewTicker(v1EventsHeartbeat)
	defer heartbeat.Stop()
	deadline := time.NewTimer(v1EventsMaxLife)
	defer deadline.Stop()
	end := d.streams.soon()
	for {
		stop := false
		for _, ev := range l.take() {
			if send(ev) {
				stop = true
				break
			}
		}
		flusher.Flush()
		if stop {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-deadline.C:
			return
		case <-end:
			return
		case <-heartbeat.C:
			fmt.Fprint(w, ": ping\n\n")
		case <-l.wake:
		}
	}
}

func (d *Daemon) v1HasQueuedTurn(sid string) bool {
	if d == nil || d.sessionStore == nil || sid == "" {
		return false
	}
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return false
	}
	st.RLock()
	defer st.RUnlock()
	for _, q := range st.Queue {
		if q.Status == "queued" && !q.Inject {
			return true
		}
	}
	return false
}

func (d *Daemon) v1WrapSendForQueue(sid string, send func(sessionstore.Event) bool) func(sessionstore.Event) bool {
	return func(ev sessionstore.Event) bool {
		if !send(ev) {
			return false
		}
		if ev.Type == sessionstore.EventTurnEnded && d.v1HasQueuedTurn(sid) {
			return false
		}
		return true
	}
}

func (d *Daemon) v1StreamEvents(w http.ResponseWriter, r *http.Request, sid string, since uint64, settled bool) {
	flusher, ok := w.(http.Flusher)
	if !ok || d.sessionStore == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	l, err := d.v1Listen(sid)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable})
		return
	}
	defer l.stop()
	v1OpenStream(w)
	showInternal := r.URL.Query().Get("internal") == "true"
	send := d.v1WrapSendForQueue(sid, v1EventSenderOpts(w, sid, d.sessionFolder(sid), since, settled, showInternal))
	if err := d.sessionStore.FlushPending(r.Context()); err == nil && d.sessionPaths.Root != "" {
		if res, err := sessionstore.ReadJSONL(d.sessionPaths.EventsFile(sid), sessionstore.JSONLBestEffort, ""); err == nil {
			for _, ev := range res.Events {
				if send(ev) {
					flusher.Flush()
					return
				}
			}
		}
	}
	flusher.Flush()
	if r.URL.Query().Get("until") == "now" {
		return
	}
	d.v1Pump(w, r, flusher, l, send)
}

func (d *Daemon) v1StreamFromStart(w http.ResponseWriter, r *http.Request, sid string, conversation map[string]any, start func() (map[string]any, map[string]any)) {
	d.v1StreamFromStartOpts(w, r, sid, conversation, false, start)
}

func (d *Daemon) v1StreamFromStartOpts(w http.ResponseWriter, r *http.Request, sid string, conversation map[string]any, family bool, start func() (map[string]any, map[string]any)) {
	l, stop, ok := d.v1PrepareStream(w, r, sid, family)
	if !ok {
		return
	}
	defer stop()
	flusher, _ := w.(http.Flusher)
	res, fail := start()
	if fail == nil {
		conversation["status"] = "running"
		if m, ok := res["message"]; ok {
			conversation["message"] = m
		}
	}
	v1OpenStream(w)
	if raw, err := json.Marshal(conversation); err == nil {
		fmt.Fprintf(w, "event: conversation\ndata: %s\n\n", raw)
	}
	flusher.Flush()
	if fail != nil {
		raw, _ := json.Marshal(fail)
		fmt.Fprintf(w, "event: error\ndata: %s\n\n", raw)
		flusher.Flush()
		return
	}
	showInternal := r != nil && r.URL.Query().Get("internal") == "true"
	var send func(sessionstore.Event) bool
	if family {
		send = v1FamilySenderOpts(w, sid, d.sessionFolder, 0, true, showInternal)
	} else {
		send = v1EventSenderOpts(w, sid, d.sessionFolder(sid), 0, true, showInternal)
	}
	d.v1Pump(w, r, flusher, l, d.v1WrapSendForQueue(sid, send))
}

func (d *Daemon) v1PrepareStream(w http.ResponseWriter, r *http.Request, sid string, family bool) (*v1Live, func(), bool) {
	if _, ok := w.(http.Flusher); !ok || d.sessionStore == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return nil, nil, false
	}
	var (
		l   *v1Live
		err error
	)
	if family {
		owner, _, oerr := d.sessionOwnerApp(sid)
		if oerr == nil && owner != "" {
			l, err = d.v1ListenFamily(owner, sid)
		} else {
			l, err = d.v1Listen(sid)
		}
	} else {
		l, err = d.v1Listen(sid)
	}
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable})
		return nil, nil, false
	}
	return l, l.stop, true
}

func (d *Daemon) v1RunPreparedStream(w http.ResponseWriter, r *http.Request, sid string, since uint64, family bool, header map[string]any, l *v1Live) {
	flusher, _ := w.(http.Flusher)
	v1OpenStream(w)
	if header != nil {
		if raw, err := json.Marshal(header); err == nil {
			fmt.Fprintf(w, "event: conversation\ndata: %s\n\n", raw)
		}
		flusher.Flush()
	}
	showInternal := r != nil && r.URL.Query().Get("internal") == "true"
	var send func(sessionstore.Event) bool
	if family {
		send = v1FamilySenderOpts(w, sid, d.sessionFolder, since, true, showInternal)
	} else {
		send = v1EventSenderOpts(w, sid, d.sessionFolder(sid), since, true, showInternal)
	}
	d.v1Pump(w, r, flusher, l, d.v1WrapSendForQueue(sid, send))
}

func v1Since(r *http.Request) uint64 {
	if r.URL.Query().Has("since") {
		return parseUint64Query(r, "since", 0)
	}
	if n, err := strconv.ParseUint(strings.TrimSpace(r.Header.Get("Last-Event-ID")), 10, 64); err == nil {
		return n
	}
	return 0
}

func v1PublicRetryMessage(code, raw string) string {
	cleaned := strings.TrimSpace(raw)
	for _, verb := range []string{"Post \"", "Get \"", "Put \"", "Patch \"", "Delete \""} {
		if idx := strings.Index(cleaned, verb); idx != -1 {
			rest := cleaned[idx+len(verb):]
			if endQuote := strings.Index(rest, "\":"); endQuote != -1 {
				cleaned = strings.TrimSpace(cleaned[:idx] + strings.TrimSpace(rest[endQuote+2:]))
			}
		}
	}
	lower := strings.ToLower(cleaned)
	switch {
	case strings.Contains(lower, "no such host"):
		return "Network connection unavailable (DNS lookup failed)"
	case strings.Contains(lower, "network is unreachable"),
		strings.Contains(lower, "connection refused"),
		strings.Contains(lower, "connection reset"),
		strings.Contains(lower, "broken pipe"):
		return "Network connection interrupted"
	case strings.Contains(lower, "context deadline exceeded"),
		strings.Contains(lower, "client.timeout"),
		strings.Contains(lower, "i/o timeout"):
		return "Upstream request timed out"
	case cleaned == "":
		if code != "" {
			return "Retrying (" + code + ")"
		}
		return "Retrying upstream request"
	default:
		return cleaned
	}
}
