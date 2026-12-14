package meta

import (
	"context"
	"strings"

	"github.com/tidert/tidert/harness/internal/runtime"
)

func (m *MetaDispatcher) AgentMsgWired() bool { return m != nil && m.AgentMessenger != nil }

func (m *MetaDispatcher) handleAskAgent(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	if m.AgentMessenger == nil {
		return errored("ask_agent not wired (agent messaging unavailable)")
	}
	session, _ := call.Args["session_id"].(string)
	targetApp, _ := call.Args["app_id"].(string)
	targetAgent, _ := call.Args["agent_id"].(string)
	newSession, _ := call.Args["new_session"].(bool)
	if to, _ := call.Args["to"].(string); strings.TrimSpace(to) != "" && targetApp == "" && session == "" {
		if m.IdentityResolver == nil {
			return errored("ask_agent: addressing an agent by name is not available here; pass 'app_id'")
		}
		app, agent, err := m.IdentityResolver(ctx, call.UserID, to)
		if err != nil {
			return errored("ask_agent: no agent named " + strings.TrimSpace(to) + " in your workspace")
		}
		targetApp = app
		if targetAgent == "" {
			targetAgent = agent
		}
	}
	if session == "" && targetApp == "" {
		return errored("ask_agent: pass 'to' (an agent's @handle), 'app_id' (the target agent) or 'session_id' (a specific session)")
	}
	if newSession && targetApp == "" {
		return errored("ask_agent: 'app_id' is required to launch a new session")
	}
	question, _ := call.Args["question"].(string)
	if question == "" {
		return errored("ask_agent: 'question' is required")
	}
	messageID, status, sessionID, err := m.AgentMessenger.Ask(ctx, call.UserID, call.AppID, call.AgentID, call.SessionID, call.UserJWT,
		targetApp, targetAgent, session, question, 0, newSession)
	if err != nil {
		return errored("ask_agent: " + err.Error())
	}
	out := map[string]any{
		"message_id": messageID,
		"status":     status,
	}
	if sessionID != "" {
		out["session_id"] = sessionID
	}
	if status == "delivered" || status == "launched" {
		out["_hint"] = "Delivered. Do NOT poll with check_agent or wait — tell the user you've delegated it and END your turn now. You will be woken automatically with the answer the moment the other agent responds or finishes."
	}
	return jsonOutcome(out)
}

func (m *MetaDispatcher) handleCheckAgent(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	if m.AgentMessenger == nil {
		return errored("check_agent not wired (agent messaging unavailable)")
	}
	messageID, _ := call.Args["message_id"].(string)
	if messageID == "" {
		return errored("check_agent: 'message_id' is required (from an earlier ask_agent)")
	}
	status, targetSession, err := m.AgentMessenger.Check(ctx, call.UserID, messageID)
	if err != nil {
		return errored("check_agent: " + err.Error())
	}
	out := map[string]any{"message_id": messageID, "status": status}
	if targetSession != "" {
		out["session_id"] = targetSession
	}
	if status == "pending" || status == "running" {
		out["_hint"] = "Still working. Stop polling — END your turn; you will be woken automatically when it's answered. Only call check_agent again if the user explicitly asks for the status."
	}
	return jsonOutcome(out)
}

func (m *MetaDispatcher) handleListAgentSessions(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	if m.AgentMessenger == nil {
		return errored("list_agent_sessions not wired (agent messaging unavailable)")
	}
	targetApp, _ := call.Args["app_id"].(string)
	if targetApp == "" {
		return errored("list_agent_sessions: 'app_id' is required")
	}
	sessions, err := m.AgentMessenger.ListSessions(ctx, call.UserID, call.SessionID, targetApp)
	if err != nil {
		return errored("list_agent_sessions: " + err.Error())
	}
	items := make([]map[string]any, 0, len(sessions))
	for _, s := range sessions {
		items = append(items, map[string]any{
			"session_id": s.SessionID,
			"title":      s.Title,
			"running":    s.Running,
			"updated_at": s.UpdatedAt,
		})
	}
	out := map[string]any{"app_id": targetApp, "sessions": items, "count": len(items)}
	if len(items) == 0 {
		out["_hint"] = "No open sessions for this app. Use ask_agent with new_session:true to start one."
	}
	return jsonOutcome(out)
}

func (m *MetaDispatcher) handleCancelAgent(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	if m.AgentMessenger == nil {
		return errored("cancel_agent not wired (agent messaging unavailable)")
	}
	messageID, _ := call.Args["message_id"].(string)
	if messageID == "" {
		return errored("cancel_agent: 'message_id' is required (from an earlier ask_agent)")
	}
	status, err := m.AgentMessenger.Cancel(ctx, call.UserID, messageID)
	if err != nil {
		return errored("cancel_agent: " + err.Error())
	}
	return jsonOutcome(map[string]any{"message_id": messageID, "status": status})
}

func (m *MetaDispatcher) handleListAgents(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	if m.AgentMessenger == nil {
		return errored("list_agents not wired (agent messaging unavailable)")
	}
	agents, err := m.AgentMessenger.ListAgents(ctx, call.UserID, call.AppID)
	if err != nil {
		return errored("list_agents: " + err.Error())
	}
	items := make([]map[string]any, 0, len(agents))
	for _, a := range agents {
		items = append(items, map[string]any{"app_id": a.AppID, "name": a.Name, "description": a.Description})
	}
	out := map[string]any{"agents": items, "count": len(items)}
	if len(items) == 0 {
		out["_hint"] = "No other agents are addressable from here."
	}
	return jsonOutcome(out)
}

func (m *MetaDispatcher) handleAttachFile(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	if m.AgentMessenger == nil {
		return errored("attach_file not wired (file references unavailable)")
	}
	path, _ := call.Args["path"].(string)
	if path == "" {
		return errored("attach_file: 'path' is required (a file in the workspace)")
	}
	name, _ := call.Args["name"].(string)
	// Optional: reference a file in ANOTHER session of your workspace (e.g. one an
	// agent you delegated to produced). Defaults to the current session.
	targetApp, _ := call.Args["app_id"].(string)
	targetSession, _ := call.Args["session_id"].(string)
	ref, err := m.AgentMessenger.AttachFile(ctx, call.UserID, call.AppID, call.SessionID, targetApp, targetSession, path, name)
	if err != nil {
		return errored("attach_file: " + err.Error())
	}
	// NOTE: intentionally NO raw URL in the result. The client renders a download
	// chip from these fields (app_id/session_id/path) and fetches with auth. If we
	// returned a bare URL the agent would paste it into prose as a plain link,
	// which navigates WITHOUT the bearer token → "missing bearer token". The chip
	// is the only download path.
	return jsonOutcome(map[string]any{
		"attached":   true,
		"name":       ref.Name,
		"path":       ref.Path,
		"size":       ref.Size,
		"mime":       ref.Mime,
		"app_id":     ref.AppID,
		"session_id": ref.SessionID,
		"_hint":      "Attached — the user now sees a download chip. Do NOT write the file path or any URL in your reply; just say it's ready to download.",
	})
}

func (m *MetaDispatcher) handleReply(ctx context.Context, call runtime.ToolInvocation) runtime.ToolOutcome {
	if m.AgentMessenger == nil {
		return errored("reply not wired (agent messaging unavailable)")
	}
	inReplyTo, _ := call.Args["message_id"].(string)
	if inReplyTo == "" {
		return errored("reply: 'message_id' is required (the agent request you are answering)")
	}
	answer, _ := call.Args["answer"].(string)
	if answer == "" {
		return errored("reply: 'answer' is required")
	}
	status, err := m.AgentMessenger.Reply(ctx, call.UserID, call.AppID, call.AgentID, inReplyTo, answer)
	if err != nil {
		return errored("reply: " + err.Error())
	}
	return jsonOutcome(map[string]any{"status": status})
}
