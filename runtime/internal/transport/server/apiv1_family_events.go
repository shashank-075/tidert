package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func v1InFamily(root, sid string) bool {
	return sid == root || strings.HasPrefix(sid, root+sessionstore.SubAgentSep)
}

func v1RunPath(root, sid string) []string {
	return strings.Split(strings.TrimPrefix(sid, root+sessionstore.SubAgentSep), sessionstore.SubAgentSep)
}

func (d *Daemon) v1ListenFamily(owner, root string) (*v1Live, error) {
	l := &v1Live{wake: make(chan struct{}, 1)}
	sub, err := d.sessionStore.SubscribeUser(owner, func(ev sessionstore.Event) {
		if !v1InFamily(root, ev.SessionID) {
			return
		}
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

func v1FamilySender(w io.Writer, root string, folder func(string) string, since uint64, settled bool) func(sessionstore.Event) bool {
	return v1FamilySenderOpts(w, root, folder, since, settled, false)
}

func v1FamilySenderOpts(w io.Writer, root string, folder func(string) string, since uint64, settled, showInternal bool) func(sessionstore.Event) bool {
	own := v1EventSenderOpts(w, root, folder(root), since, settled, showInternal)
	last := map[string]uint64{}
	return func(ev sessionstore.Event) bool {
		if ev.SessionID == root {
			return own(ev)
		}
		if ev.Seq <= last[ev.SessionID] {
			return false
		}
		last[ev.SessionID] = ev.Seq
		kind, data, ok := v1PublicEvent(ev)
		if !ok {
			return false
		}
		if !v1DecorateEventData(kind, data, folder(ev.SessionID), showInternal) {
			return false
		}
		data["seq"] = ev.Seq
		data["conversation"] = v1PublicID(ev.SessionID)
		data["path"] = v1RunPath(root, ev.SessionID)
		if ev.TsUnixNano > 0 {
			data["at"] = ev.Time().Format(time.RFC3339Nano)
		}
		raw, err := json.Marshal(data)
		if err != nil {
			return false
		}
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, raw)
		return false
	}
}

func (d *Daemon) v1StreamFamily(w http.ResponseWriter, r *http.Request, root string, since uint64, settled bool) {
	flusher, ok := w.(http.Flusher)
	if !ok || d.sessionStore == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	owner, _, err := d.sessionOwnerApp(root)
	if err != nil || owner == "" {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable})
		return
	}
	l, err := d.v1ListenFamily(owner, root)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable})
		return
	}
	defer l.stop()
	v1OpenStream(w)
	showInternal := r.URL.Query().Get("internal") == "true"
	send := v1FamilySenderOpts(w, root, d.sessionFolder, since, settled, showInternal)
	if stop := d.v1ReplayFamily(r, root, since, send); stop {
		flusher.Flush()
		return
	}
	flusher.Flush()
	if r.URL.Query().Get("until") == "now" {
		return
	}
	d.v1Pump(w, r, flusher, l, send)
}

func (d *Daemon) v1ReplayFamily(r *http.Request, root string, since uint64, send func(sessionstore.Event) bool) bool {
	if err := d.sessionStore.FlushPending(r.Context()); err != nil || d.sessionPaths.Root == "" {
		return false
	}
	res, err := sessionstore.ReadJSONL(d.sessionPaths.EventsFile(root), sessionstore.JSONLBestEffort, "")
	if err != nil {
		return false
	}
	var from int64
	events := make([]sessionstore.Event, 0, len(res.Events))
	seen := map[string]bool{}
	var runs []string
	for _, ev := range res.Events {
		if ev.Seq <= since {
			if ev.TsUnixNano > from {
				from = ev.TsUnixNano
			}
		} else {
			events = append(events, ev)
		}
		if ev.Agent != nil && ev.Agent.ChildSessionID != "" && !seen[ev.Agent.ChildSessionID] && v1InFamily(root, ev.Agent.ChildSessionID) {
			seen[ev.Agent.ChildSessionID] = true
			runs = append(runs, ev.Agent.ChildSessionID)
		}
	}
	for _, sid := range runs {
		child, err := sessionstore.ReadJSONL(d.sessionPaths.EventsFile(sid), sessionstore.JSONLBestEffort, "")
		if err != nil {
			continue
		}
		for _, ev := range child.Events {
			if ev.TsUnixNano >= from {
				events = append(events, ev)
			}
		}
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].TsUnixNano < events[j].TsUnixNano })
	for _, ev := range events {
		if send(ev) {
			return true
		}
	}
	return false
}

func (d *Daemon) v1ExportEvents(w http.ResponseWriter, r *http.Request, root string) {
	if d.sessionStore == nil || d.sessionPaths.Root == "" {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable})
		return
	}
	if err := d.sessionStore.FlushPending(r.Context()); err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable})
		return
	}
	var events []sessionstore.Event
	seen := map[string]bool{root: true}
	queue := []string{root}
	for len(queue) > 0 {
		sid := queue[0]
		queue = queue[1:]
		res, err := sessionstore.ReadJSONL(d.sessionPaths.EventsFile(sid), sessionstore.JSONLBestEffort, "")
		if err != nil {
			if sid == root {
				v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable})
				return
			}
			continue
		}
		for _, ev := range res.Events {
			events = append(events, ev)
			if ev.Agent != nil && ev.Agent.ChildSessionID != "" && !seen[ev.Agent.ChildSessionID] && v1InFamily(root, ev.Agent.ChildSessionID) {
				seen[ev.Agent.ChildSessionID] = true
				queue = append(queue, ev.Agent.ChildSessionID)
			}
		}
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].TsUnixNano < events[j].TsUnixNano })
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="`+v1PublicID(root)+`.events.jsonl"`)
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	for _, ev := range events {
		if err := enc.Encode(ev); err != nil {
			return
		}
	}
}
