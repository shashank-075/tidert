package server

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	persistdb "github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/contextcompact"
	"github.com/tidert/tidert/runtime/internal/application/contextsvc"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

func contextBGSummaryDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("TIDE_CONTEXT_BG_SUMMARY"))) {
	case "0", "false", "no", "off":
		return true
	}
	return false
}

// nearCompaction is whether a conversation's context is close enough to its
// compaction point for a summary prepared now to be used soon: from
// TIDE_CONTEXT_BG_SUMMARY_START (default half) of that point. Before it, a
// background summary is a model call per turn that no compaction reads.
func (m *summaryMaintainer) nearCompaction(snap sessionstore.SessionSnapshot, cfg *schema.ContextConfig, brain schema.Brain) bool {
	window := m.compactor.windowOf(brain, cfg, snap)
	if window <= 0 {
		return false
	}
	used := snap.ContextTokens
	if !snap.ContextMeasured && snap.ContextProviderTokens > 0 {
		used = snap.ContextProviderTokens
	}
	if used == 0 {
		used = messageTokens(snap.Messages, brain.Model)
	}
	return float64(used) >= float64(contextBudgetPoint(cfg, brain, window))*envFloat("TIDE_CONTEXT_BG_SUMMARY_START", 0.5)
}

// worthRefreshing says whether a prepared summary is worth a model call again: once one exists, the messages it would
// add must hold a share of the context (TIDE_CONTEXT_BG_SUMMARY_STEP, a tenth by default), or the context must be close
// to its compaction point (TIDE_CONTEXT_BG_SUMMARY_FRESH of it, 85% by default), where the summary must cover as much as
// the compaction will cut. A summary made after every turn far from that point was thrown away by the next one.
func (m *summaryMaintainer) worthRefreshing(snap sessionstore.SessionSnapshot, cfg *schema.ContextConfig, brain schema.Brain, cut int) bool {
	prep := snap.PreparedSummary
	if prep == nil {
		return true
	}
	window := m.compactor.windowOf(brain, cfg, snap)
	if window <= 0 {
		return true
	}
	if float64(snap.ContextTokens) >= float64(contextBudgetPoint(cfg, brain, window))*envFloat("TIDE_CONTEXT_BG_SUMMARY_FRESH", 0.85) {
		return true
	}
	added := 0
	for i := range snap.Messages[:cut] {
		if snap.Messages[i].Seq > prep.CoversSeq {
			added += contextcompact.MessageTokens(&snap.Messages[i], brain.Model)
		}
	}
	return float64(added) >= float64(window)*envFloat("TIDE_CONTEXT_BG_SUMMARY_STEP", 0.1)
}

// contextBudgetPoint is the compaction point of a session's context.
func contextBudgetPoint(cfg *schema.ContextConfig, brain schema.Brain, window int) int {
	trigger := contextsvc.DefaultCompactionThreshold
	if cfg != nil && cfg.CompressionTrigger > 0 {
		trigger = cfg.CompressionTrigger
	}
	return contextsvc.CompactionTriggerPoint(contextLimit(cfg, window), trigger)
}

// contextLimit is the most a request may hold: the window without the room kept for the answer.
func contextLimit(cfg *schema.ContextConfig, window int) int {
	reserved := contextsvc.DefaultOutputReserved
	if cfg != nil && cfg.OutputReserved > 0 {
		reserved = cfg.OutputReserved
	}
	if window <= reserved {
		return window
	}
	return window - reserved
}

// near says whether the session's context is close enough to its compaction point to prepare summaries for it.
func (m *summaryMaintainer) near(sid string) bool {
	if m == nil {
		return false
	}
	state, err := m.store.State(sid)
	if err != nil || state == nil {
		return false
	}
	snap := state.Snapshot()
	cfg, brain, _, _ := m.compactor.resolveContextConfig(context.Background(), snap.AppID, sid)
	return m.nearCompaction(snap, cfg, brain)
}

func contextHotPathTruncate() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("TIDE_CONTEXT_HOT_PATH"))) {
	case "truncate":
		return true
	}
	return false
}

type summaryMaintainer struct {
	store     *sessionstore.Bus
	compactor *contextCompactor
	llm       chatLLM
	logger    *slog.Logger
	timeout   time.Duration

	mu      sync.Mutex
	pending map[string]struct{}
	jwts    map[string]string
	queue   chan string
	stop    chan struct{}
	wg      sync.WaitGroup
	started bool
	base    context.Context
	halt    context.CancelFunc
}

func newSummaryMaintainer(store *sessionstore.Bus, compactor *contextCompactor, client chatLLM, logger *slog.Logger) *summaryMaintainer {
	base, halt := context.WithCancel(persistdb.Background(context.Background()))
	return &summaryMaintainer{
		base:      base,
		halt:      halt,
		store:     store,
		compactor: compactor,
		llm:       client,
		logger:    logger,
		timeout:   5 * time.Minute,
		pending:   make(map[string]struct{}),
		jwts:      make(map[string]string),
		queue:     make(chan string, 4096),
		stop:      make(chan struct{}),
	}
}

func (m *summaryMaintainer) Start(workers int) {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	m.started = true
	m.mu.Unlock()
	if workers <= 0 {
		workers = 8
	}
	for i := 0; i < workers; i++ {
		m.wg.Add(1)
		safego.Go("server.summaryMaintainer", func() {
			defer m.wg.Done()
			m.loop()
		})
	}
}

func (m *summaryMaintainer) Stop() {
	m.mu.Lock()
	if !m.started {
		m.mu.Unlock()
		return
	}
	m.started = false
	close(m.stop)
	m.mu.Unlock()
	m.halt()
	m.wg.Wait()
}

// Forget drops the session's token unless a pass waits for it.
func (m *summaryMaintainer) Forget(sessionID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if _, waiting := m.pending[sessionID]; !waiting {
		delete(m.jwts, sessionID)
	}
	m.mu.Unlock()
}

func (m *summaryMaintainer) Touch(sessionID, jwt string) {
	if m == nil || sessionID == "" {
		return
	}
	m.mu.Lock()
	if jwt != "" {
		m.jwts[sessionID] = jwt
	}
	if _, dup := m.pending[sessionID]; dup {
		m.mu.Unlock()
		return
	}
	m.pending[sessionID] = struct{}{}
	m.mu.Unlock()

	select {
	case m.queue <- sessionID:
	default:
		m.mu.Lock()
		delete(m.pending, sessionID)
		m.mu.Unlock()
	}
}

func (m *summaryMaintainer) loop() {
	for {
		select {
		case <-m.stop:
			return
		case sid := <-m.queue:
			m.mu.Lock()
			delete(m.pending, sid)
			m.mu.Unlock()
			m.prepare(sid)
		}
	}
}

func (m *summaryMaintainer) takeJWT(sid string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jwts[sid]
}

func (m *summaryMaintainer) prepare(sid string) {
	defer safego.Recover("server.summaryMaintainer.prepare")
	if m.store == nil || m.compactor == nil {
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

	cfg, brain, agentID, byok := m.compactor.resolveContextConfig(context.Background(), snap.AppID, sid)
	snap.Messages = contextcompact.Sized(snap.Messages, snap.Recalls, contextcompact.ObsParamsOf(cfg), brain.Model)
	keep := 0
	if cfg != nil {
		keep = cfg.KeepRecent
	}
	keepRecent := contextcompact.KeepRecentOrDefault(keep)

	for i := len(snap.Messages) - 1; i >= 0; i-- {
		if snap.Messages[i].Role == "user" {
			if minKeep := len(snap.Messages) - i; keepRecent < minKeep {
				keepRecent = minKeep
			}
			break
		}
	}

	if cc := snap.ContextCompaction; cc != nil && cc.Recover {
		m.recoverFromLog(sid, snap, cfg, brain, agentID, byok)
		return
	}
	if !m.nearCompaction(snap, cfg, brain) {
		return
	}

	cut := contextcompact.SafeSplitIndexBudget(snap.Messages, keepRecent, contextMessageBudget(cfg, brain, snap, m.compactor.modelWindow), brain.Model)
	if lastUser := lastUserMessageIndex(snap.Messages); lastUser >= 0 && cut > lastUser {
		cut = lastUser
	}
	if cut == 0 {
		return
	}
	coversSeq := snap.Messages[cut-1].Seq
	if coversSeq == 0 {
		return
	}

	if snap.PreparedSummary != nil && coversSeq <= snap.PreparedSummary.CoversSeq {
		return
	}
	if snap.ContextCompaction != nil && coversSeq <= snap.ContextCompaction.CutoffSeq {
		return
	}
	if !m.worthRefreshing(snap, cfg, brain, cut) {
		return
	}

	summaryMax := summaryMaxTokens(cfg)

	existingCoverage := uint64(0)
	priorSummary := ""
	if snap.ContextCompaction != nil && snap.ContextCompaction.CutoffSeq > 0 {
		existingCoverage = snap.ContextCompaction.CutoffSeq
		priorSummary = snap.ContextCompaction.Summary
	}
	if snap.PreparedSummary != nil && snap.PreparedSummary.CoversSeq > existingCoverage {
		existingCoverage = snap.PreparedSummary.CoversSeq
		priorSummary = snap.PreparedSummary.Summary
	}

	s := &llmSummarizer{
		client:    m.llm,
		brain:     brain,
		appID:     snap.AppID,
		sessionID: sid,
		agentID:   agentID,
		byok:      byok,
		userJWT:   m.takeJWT(sid),
		logger:    m.logger,
		resolver:  m.compactor.credResolver,
		secrets:   m.compactor.appSecrets,
		userID:    snap.UserID,
		customer:  m.compactor.customerOf != nil && m.compactor.customerOf(m.base, sid) != "",
		window:    m.compactor.windowOf(brain, cfg, snap),
	}

	ctx, cancel := context.WithTimeout(m.base, m.timeout)
	defer cancel()

	var res contextcompact.Result

	if existingCoverage > 0 {
		var delta []sessionstore.Message
		for i := range snap.Messages[:cut] {
			if snap.Messages[i].Seq > existingCoverage {
				delta = append(delta, snap.Messages[i])
			}
		}
		if len(delta) == 0 {
			return
		}
		synthetic := append(delta, snap.Messages[cut:]...)
		res = contextcompact.SummarizeAt(ctx, synthetic, len(delta), s, summaryMax, snap.Goal, priorSummary, m.compactor.summaryOptions(brain.Model))
	} else {
		res = contextcompact.SummarizeAt(ctx, snap.Messages, cut, s, summaryMax, snap.Goal, "", m.compactor.summaryOptions(brain.Model))
	}

	if res.Strategy != contextcompact.StrategySummarize || res.CutoffSeq == 0 || strings.TrimSpace(res.Summary) == "" {
		return
	}

	if _, err := m.store.Append(ctx, sessionstore.Event{
		Type:      sessionstore.EventContextSummaryPrepared,
		SessionID: sid,
		AppID:     snap.AppID,
		UserID:    snap.UserID,
		CtxSummary: &sessionstore.ContextSummaryPayload{
			Summary:   res.Summary,
			CoversSeq: res.CutoffSeq,
			Model:     brain.Model,
		},
	}); err != nil {
		return
	}
	if m.logger != nil {
		m.logger.Info("context summary prepared (background)",
			slog.String("session_id", sid),
			slog.Uint64("covers_seq", res.CutoffSeq),
			slog.Bool("delta_mode", existingCoverage > 0))
	}
}

func (m *summaryMaintainer) recoverFromLog(sid string, snap sessionstore.SessionSnapshot, cfg *schema.ContextConfig, brain schema.Brain, agentID string, byok bool) {
	cc := snap.ContextCompaction
	prior := ""
	if cc.SummarizedSeq > 0 {
		prior = contextcompact.WithoutNotes(cc.Summary)
	}
	fctx, fcancel := context.WithTimeout(m.base, 5*time.Second)
	_ = m.store.FlushSession(fctx, sid)
	fcancel()
	full, err := m.store.Transcript(sid)
	if err != nil && len(full) == 0 {
		return
	}
	var recovered []sessionstore.Message
	for i := range full {
		if full[i].Seq > cc.SummarizedSeq && full[i].Seq <= cc.CutoffSeq {
			recovered = append(recovered, full[i])
		}
	}
	if len(recovered) == 0 {
		return
	}
	summaryMax := summaryMaxTokens(cfg)
	s := &llmSummarizer{
		client:    m.llm,
		brain:     brain,
		appID:     snap.AppID,
		sessionID: sid,
		agentID:   agentID,
		byok:      byok,
		userJWT:   m.takeJWT(sid),
		logger:    m.logger,
		resolver:  m.compactor.credResolver,
		secrets:   m.compactor.appSecrets,
		userID:    snap.UserID,
		customer:  m.compactor.customerOf != nil && m.compactor.customerOf(m.base, sid) != "",
		window:    m.compactor.windowOf(brain, cfg, snap),
	}
	ctx, cancel := context.WithTimeout(m.base, m.timeout)
	defer cancel()
	live := snap.Messages
	goal := snap.Goal
	res := contextcompact.Summarize(ctx, append(append([]sessionstore.Message(nil), recovered...), live...), len(live), s, summaryMax, goal, prior, m.compactor.summaryOptions(brain.Model))
	if res.Strategy != contextcompact.StrategySummarize || res.CutoffSeq == 0 || strings.TrimSpace(res.Summary) == "" {
		return
	}
	state, err := m.store.State(sid)
	if err != nil || state == nil {
		return
	}
	cur := state.Snapshot()
	cc = cur.ContextCompaction
	if cc == nil || !cc.Recover || res.CutoffSeq <= cc.SummarizedSeq {
		return
	}
	strategy := contextcompact.StrategyTruncate
	pending := res.CutoffSeq < cc.CutoffSeq
	if !pending {
		strategy = contextcompact.StrategySummarize
	}
	if _, err := m.store.AppendDurable(ctx, sessionstore.Event{
		Type:      sessionstore.EventContextCompacted,
		SessionID: sid,
		AppID:     cur.AppID,
		UserID:    cur.UserID,
		CtxCompact: &sessionstore.ContextCompactPayload{
			Reason:        contextcompact.CauseRecapUpdate,
			CutoffSeq:     cc.CutoffSeq,
			Summary:       res.Summary,
			Method:        "recover",
			KeepRecent:    cc.KeepRecent,
			Strategy:      strategy,
			Recover:       pending,
			SummarizedSeq: res.CutoffSeq,
		},
	}); err != nil {
		return
	}
	if m.logger != nil {
		m.logger.Info("context summary recovered truncated messages from the log",
			slog.String("session_id", sid),
			slog.Uint64("summarized_seq", res.CutoffSeq),
			slog.Uint64("cutoff_seq", cc.CutoffSeq))
	}
	if pending {
		m.Touch(sid, "")
	}
}

func envOn(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}
