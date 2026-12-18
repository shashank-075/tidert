package server

import (
	"net/http"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

// v1GetContext is what a conversation's context holds now: its size, the model's limit and what it is made of.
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
	snap := st.Snapshot()
	c := d.sessionContextPayload(r, snap)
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

// v1ContextEvent is a new measure of the context, as the stream sends it: its size and what it is made of.
func v1ContextEvent(p *sessionstore.ContextTokensPayload) (string, map[string]any, bool) {
	if p == nil || p.Total <= 0 {
		return "", nil, false
	}
	out := map[string]any{"tokens": p.Total, "limit": p.Limit, "pressure": p.Pressure, "window_known": p.WindowKnown}
	if p.CompactAt > 0 {
		out["compact_at"] = p.CompactAt
	}
	if p.Breakdown != nil {
		out["breakdown"] = p.Breakdown
	}
	return "context", out, true
}
