package server

import (
	"math"
	"net/http"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

func (d *Daemon) v1EnsureFreshContext(st *sessionstore.SessionState, snap sessionstore.SessionSnapshot, allowDuringRun bool) sessionstore.SessionSnapshot {
	if d == nil || st == nil || len(snap.Messages) == 0 || snap.AppID == "" {
		return snap
	}
	if !allowDuringRun && d.sessionRunner != nil && d.sessionRunner.IsRunning(snap.SessionID) {
		return snap
	}
	activeModel := d.sessionWindowBrain(snap).Model
	if d.contextTracker != nil {
		if v, ok := d.contextTracker.Get(snap.SessionID); ok && v.Breakdown != nil && v.UpdatedSeq >= snap.LastSeq && (activeModel == "" || v.Model == activeModel) {
			return snap
		}
	}
	if d.emitMeasuredContext(snap.SessionID) {
		return st.Snapshot()
	}
	if eng, ok := d.engine.(harness.SessionPrewarmer); ok {
		eng.PreWarmSession(snap.SessionID, snap.AppID)
	}
	if d.emitMeasuredContext(snap.SessionID) {
		return st.Snapshot()
	}
	d.touchContextSync(snap.SessionID)
	return st.Snapshot()
}

func (d *Daemon) v1GetContext(w http.ResponseWriter, r *http.Request) {
	sid, _, ok := d.v1Conversation(w, r)
	if !ok {
		return
	}
	st, err := d.sessionStore.State(sid)
	if err != nil || st == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "conversation_not_found", Message: "no conversation with this id for this key"})
		return
	}
	snap := d.v1EnsureFreshContext(st, st.Snapshot(), true)
	c := d.sessionContextPayload(r, snap)
	if c["breakdown"] == nil && len(snap.Messages) > 0 && snap.AppID != "" {
		deadline := time.Now().Add(250 * time.Millisecond)
		for time.Now().Before(deadline) {
			if d.contextTracker != nil {
				if v, ok := d.contextTracker.Get(sid); ok && v.Breakdown != nil && v.Breakdown.Exact {
					break
				}
			}
			select {
			case <-r.Context().Done():
				deadline = time.Time{}
			case <-time.After(15 * time.Millisecond):
			}
		}
		snap = st.Snapshot()
		c = d.sessionContextPayload(r, snap)
	}
	out := map[string]any{
		"id":           v1PublicID(sid),
		"tokens":       c["total_estimated_tokens"],
		"window":       c["max_tokens"],
		"limit":        c["effective_max"],
		"available":    c["available"],
		"pressure":     c["pressure"],
		"compact_at":   c["compact_at"],
		"window_known": c["window_known"],
		"compactions":  len(snap.Compactions),
		"breakdown":    nil,
	}
	if b, ok := c["breakdown"]; ok {
		out["breakdown"] = b
	}
	v1OK(w, http.StatusOK, out)
}

func (d *Daemon) v1ContextWindowFor(r *http.Request, snap sessionstore.SessionSnapshot) map[string]any {
	if r == nil {
		return v1ContextWindowOf(snap)
	}
	if d.sessionStore != nil && snap.SessionID != "" {
		if st, err := d.sessionStore.State(snap.SessionID); err == nil && st != nil {
			snap = d.v1EnsureFreshContext(st, snap, false)
		}
	}
	c := d.sessionContextPayload(r, snap)
	used, _ := c["total_estimated_tokens"].(int)
	window, _ := c["max_tokens"].(int)
	limit, _ := c["effective_max"].(int)
	available, _ := c["available"].(int)
	compactAt, _ := c["compact_at"].(int)
	windowKnown, _ := c["window_known"].(bool)
	compactions := len(snap.Compactions)
	if c["breakdown"] == nil && len(snap.Messages) > 0 && snap.AppID != "" {
		d.preWarmContext(snap.SessionID, snap.AppID)
	}
	if used == 0 && window == 0 && limit == 0 && compactions == 0 && c["breakdown"] == nil {
		return nil
	}
	out := map[string]any{
		"used_tokens":  used,
		"compactions":  compactions,
		"window_known": windowKnown,
	}
	maxTok := window
	if maxTok <= 0 {
		maxTok = limit
	}
	if windowKnown && maxTok > 0 {
		out["max_tokens"] = maxTok
		denom := limit
		if denom <= 0 {
			denom = maxTok
		}
		out["ratio"] = math.Round((float64(used)/float64(denom))*10000) / 10000
	}
	if windowKnown && limit > 0 {
		out["limit"] = limit
		out["available"] = available
	}
	if windowKnown && compactAt > 0 {
		out["compact_at"] = compactAt
	}
	if snap.CompactionInflight {
		out["compacting"] = true
	}
	if b, ok := c["breakdown"]; ok && b != nil {
		out["breakdown"] = b
	}
	return out
}

func v1ContextEvent(p *sessionstore.ContextTokensPayload) (string, map[string]any, bool) {
	if p == nil || p.Total <= 0 {
		return "", nil, false
	}
	out := map[string]any{"tokens": p.Total, "limit": p.Limit, "pressure": p.Pressure, "window_known": p.WindowKnown}
	if p.Window > 0 {
		out["window"] = p.Window
	}
	if p.CompactAt > 0 {
		out["compact_at"] = p.CompactAt
	}
	if p.Breakdown != nil {
		out["breakdown"] = p.Breakdown
	}
	return "context", out, true
}
