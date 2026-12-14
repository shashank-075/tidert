package server

import (
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"log/slog"
	"path/filepath"
	"sort"
	"sync"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/recall"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

type recallService struct {
	mem     *recall.Memory
	slots   chan struct{}
	mu      sync.Mutex
	warming map[string]struct{}
	logger  *slog.Logger
	scope   recallScope
	owners  recallOwners
	scopeOf map[string]string
	locks   map[string]*sync.Mutex
}

type recallStore interface {
	recall.Source
	recallOwners
}

type recallOwners interface {
	State(sid string) (*sessionstore.SessionState, error)
}

type recallScope struct {
	on       bool
	memory   func(app, sid string) schema.ContextMemory
	paths    sessionstore.Paths
	sessions int
	index    int
}

func newRecallService(store recallStore, paths sessionstore.Paths, logger *slog.Logger) *recallService {
	s := recall.DefaultSettings()
	s.PassageBytes = envPositiveInt("TIDE_CONTEXT_RECALL_PASSAGE_BYTES", s.PassageBytes)
	s.ContextBytes = envPositiveInt("TIDE_CONTEXT_RECALL_CONTEXT_BYTES", s.ContextBytes)
	s.MaxSessions = envPositiveInt("TIDE_CONTEXT_RECALL_SESSIONS", s.MaxSessions)
	return &recallService{
		mem:     recall.NewMemory(store, s),
		slots:   make(chan struct{}, envPositiveInt("TIDE_CONTEXT_RECALL_WORKERS", 2)),
		warming: map[string]struct{}{},
		logger:  logger,
		owners:  store,
		scope: recallScope{
			on:       envOn("TIDE_CONTEXT_RECALL_ACROSS_SESSIONS"),
			paths:    paths,
			sessions: envPositiveInt("TIDE_CONTEXT_RECALL_ACROSS_SESSIONS_MAX", 200),
			index:    envPositiveInt("TIDE_CONTEXT_RECALL_ACROSS_SESSIONS_INDEX", 65536),
		},
		scopeOf: map[string]string{},
		locks:   map[string]*sync.Mutex{},
	}
}

func (r *recallService) shared(app, sid string) bool {
	if r.scope.memory != nil {
		switch r.scope.memory(app, sid) {
		case schema.ContextMemoryShared:
			return true
		case schema.ContextMemorySession:
			return false
		}
	}
	return r.scope.on
}

func (r *recallService) enabled() bool {
	return r.scope.on || r.scope.memory != nil
}

func scopeKey(app, user string) string {
	return "\x00scope\x00" + app + "\x00" + user
}

func (r *recallService) scopeFor(sid string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key, ok := r.scopeOf[sid]
	return key, ok
}

func (r *recallService) setScope(sid, key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.scopeOf) >= r.scope.index {
		clear(r.scopeOf)
	}
	r.scopeOf[sid] = key
}

func (r *recallService) scopeLock(key string) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.locks[key]
	if !ok {
		if len(r.locks) >= r.scope.index {
			clear(r.locks)
		}
		l = &sync.Mutex{}
		r.locks[key] = l
	}
	return l
}

func (r *recallService) joinScope(sid string) {
	r.background("scope\x00"+sid, func() {
		st, err := r.owners.State(sid)
		if err != nil || st == nil {
			return
		}
		st.RLock()
		app, user := st.AppID, st.UserID
		st.RUnlock()
		if _, _, sub := sessionstore.SubAgentSession(sid); sub || app == "" || user == "" || !r.shared(app, sid) {
			r.setScope(sid, "")
			return
		}
		key := scopeKey(app, user)
		l := r.scopeLock(key)
		l.Lock()
		defer l.Unlock()
		r.setScope(sid, key)
		if !r.mem.Ready(key) {
			members := r.scopeSessions(app, user, sid)
			for _, m := range members {
				r.setScope(m, key)
			}
			r.mem.WarmFrom(key, members)
			return
		}
		r.mem.Include(key, sid)
	})
}

// forget drops a deleted conversation from recall: its own index, and the
// shared index of its user, which is rebuilt from the conversations left.
func (r *recallService) forget(sid string) {
	r.mu.Lock()
	key := r.scopeOf[sid]
	delete(r.scopeOf, sid)
	r.mu.Unlock()
	r.mem.Forget(sid)
	if key == "" {
		return
	}
	l := r.scopeLock(key)
	l.Lock()
	defer l.Unlock()
	r.mem.Forget(key)
}

func (r *recallService) scopeSessions(app, user, current string) []string {
	type found struct {
		sid     string
		updated int64
	}
	var all []found
	for _, path := range sessionstore.MetaIndexOf(r.scope.paths.Root).Files(user) {
		m, err := sessionstore.ReadMeta(path)
		if err != nil || m == nil || m.AppID != app || m.UserID != user {
			continue
		}
		sid := m.SessionID
		if sid == "" {
			sid = sessionstore.DecodeSessionDir(filepath.Base(filepath.Dir(path)))
		}
		if _, _, sub := sessionstore.SubAgentSession(sid); sub || sid == current {
			continue
		}
		all = append(all, found{sid, m.UpdatedAtNano})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].updated != all[j].updated {
			return all[i].updated > all[j].updated
		}
		return all[i].sid < all[j].sid
	})
	out := []string{current}
	for _, f := range all {
		if len(out) >= r.scope.sessions {
			break
		}
		out = append(out, f.sid)
	}
	return out
}

func (r *recallService) background(job string, fn func()) {
	r.mu.Lock()
	if _, busy := r.warming[job]; busy {
		r.mu.Unlock()
		return
	}
	r.warming[job] = struct{}{}
	r.mu.Unlock()
	safego.Go("server.recall."+job, func() {
		r.slots <- struct{}{}
		defer func() {
			<-r.slots
			r.mu.Lock()
			delete(r.warming, job)
			r.mu.Unlock()
		}()
		fn()
	})
}

func (r *recallService) warm(sid string) {
	r.background(sid, func() { r.mem.Warm(sid) })
}

func (r *recallService) observe(ev sessionstore.Event) {
	if ev.SessionID == "" {
		return
	}
	if r.enabled() {
		if key, ok := r.scopeFor(ev.SessionID); ok && key != "" {
			r.mem.ObserveInto(key, ev)
		} else if !ok && ev.Type == sessionstore.EventUserMessage {
			r.joinScope(ev.SessionID)
		}
	}
	if !r.mem.Tracked(ev.SessionID) {
		if ev.Type == sessionstore.EventUserMessage {
			r.warm(ev.SessionID)
		}
		return
	}
	r.mem.Observe(ev)
}

func (r *recallService) search(sid, query string, k int) ([]harness.RecallHit, bool) {
	found, ready := r.mem.Search(sid, query, k)
	if !ready {
		r.warm(sid)
		return nil, false
	}
	other := r.searchScope(sid, query, k)
	out := make([]harness.RecallHit, 0, len(found)+len(other))
	for i := 0; i < len(found) || i < len(other); i++ {
		if i < len(found) {
			f := found[i]
			out = append(out, harness.RecallHit{Seq: f.Seq, Part: f.Part, Time: f.Time, Role: f.Role, Text: f.Text, Score: f.Score})
		}
		if i < len(other) {
			f := other[i]
			out = append(out, harness.RecallHit{Session: f.Session, Seq: f.Seq, Part: f.Part, Time: f.Time, Role: f.Role, Text: f.Text, Score: f.Score})
		}
	}
	return out, true
}

func (r *recallService) searchScope(sid, query string, k int) []recall.Result {
	if !r.enabled() {
		return nil
	}
	key, known := r.scopeFor(sid)
	if !known {
		r.joinScope(sid)
		return nil
	}
	if key == "" {
		return nil
	}
	found, ready := r.mem.SearchExcept(key, query, k, sid)
	if !ready {
		if r.mem.Tracked(key) {
			return nil
		}
		r.mu.Lock()
		delete(r.scopeOf, sid)
		r.mu.Unlock()
		r.joinScope(sid)
		return nil
	}
	return found
}

func (d *Daemon) followRecall() {
	if d.recall == nil || d.sessionStore == nil {
		return
	}
	if _, err := d.sessionStore.SubscribeAll(d.recall.observe); err != nil && d.logger != nil {
		d.logger.Warn("recall: the conversation memory does not follow new messages", slog.String("err", err.Error()))
	}
}
