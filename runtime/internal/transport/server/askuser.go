package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/application/policy/approval"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

type askUserBridge struct {
	store  *sessionstore.Bus
	reg    *approval.Registry
	logger *slog.Logger
	paths  sessionstore.Paths
	// hasSecret reports whether user has a stored secret key for app.
	hasSecret func(user, app, key string) bool
}

// connectTarget is the agent a "connect" card links the connector to: the app
// the session is building (its workspace app), else the session's own app.
func (b *askUserBridge) connectTarget(req harness.AskUserRequest) string {
	if ws := workspaceAppOf(b.store, b.paths, req.SessionID); ws != "" {
		return ws
	}
	return req.AppID
}

// workspaceAppOf is the app a session is building: the live state first (the
// on-disk meta lags behind it), then the meta file.
func workspaceAppOf(store *sessionstore.Bus, paths sessionstore.Paths, sid string) string {
	if root, _, isSub := sessionstore.SubAgentSession(sid); isSub {
		sid = root
	}
	if store != nil {
		if st, err := store.State(sid); err == nil && st != nil {
			st.RLock()
			ws := st.WorkspaceAppID
			st.RUnlock()
			if ws != "" {
				return ws
			}
		}
	}
	if m, _ := sessionstore.ReadMeta(paths.MetaFile(sid)); m != nil {
		return m.WorkspaceAppID
	}
	return ""
}

const defaultAskTimeout = 3600 * time.Second

// pendingAnswer is what an agent reads when the user has not answered its question in time.
const pendingAnswer = "The user has not answered yet. Your question stays pending with no deadline and they can answer at any time, even tomorrow. Stop here: do not guess the answer, do not ask again and do not change the task status. You will be resumed in this same session with their answer."

// skippedAnswer is what an agent reads when the user taps « Passer ».
const skippedAnswer = "The user skipped the question: they do not want to answer it now. Do not ask it again, even in other words, unless your instructions say when you may; go on with what you can do without it."

func (b *askUserBridge) Ask(ctx context.Context, req harness.AskUserRequest) (string, error) {
	if b == nil || b.store == nil || b.reg == nil {
		return "", errors.New("ask_user bridge not wired")
	}
	if req.SessionID == "" {
		return "", errors.New("ask_user: no session to address the question to")
	}

	id := uuid.NewString()
	payload := map[string]any{}
	if req.Question != "" {
		payload["question"] = req.Question
	}
	if req.Content != "" {
		payload["content"] = req.Content
	}
	if req.ResponseType != "" {
		payload["response_type"] = req.ResponseType
	}
	if len(req.Choices) > 0 {
		payload["choices"] = req.Choices
		if req.Recommended != "" {
			payload["recommended"] = req.Recommended
		}
		payload["allow_multiple"] = req.AllowMultiple
		if req.MinSelect > 0 {
			payload["min_select"] = req.MinSelect
		}
		if req.MaxSelect > 0 {
			payload["max_select"] = req.MaxSelect
		}
	}
	if len(req.Form) > 0 {
		payload["form"] = req.Form
	}
	if len(req.Steps) > 0 {
		payload["steps"] = req.Steps
	}
	if len(req.Choices) > 0 || len(req.Form) > 0 {
		payload["allow_custom"] = req.AllowCustom
	}
	if req.Default != "" {
		payload["default"] = req.Default
	}
	if req.Placeholder != "" {
		payload["placeholder"] = req.Placeholder
	}
	if req.Multiline {
		payload["multiline"] = true
	}
	if req.AcceptFiles {
		payload["accept_files"] = true
	}
	if req.ApproveLabel != "" {
		payload["approve_label"] = req.ApproveLabel
	}
	if req.DenyLabel != "" {
		payload["deny_label"] = req.DenyLabel
	}
	target := ""
	if req.ResponseType == "connect" {
		target = b.connectTarget(req)
		payload["connector"] = req.Connector
		payload["app_id"] = target
	}
	if req.ResponseType == "secret" {
		target = b.connectTarget(req)
		payload["secret_key"] = req.SecretKey
		payload["app_id"] = target
		if req.HelpURL != "" {
			payload["help_url"] = req.HelpURL
		}
	}
	if len(payload) == 0 {
		payload = nil
	}
	pending := b.reg.Arm(id)

	if _, err := b.store.AppendDurable(ctx, sessionstore.Event{
		Type:      sessionstore.EventApprovalRequest,
		SessionID: req.SessionID,
		AppID:     req.AppID,
		UserID:    req.UserID,
		Approval: &sessionstore.ApprovalPayload{
			ID:      id,
			Kind:    "question",
			Status:  "pending",
			Reason:  req.Question,
			Payload: payload,
		},
	}); err != nil {
		return "", err
	}

	timeout := defaultAskTimeout
	if req.TimeoutSecs > 0 {
		timeout = time.Duration(req.TimeoutSecs * float64(time.Second))
	}

	res := pending.Wait(ctx, timeout)
	if req.ResponseType == "secret" {
		return b.secretOutcome(req, target, res.Result), nil
	}
	if req.ResponseType == "connect" {
		switch res.Result {
		case approval.ResultApproved:
			return "CONNECTED: the person signed into " + req.Connector + " and it is now linked to " + target + ". Verify it with one real call before telling them it works.", nil
		case approval.ResultDenied:
			if res.Reason == "" {
				return "NOT CONNECTED: the person closed the card without connecting " + req.Connector + ". Ask whether they want to try again or do without it.", nil
			}
			return "NOT CONNECTED: " + res.Reason, nil
		case approval.ResultTimeout:
			return "WAITING: the person has not connected " + req.Connector + " yet. The card stays in the conversation; stop here, you will be resumed when they do.", nil
		}
	}
	switch res.Result {
	case approval.ResultApproved, approval.ResultApprovedAlways:
		if req.ResponseType == "plan" {
			if res.Reason != "" {
				return res.Reason, nil
			}
			if req.Content != "" {
				return req.Content, nil
			}
			return "", harness.AskUserOutcome{Status: "approved", Message: "The user APPROVED the plan."}
		}
		if req.ResponseType == "approval" {
			if res.Reason == "" {
				return "", harness.AskUserOutcome{Status: "approved", Message: "The user APPROVED."}
			}
			return "", harness.AskUserOutcome{Status: "approved", Message: "The user APPROVED. Feedback: " + res.Reason}
		}
		return res.Reason, nil
	case approval.ResultDenied, approval.ResultAnswered:
		if req.ResponseType == "plan" {
			if res.Reason == "" {
				return "", harness.AskUserOutcome{Status: "changes_requested", Message: "The user requested changes to the plan. Do not implement yet; ask what to adjust and submit an updated plan."}
			}
			return "", harness.AskUserOutcome{Status: "changes_requested", Message: "The user requested changes to the plan: " + res.Reason + "\nRevise and submit an updated plan before implementing."}
		}
		if req.ResponseType == "approval" {
			if res.Reason == "" {
				return "", harness.AskUserOutcome{Status: "rejected", Message: "The user REJECTED. Do not proceed - ask what to change."}
			}
			return "", harness.AskUserOutcome{Status: "rejected", Message: "The user REJECTED. Reason: " + res.Reason}
		}
		if res.Reason == "" {
			return "", harness.AskUserOutcome{Status: "skipped", Message: skippedAnswer}
		}
		return "", harness.AskUserOutcome{Status: "skipped", Message: skippedAnswer + " Note: " + res.Reason}
	case approval.ResultTimeout:
		return "", harness.AskUserOutcome{Status: "pending", Message: pendingAnswer}
	default:
		reason := res.Reason
		if reason == "" {
			reason = "cancelled"
		}
		return "", errors.New("ask_user " + reason)
	}
}

var _ harness.AskUserBridge = (*askUserBridge)(nil)

// secretOutcome never echoes what the person typed: the value went straight to
// the secret store, so the only truth is whether the store now holds it.
func (b *askUserBridge) secretOutcome(req harness.AskUserRequest, target string, result approval.Result) string {
	saved := b.hasSecret != nil && b.hasSecret(req.UserID, target, req.SecretKey)
	switch {
	case saved && target == req.AppID:
		return "SAVED: " + req.SecretKey + " is stored for this user. What reads {{secret." + req.SecretKey + "}} gets it from now on; verify it with one real call before telling them it works."
	case saved:
		return "SAVED: " + req.SecretKey + " is stored for " + target + ". Reference it in app.yaml as {{secret." + req.SecretKey + "}}, reload_app, then verify with one real call."
	case result == approval.ResultTimeout:
		return "WAITING: the person has not entered " + req.SecretKey + " yet. The field stays in the conversation; stop here, you will be resumed when they do."
	default:
		return "NOT SAVED: the person did not provide " + req.SecretKey + ". Ask whether they want to add it now or do without it."
	}
}
