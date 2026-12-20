package server

import (
	"context"

	"github.com/tidert/tidert/runtime/internal/application/policy/approval"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

// waitingApprovals lists the tool calls of a conversation whose card waits for a decision, when the app lets a message
// answer them (tools.capabilities.approval_on_message: answer): the cards of the running turn (live), or those whose
// turn is over, because it waited too long or the runtime restarted. Words that are not the user's own (speaker)
// answer nothing.
func (d *Daemon) waitingApprovals(ctx context.Context, appID, sid, speaker string, live bool) []string {
	if speaker != "" || d.sessionStore == nil || d.approvalRegistry == nil || d.appMgr == nil {
		return nil
	}
	rt, err := d.appMgr.Get(ctx, appID)
	if err != nil || rt == nil || !rt.Definition.MessageAnswersApproval() {
		return nil
	}
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return nil
	}
	st.RLock()
	defer st.RUnlock()
	var ids []string
	for id, ap := range st.Approvals {
		if ap.Kind == "tool_call" && (ap.Status == "" || ap.Status == "pending") && d.approvalRegistry.Live(id) == live {
			ids = append(ids, id)
		}
	}
	return ids
}

func (d *Daemon) approvalWaitsForMessage(ctx context.Context, appID, sid, speaker string) bool {
	return len(d.waitingApprovals(ctx, appID, sid, speaker, true)) > 0
}

// answerWaitingApprovals closes every card that waits, because the user wrote a message instead of deciding: no action
// is run. Call it once the message is recorded, so the turn finds it as soon as it goes on.
func (d *Daemon) answerWaitingApprovals(ctx context.Context, appID, sid, uid, speaker string) {
	for _, id := range d.waitingApprovals(ctx, appID, sid, speaker, true) {
		if d.approvalRegistry.Resolve(id, approval.Resolution{Result: approval.ResultAnswered}) {
			d.recordAnsweredApproval(ctx, appID, sid, uid, id)
		}
	}
}

// closeParkedApprovals closes the cards whose turn is over: the user's message starts the next turn, and a card they
// moved past must not be approved later, nor keep the conversation waiting.
func (d *Daemon) closeParkedApprovals(ctx context.Context, appID, sid, uid, speaker string) {
	for _, id := range d.waitingApprovals(ctx, appID, sid, speaker, false) {
		d.recordAnsweredApproval(ctx, appID, sid, uid, id)
	}
}

func (d *Daemon) recordAnsweredApproval(ctx context.Context, appID, sid, uid, id string) {
	if _, err := d.sessionStore.Append(context.WithoutCancel(ctx), sessionstore.Event{
		Type: sessionstore.EventApprovalDenied, SessionID: sid, AppID: appID, UserID: uid,
		Approval: &sessionstore.ApprovalPayload{ID: id, Status: sessionstore.ApprovalAnswered},
	}); err != nil && d.logger != nil {
		d.logger.Warn("approval: the card a message answered is not recorded as closed", "session_id", sid, "approval_id", id, "err", err.Error())
	}
}
