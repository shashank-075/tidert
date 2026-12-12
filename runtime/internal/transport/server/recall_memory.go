package server

import (
	"log/slog"
	"sync"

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
}

func newRecallService(store recall.Source, logger *slog.Logger) *recallService {
	s := recall.DefaultSettings()
	s.PassageBytes = envPositiveInt("TIDE_CONTEXT_RECALL_PASSAGE_BYTES", s.PassageBytes)
	s.ContextBytes = envPositiveInt("TIDE_CONTEXT_RECALL_CONTEXT_BYTES", s.ContextBytes)
	s.MaxSessions = envPositiveInt("TIDE_CONTEXT_RECALL_SESSIONS", s.MaxSessions)
	return &recallService{
		mem:     recall.NewMemory(store, s),
		slots:   make(chan struct{}, envPositiveInt("TIDE_CONTEXT_RECALL_WORKERS", 2)),
		warming: map[string]struct{}{},
		logger:  logger,
	}
}

func (r *recallService) warm(sid string) {
	r.mu.Lock()
	if _, busy := r.warming[sid]; busy {
		r.mu.Unlock()
		return
	}
	r.warming[sid] = struct{}{}
	r.mu.Unlock()
	go func() {
		r.slots <- struct{}{}
		defer func() {
			<-r.slots
			r.mu.Lock()
			delete(r.warming, sid)
			r.mu.Unlock()
		}()
		r.mem.Warm(sid)
	}()
}

func (r *recallService) observe(ev sessionstore.Event) {
	if ev.SessionID == "" {
		return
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
	out := make([]harness.RecallHit, len(found))
	for i, f := range found {
		out[i] = harness.RecallHit{Seq: f.Seq, Part: f.Part, Time: f.Time, Role: f.Role, Text: f.Text, Score: f.Score}
	}
	return out, true
}

func (d *Daemon) followRecall() {
	if d.recall == nil || d.sessionStore == nil {
		return
	}
	if _, err := d.sessionStore.SubscribeAll(d.recall.observe); err != nil && d.logger != nil {
		d.logger.Warn("recall: the conversation memory does not follow new messages", slog.String("err", err.Error()))
	}
}
