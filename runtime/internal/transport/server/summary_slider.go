package server

import (
	"context"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/contextcompact"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/tokencount"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

func contextHotPathSlide() bool {
	return strings.ToLower(strings.TrimSpace(os.Getenv("TIDE_CONTEXT_HOT_PATH"))) == "slide"
}

func contextPinInstruction() bool {
	return strings.ToLower(strings.TrimSpace(os.Getenv("TIDE_CONTEXT_PIN_INSTRUCTION"))) == "on"
}

const defaultSummaryMaxTokens = 2048

func summaryMaxTokens(cfg *schema.ContextConfig) int {
	if cfg != nil && cfg.SummaryMaxTokens > 0 {
		return cfg.SummaryMaxTokens
	}
	return envPositiveInt("TIDE_CONTEXT_SUMMARY_MAX_TOKENS", defaultSummaryMaxTokens)
}

func envPositiveInt(key string, def int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key))); err == nil && v > 0 {
		return v
	}
	return def
}

type slideRange struct{ from, to uint64 }

type slideState struct {
	inflight      int
	lastStart     time.Time
	nextFrom      uint64
	estimate      time.Duration
	consolidating bool
	retry         []slideRange
}

type summarySlider struct {
	store     *sessionstore.Bus
	compactor *contextCompactor
	llm       chatLLM
	logger    *slog.Logger
	passes    int
	start     float64
	minRange  int
	timeout   time.Duration
	sem       chan struct{}
	estimate0 time.Duration

	mu       sync.Mutex
	sessions map[string]*slideState
	jwts     map[string]string
	base     context.Context
	halt     context.CancelFunc
	wg       sync.WaitGroup
}

func newSummarySlider(store *sessionstore.Bus, compactor *contextCompactor, client chatLLM, logger *slog.Logger, workers int) *summarySlider {
	base, halt := context.WithCancel(context.Background())
	return &summarySlider{
		store:     store,
		compactor: compactor,
		llm:       client,
		logger:    logger,
		passes:    envPositiveInt("TIDE_CONTEXT_SLIDE_PASSES", 4),
		start:     envFloat("TIDE_CONTEXT_SLIDE_START", 0.5),
		minRange:  envPositiveInt("TIDE_CONTEXT_SLIDE_MIN_MESSAGES", 2),
		timeout:   3 * time.Minute,
		estimate0: time.Duration(envPositiveInt("TIDE_CONTEXT_SLIDE_ESTIMATE_MS", 10000)) * time.Millisecond,
		sem:       make(chan struct{}, workers),
		sessions:  map[string]*slideState{},
		jwts:      map[string]string{},
		base:      base,
		halt:      halt,
	}
}

func (m *summarySlider) Stop() {
	if m == nil {
		return
	}
	m.halt()
	m.wg.Wait()
}

func (m *summarySlider) state(sid string) *slideState {
	st := m.sessions[sid]
	if st == nil {
		st = &slideState{estimate: m.estimate0}
		m.sessions[sid] = st
	}
	return st
}

// Forget drops the session's state and token unless a pass runs for it.
func (m *summarySlider) Forget(sid string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if st := m.sessions[sid]; st == nil || st.inflight == 0 {
		delete(m.sessions, sid)
		delete(m.jwts, sid)
	}
	m.mu.Unlock()
}

func (m *summarySlider) Touch(sid, jwt string) {
	if m == nil || sid == "" || m.base.Err() != nil {
		return
	}
	state, err := m.store.State(sid)
	if err != nil || state == nil {
		return
	}
	snap := state.Snapshot()
	if len(snap.Messages) == 0 {
		return
	}
	cfg, brain, _, _ := m.compactor.resolveContextConfig(context.Background(), snap.AppID, sid)
	if messageTokens(snap.Messages, brain.Model) < contextMessageBudgetAt(cfg, brain, snap, m.compactor.modelWindow, m.start) {
		return
	}
	_, covered := contextcompact.EffectiveSummary(snap)
	last := snap.Messages[len(snap.Messages)-1].Seq

	m.mu.Lock()
	if jwt != "" {
		m.jwts[sid] = jwt
	}
	st := m.state(sid)
	if st.inflight >= m.passes || time.Since(st.lastStart) < st.estimate/time.Duration(m.passes) {
		m.mu.Unlock()
		return
	}
	var r slideRange
	if n := len(st.retry); n > 0 {
		r = st.retry[0]
		st.retry = st.retry[1:]
	} else {
		from := st.nextFrom
		if covered > from {
			from = covered
		}
		for _, seg := range snap.SummarySegments {
			if seg.FromSeq <= from && seg.ToSeq > from {
				from = seg.ToSeq
			}
		}
		r = slideRange{from: from, to: last}
		fresh := 0
		for i := len(snap.Messages) - 1; i >= 0 && snap.Messages[i].Seq > from && fresh < m.minRange; i-- {
			fresh++
		}
		if fresh < m.minRange {
			m.mu.Unlock()
			return
		}
	}
	if r.to <= r.from {
		m.mu.Unlock()
		return
	}
	st.inflight++
	st.lastStart = time.Now()
	if r.to > st.nextFrom {
		st.nextFrom = r.to
	}
	m.mu.Unlock()

	m.wg.Add(1)
	safego.Go("server.pass", func() { m.pass(sid, r) })
}

func (m *summarySlider) messages(sid string, r slideRange) []sessionstore.Message {
	state, err := m.store.State(sid)
	if err != nil || state == nil {
		return nil
	}
	snap := state.Snapshot()
	source := snap.Messages
	if cc := snap.ContextCompaction; cc != nil && r.from < cc.CutoffSeq {
		if full, terr := m.store.Transcript(sid); terr == nil || len(full) > 0 {
			source = full
		}
	}
	var out []sessionstore.Message
	for _, msg := range source {
		if msg.Seq > r.from && msg.Seq <= r.to {
			out = append(out, msg)
		}
	}
	return out
}

func (m *summarySlider) pass(sid string, r slideRange) {
	defer m.wg.Done()
	defer safego.Recover("server.summarySlider.pass")
	began := time.Now()
	ok := false
	defer func() {
		m.mu.Lock()
		st := m.state(sid)
		st.inflight--
		if ok {
			took := time.Since(began)
			st.estimate = (3*st.estimate + took) / 4
		} else {
			st.retry = append(st.retry, r)
		}
		m.mu.Unlock()
		if ok {
			m.consolidate(sid)
		}
	}()

	select {
	case m.sem <- struct{}{}:
	case <-m.base.Done():
		return
	}
	defer func() { <-m.sem }()

	msgs := m.messages(sid, r)
	if len(msgs) < m.minRange {
		ok = len(msgs) == 0
		return
	}
	state, err := m.store.State(sid)
	if err != nil || state == nil {
		return
	}
	snap := state.Snapshot()
	cfg, brain, agentID, byok := m.compactor.resolveContextConfig(context.Background(), snap.AppID, sid)
	summaryMax := summaryMaxTokens(cfg)
	m.mu.Lock()
	jwt := m.jwts[sid]
	m.mu.Unlock()
	s := &llmSummarizer{
		client:    m.llm,
		brain:     brain,
		appID:     snap.AppID,
		sessionID: sid,
		agentID:   agentID,
		byok:      byok,
		userJWT:   jwt,
		logger:    m.logger,
		resolver:  m.compactor.credResolver,
		userID:    snap.UserID,
		customer:  m.compactor.customerOf != nil && m.compactor.customerOf(m.base, sid) != "",
	}
	ctx, cancel := context.WithTimeout(m.base, m.timeout)
	defer cancel()
	text, err := s.Summarize(ctx, msgs, summaryMax)
	if err != nil || strings.TrimSpace(text) == "" {
		return
	}
	if _, err := m.store.AppendDurable(ctx, sessionstore.Event{
		Type:      sessionstore.EventContextSegmentSummarized,
		SessionID: sid,
		AppID:     snap.AppID,
		UserID:    snap.UserID,
		CtxSummary: &sessionstore.ContextSummaryPayload{
			Summary:   text,
			FromSeq:   r.from,
			CoversSeq: msgs[len(msgs)-1].Seq,
			Model:     brain.Model,
		},
	}); err != nil {
		return
	}
	ok = true
}

func (m *summarySlider) consolidate(sid string) {
	state, err := m.store.State(sid)
	if err != nil || state == nil {
		return
	}
	snap := state.Snapshot()
	cc := snap.ContextCompaction
	if cc == nil {
		return
	}
	text, upTo := contextcompact.TruncatedSummary(snap)
	if upTo <= cc.SummarizedUpTo() {
		return
	}
	cfg, brain, agentID, byok := m.compactor.resolveContextConfig(context.Background(), snap.AppID, sid)
	summaryMax := summaryMaxTokens(cfg)
	if tokencount.NearestCount(text, brain.Model) <= 2*summaryMax {
		return
	}
	m.mu.Lock()
	st := m.state(sid)
	if st.consolidating {
		m.mu.Unlock()
		return
	}
	st.consolidating = true
	jwt := m.jwts[sid]
	m.mu.Unlock()
	m.wg.Add(1)
	go func() {
		defer safego.Recover("server.consolidate")
		defer m.wg.Done()
		defer safego.Recover("server.summarySlider.consolidate")
		defer func() {
			m.mu.Lock()
			m.state(sid).consolidating = false
			m.mu.Unlock()
		}()
		select {
		case m.sem <- struct{}{}:
		case <-m.base.Done():
			return
		}
		defer func() { <-m.sem }()
		s := &llmSummarizer{
			client: m.llm, brain: brain, appID: snap.AppID, sessionID: sid, agentID: agentID, byok: byok,
			userJWT: jwt, logger: m.logger, resolver: m.compactor.credResolver, userID: snap.UserID,
			customer: m.compactor.customerOf != nil && m.compactor.customerOf(m.base, sid) != "",
		}
		ctx, cancel := context.WithTimeout(m.base, m.timeout)
		defer cancel()
		merged, err := s.Summarize(ctx, []sessionstore.Message{
			{Role: "system", Content: text, Parts: []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: text}}},
		}, summaryMax)
		if err != nil || strings.TrimSpace(merged) == "" {
			return
		}
		cur, err := m.store.State(sid)
		if err != nil || cur == nil {
			return
		}
		now := cur.Snapshot().ContextCompaction
		if now == nil || now.SummarizedUpTo() >= upTo {
			return
		}
		strategy := contextcompact.StrategyTruncate
		pending := upTo < now.CutoffSeq
		if !pending {
			strategy = contextcompact.StrategySummarize
		}
		_, _ = m.store.AppendDurable(ctx, sessionstore.Event{
			Type:      sessionstore.EventContextCompacted,
			SessionID: sid,
			AppID:     snap.AppID,
			UserID:    snap.UserID,
			CtxCompact: &sessionstore.ContextCompactPayload{
				Reason:        contextcompact.CauseRecapUpdate,
				CutoffSeq:     now.CutoffSeq,
				Summary:       contextcompact.FrameSummary(merged),
				Method:        "slide_recover",
				KeepRecent:    now.KeepRecent,
				Strategy:      strategy,
				Recover:       pending,
				SummarizedSeq: upTo,
			},
		})
	}()
}
