package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func (d *Daemon) v1AllEvents(w http.ResponseWriter, r *http.Request) {
	p := v1PrincipalOf(r.Context())
	if p == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "send your key as Authorization: Bearer <key>"})
		return
	}
	if p.Kind == v1Account {
		if scopes, delegated := v1Scopes(p); delegated && !scopes["conversations:read"] {
			w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="conversations:read"`)
			v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "insufficient_scope", Message: "this connection was not granted conversations:read"})
			return
		}
	} else if !v1NeedUser(w, r) {
		return
	}
	only := r.URL.Query().Get("agent")
	d.v1StreamAll(w, r, v1Caller(p), r.URL.Query().Get("deltas") == "true", func(app string) bool {
		if p.Kind == v1Project && !v1ProjectHas(p, app) {
			return false
		}
		return (only == "" || app == only) && v1AgentAllowed(r, app)
	})
}

func (d *Daemon) v1StreamAll(w http.ResponseWriter, r *http.Request, owner string, deltas bool, agentAllowed func(string) bool) {
	flusher, ok := w.(http.Flusher)
	if !ok || d.sessionStore == nil || owner == "" {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	l := &v1Live{wake: make(chan struct{}, 1)}
	sub, err := d.sessionStore.SubscribeUser(owner, func(ev sessionstore.Event) {
		l.mu.Lock()
		l.evs = append(l.evs, ev)
		l.mu.Unlock()
		select {
		case l.wake <- struct{}{}:
		default:
		}
	})
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable})
		return
	}
	defer sub.Cancel()
	v1OpenStream(w)
	flusher.Flush()
	folderOf := func(sid string) string {
		st, err := d.sessionStore.State(sid)
		if err != nil {
			return ""
		}
		st.RLock()
		wd := st.Workdir
		st.RUnlock()
		return wd
	}
	showInternal := r.URL.Query().Get("internal") == "true"
	send := func(ev sessionstore.Event) {
		if !agentAllowed(ev.AppID) {
			return
		}
		kind, data, ok := v1PublicEvent(ev)
		if !ok || ((kind == "text.delta" || kind == "thinking.delta") && !deltas) {
			return
		}
		if !v1DecorateEventData(kind, data, folderOf(ev.SessionID), showInternal) {
			return
		}
		conversation := v1PublicID(ev.SessionID)
		data["seq"], data["conversation"], data["agent"] = ev.Seq, conversation, ev.AppID
		if root, _, isRun := v1SplitRun(ev.SessionID); isRun {
			data["parent"] = root
		}
		raw, err := json.Marshal(data)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "id: %s/%s\nevent: %s\ndata: %s\n\n", conversation, strconv.FormatUint(ev.Seq, 10), kind, raw)
	}
	heartbeat := time.NewTicker(v1EventsHeartbeat)
	defer heartbeat.Stop()
	deadline := time.NewTimer(v1EventsMaxLife)
	defer deadline.Stop()
	end := d.streams.soon()
	for {
		for _, ev := range l.take() {
			send(ev)
		}
		flusher.Flush()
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
