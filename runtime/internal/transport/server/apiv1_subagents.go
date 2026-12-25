package server

import (
	"encoding/base64"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

const (
	v1SubPrefix       = "sub_"
	v1MaxSubIDLen     = 512
	v1RunCancelReason = "This sub-agent was stopped by the user. Treat its task as intentionally stopped: do not retry it silently; continue without its result or ask the user how to proceed."
)

var v1RunRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{0,128}#[0-9a-f]{8,64}$`)

func v1PublicID(sid string) string {
	if !strings.Contains(sid, sessionstore.SubAgentSep) {
		return sid
	}
	return v1SubPrefix + base64.RawURLEncoding.EncodeToString([]byte(sid))
}

func v1InternalID(id string) (string, bool) {
	if v1ConversationRe.MatchString(id) {
		return id, true
	}
	if !strings.HasPrefix(id, v1SubPrefix) || len(id) > v1MaxSubIDLen {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(id[len(v1SubPrefix):])
	if err != nil {
		return "", false
	}
	sid := string(raw)
	root, run, ok := v1SplitRun(sid)
	if !ok || !v1ConversationRe.MatchString(root) || !v1RunRe.MatchString(run) {
		return "", false
	}
	return sid, true
}

func v1SplitRun(sid string) (root, run string, ok bool) {
	root, run, ok = strings.Cut(sid, sessionstore.SubAgentSep)
	return root, run, ok && !strings.Contains(run, sessionstore.SubAgentSep)
}

func v1IsRun(sid string) bool {
	_, _, ok := v1SplitRun(sid)
	return ok
}

func v1RefuseRun(w http.ResponseWriter, r *http.Request, sid, what string) bool {
	if !v1IsRun(sid) {
		return false
	}
	v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "subagent_conversation",
		Message: "this conversation is a sub-agent's run: " + what + " its parent conversation instead"})
	return true
}

func v1RunStatus(s string) string {
	switch s {
	case "errored", "failed":
		return "failed"
	case "":
		return "running"
	}
	return s
}

func v1RunUsage(in, out int64) map[string]any {
	return map[string]any{"input_tokens": in, "output_tokens": out}
}

func v1RunView(c sessionstore.ChildAgent) map[string]any {
	out := map[string]any{
		"run":          c.RunID,
		"agent":        c.Kind,
		"conversation": v1PublicID(c.ChildSessionID),
		"status":       v1RunStatus(c.Status),
		"task":         c.Task,
		"tool_calls":   c.ToolCalls,
		"duration_ms":  c.DurationMs,
		"usage":        v1RunUsage(c.TokensIn, c.TokensOut),
		"started_at":   v1Nano(c.SpawnedAt),
	}
	if c.ParentRunID != "" {
		out["parent_run"] = c.ParentRunID
	}
	if c.CompletedAt > 0 {
		out["ended_at"] = v1Nano(c.CompletedAt)
	}
	if c.ResultSummary != "" {
		out["result"] = c.ResultSummary
	}
	if c.Error != "" {
		out["error"] = c.Error
	}
	if c.CurrentTool != "" {
		out["current_tool"] = c.CurrentTool
	}
	return out
}

func v1AgentEvent(view sessionstore.Event) (string, map[string]any, bool) {
	a := view.Agent
	if a == nil || a.RunID == "" {
		return "", nil, false
	}
	out := map[string]any{"run": a.RunID, "agent": a.Kind, "child_agent": a.Kind}
	if a.ChildSessionID != "" {
		out["conversation"] = v1PublicID(a.ChildSessionID)
		out["child_conversation"] = v1PublicID(a.ChildSessionID)
	}
	if a.ParentRunID != "" {
		out["parent_run"] = a.ParentRunID
	}
	switch view.Type {
	case sessionstore.EventAgentSpawn:
		out["task"] = a.Task
		return "agent.started", out, true
	case sessionstore.EventAgentProgress:
		out["status"] = v1RunStatus(a.Status)
		out["tool_calls"] = a.ToolCalls
		out["duration_ms"] = a.DurationMs
		out["usage"] = v1RunUsage(a.TokensIn, a.TokensOut)
		if a.CurrentTool != "" {
			out["current_tool"] = a.CurrentTool
		}
		return "agent.progress", out, true
	case sessionstore.EventAgentResult:
		out["status"] = v1RunStatus(a.Status)
		out["tool_calls"] = a.ToolCalls
		out["duration_ms"] = a.DurationMs
		out["usage"] = v1RunUsage(a.TokensIn, a.TokensOut)
		if a.ResultSummary != "" {
			out["result"] = a.ResultSummary
		}
		if a.Error != "" {
			out["error"] = a.Error
		}
		return "agent.ended", out, true
	}
	return "", nil, false
}

func (d *Daemon) v1ListRuns(w http.ResponseWriter, r *http.Request) {
	sid, _, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			v1Invalid(w, r, "limit", "1 to 200")
			return
		}
		limit = n
	}
	start := 0
	if v := r.URL.Query().Get("cursor"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			v1Invalid(w, r, "cursor", "a next_cursor of this list")
			return
		}
		start = n
	}
	st, err := d.sessionStore.State(sid)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "conversation_not_found", Message: "no conversation with this id for this key"})
		return
	}
	st.RLock()
	total := len(st.Children)
	out := make([]map[string]any, 0, min(limit, max(total-start, 0)))
	for i := start; i < total && len(out) < limit; i++ {
		out = append(out, v1RunView(st.Children[i]))
	}
	st.RUnlock()
	var next any
	if end := start + len(out); end < total {
		next = strconv.Itoa(end)
	}
	v1OK(w, http.StatusOK, map[string]any{"data": out, "next_cursor": next})
}

func (d *Daemon) v1RunOf(sid string) map[string]any {
	root, run, ok := v1SplitRun(sid)
	if !ok {
		return nil
	}
	out := map[string]any{"id": run}
	if st, err := d.sessionStore.State(root); err == nil {
		if c, found := st.Child(run); found {
			out["agent"], out["task"], out["status"] = c.Kind, c.Task, v1RunStatus(c.Status)
		}
	}
	return out
}

func (d *Daemon) v1CancelRun(sid string) {
	root, run, ok := v1SplitRun(sid)
	if !ok || d.agents == nil {
		return
	}
	_, _ = d.agents.CancelWithReason(root, run, v1RunCancelReason)
}
