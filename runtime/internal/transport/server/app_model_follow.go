package server

import (
	"context"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

// turnOnTheAppModel settles the session's model and context window before run, whatever started the turn: a posted
// message, a queued one, a wake, an approval. Compaction then never sees a cold gateway catalog.
func (d *Daemon) turnOnTheAppModel(run func(context.Context, harness.TurnInput) error) func(context.Context, harness.TurnInput) error {
	return func(ctx context.Context, in harness.TurnInput) error {
		d.followAppModel(ctx, in.UserID, in.AppID, in.SessionID, in.UserJWT)
		d.ensureSessionModelWindow(ctx, in.UserID, in.AppID, in.SessionID, in.UserJWT)
		return run(ctx, in)
	}
}

func (d *Daemon) followAppModel(ctx context.Context, userID, appID, sid, bearer string) {
	if d == nil || d.sessionStore == nil || d.appMgr == nil || sid == "" || appID == "" {
		return
	}
	def, err := d.appMgr.GetManifest(ctx, appID)
	if err != nil || def == nil || def.Runtime == nil || !def.Runtime.ModelFollowsApp {
		return
	}
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		return
	}
	snap := st.Snapshot()
	agentID, brain := resolveEntryAgent(def, snap.EntryAgent)
	if brain == nil || brain.Model == "" {
		return
	}
	pinned := snap.ModelOverrides[agentID] != "" || snap.ProviderOverrides[agentID] != "" || snap.OutputTokenOverrides[agentID] > 0
	brainMax := 0
	if brain.Context != nil {
		brainMax = brain.Context.MaxTokens
	}
	w := d.resolveModelWindow(ctx, bearer, brain.Model, brainMax)
	if !pinned && (w <= 0 || w == snap.EntryModelWindow) {
		return
	}
	meta := &sessionstore.MetaPayload{AgentID: agentID}
	if w > 0 {
		meta.MaxContextTokens = w
	}
	if _, err := d.sessionStore.AppendDurable(ctx, sessionstore.Event{
		Type:      sessionstore.EventModelChanged,
		SessionID: sid,
		AppID:     appID,
		UserID:    userID,
		Meta:      meta,
	}); err != nil && d.logger != nil {
		d.logger.Warn("followAppModel: could not put the session back on the app's model", "sid", sid, "err", err.Error())
	}
}
