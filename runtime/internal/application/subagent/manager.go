package subagent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

const (
	DefaultAgentRetain = 30 * time.Minute
	maxTaskShown       = 2000
	agentReapInterval  = 1 * time.Minute
)

var (
	ErrNotFound      = errors.New("agent: not found")
	ErrDepth         = errors.New("agent: max delegation depth exceeded")
	ErrNoNestedSpawn = errors.New("agent: this app does not let a sub-agent start other sub-agents (runtime.sub_agents.max_depth)")
	ErrBudget        = errors.New("agent: this conversation started all the sub-agents its app allows (runtime.sub_agents.max_runs)")
	ErrNoRunner      = errors.New("agent: no runner attached")
	ErrNotRunning    = errors.New("agent: the run is not running")
)

type SubAgentRunner interface {
	RunSubAgent(ctx context.Context, spec harness.SubAgentSpec) (harness.AgentResult, error)
}

type EventSink interface {
	AppendDurable(ctx context.Context, ev sessionstore.Event) (uint64, error)
}

type BatchSink interface {
	AppendDurableBatch(ctx context.Context, evs []sessionstore.Event) ([]uint64, error)
}

type SpawnRequest struct {
	AppID        string
	RootSession  string
	UserID       string
	UserJWT      string
	AgentID      string
	Task         string
	MemorySeed   string
	ParentRunID  string
	ParentCallID string

	ClientContext map[string]any
	TraceParent   string

	InheritContext bool
}

type Manager struct {
	runner SubAgentRunner
	sink   EventSink
	logger *slog.Logger

	MaxDepth         int
	MaxAgentsPerRoot int
	Settings         func(appID string) Settings

	RetainCompleted time.Duration
	now             func() time.Time

	roots sync.Map

	reapStop chan struct{}
	reapOnce sync.Once

	progressMu sync.Mutex
	progressQ  []*agentState
	publishing bool

	unread func(root, runID string)
}

func New(logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{logger: logger, now: time.Now}
}

func (m *Manager) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (m *Manager) retain() time.Duration {
	if m.RetainCompleted > 0 {
		return m.RetainCompleted
	}
	return DefaultAgentRetain
}

func (m *Manager) AttachRunner(r SubAgentRunner) { m.runner = r }
func (m *Manager) AttachSink(s EventSink)        { m.sink = s }

func (m *Manager) AttachUnread(fn func(root, runID string)) { m.unread = fn }

func (m *Manager) Deliver(root, runID string, put func() error) error {
	a := m.lookup(root, runID)
	if a == nil {
		return ErrNotFound
	}
	a.inboxMu.Lock()
	defer a.inboxMu.Unlock()
	if a.inboxClosed || a.terminal() {
		return ErrNotRunning
	}
	if s, _ := a.status.Load().(string); s != "running" {
		return ErrNotRunning
	}
	return put()
}

func (m *Manager) closeInbox(a *agentState, root string) {
	a.inboxMu.Lock()
	closed := a.inboxClosed
	a.inboxClosed = true
	a.inboxMu.Unlock()
	if !closed && m.unread != nil {
		m.unread(root, a.runID)
	}
}

type Settings struct {
	MaxDepth     *int
	MaxParallel  int
	MaxRuns      int
	RunTimeout   time.Duration
	RunMaxTokens int64
}

func (m *Manager) settings(appID string) Settings {
	var s Settings
	if m.Settings != nil {
		s = m.Settings(appID)
	}
	if m.MaxAgentsPerRoot > 0 && (s.MaxRuns == 0 || m.MaxAgentsPerRoot < s.MaxRuns) {
		s.MaxRuns = m.MaxAgentsPerRoot
	}
	return s
}

func (s Settings) allowsDepth(depth, operatorMax int) error {
	levels := 1
	if s.MaxDepth != nil {
		levels = *s.MaxDepth
	}
	if operatorMax > 0 && (levels == 0 || operatorMax < levels) {
		levels = operatorMax
	}
	if levels == 0 || depth < levels {
		return nil
	}
	if levels == 1 {
		return ErrNoNestedSpawn
	}
	return fmt.Errorf("%w (%d levels)", ErrDepth, levels)
}

func (m *Manager) admit(rt *rootTable, req SpawnRequest, extra int) (int, context.Context, Settings, error) {
	set := m.settings(req.AppID)
	depth := 0
	var parentCtx context.Context = context.Background()
	if req.ParentRunID != "" {
		if p := rt.agents[req.ParentRunID]; p != nil {
			depth = p.depth + 1
			parentCtx = p.ctx
		}
	}
	if err := set.allowsDepth(depth, m.MaxDepth); err != nil {
		return 0, nil, set, err
	}
	if set.MaxRuns > 0 && rt.started+extra > set.MaxRuns {
		return 0, nil, set, fmt.Errorf("%w (%d)", ErrBudget, set.MaxRuns)
	}
	if set.MaxParallel > 0 && rt.slots == nil {
		rt.slots = make(chan struct{}, set.MaxParallel)
	}
	return depth, parentCtx, set, nil
}

type rootTable struct {
	mu      sync.RWMutex
	agents  map[string]*agentState
	started int
	slots   chan struct{}
}

type agentState struct {
	runID        string
	agentID      string
	rootSession  string
	parentRunID  string
	parentCallID string
	task         string
	depth        int
	fork         bool
	startedNano  int64

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	status       atomic.Value
	endedNano    atomic.Int64
	result       atomic.Value
	errMsg       atomic.Value
	cancelReason atomic.Value
	tokenBudget  int64
	billed       atomic.Int64
	overBudget   atomic.Bool

	mgr   *Manager
	dirty atomic.Bool

	toolCalls   atomic.Int64
	llmCalls    atomic.Int64
	tokensIn    atomic.Int64
	tokensOut   atomic.Int64
	children    atomic.Int64
	currentTool atomic.Value

	inboxMu     sync.Mutex
	inboxClosed bool
}

func (a *agentState) AddLLMCall(promptTokens, completionTokens int) {
	a.llmCalls.Add(1)
	if a.tokenBudget > 0 && a.billed.Add(int64(promptTokens+completionTokens)) >= a.tokenBudget {
		a.cancelReason.Store(fmt.Sprintf("the run used its %d tokens (runtime.sub_agents.run_max_tokens)", a.tokenBudget))
		a.overBudget.Store(true)
		a.cancel()
	}
	// tokensIn = the CURRENT context size (the last call's prompt), NOT the sum
	// of every call's prompt: an agentic loop re-sends the whole growing context
	// each iteration, so summing prompt tokens over-counts it many times over.
	// tokensOut stays a running sum — each completion is genuinely new tokens.
	if promptTokens > 0 {
		a.tokensIn.Store(int64(promptTokens))
	}
	a.tokensOut.Add(int64(completionTokens))
	a.changed()
}

func (a *agentState) AddToolCall(toolName string) {
	a.toolCalls.Add(1)
	if toolName != "" {
		a.currentTool.Store(toolName)
	}
	a.changed()
}

func (a *agentState) changed() {
	if a.mgr != nil {
		a.mgr.markProgress(a)
	}
}

func (a *agentState) snapshot() Snapshot {
	s := Snapshot{
		RunID: a.runID, AgentID: a.agentID, RootSession: a.rootSession,
		ParentRunID: a.parentRunID, Depth: a.depth, StartedAtUnix: a.startedNano / int64(time.Second),
		ToolCalls: a.toolCalls.Load(), LLMCalls: a.llmCalls.Load(),
		TokensIn: a.tokensIn.Load(), TokensOut: a.tokensOut.Load(), Children: a.children.Load(),
	}
	if v, ok := a.status.Load().(string); ok {
		s.Status = v
	}
	if v, ok := a.errMsg.Load().(string); ok {
		s.Error = v
	}
	if v, ok := a.result.Load().(harness.AgentResult); ok {
		s.Content = v.Content
	}
	end := a.endedNano.Load()
	if end == 0 {
		s.DurationMs = (time.Now().UnixNano() - a.startedNano) / int64(time.Millisecond)
	} else {
		s.DurationMs = (end - a.startedNano) / int64(time.Millisecond)
	}
	return s
}

func (m *Manager) rootFor(root string) *rootTable {
	if v, ok := m.roots.Load(root); ok {
		return v.(*rootTable)
	}
	fresh := &rootTable{agents: map[string]*agentState{}}
	if actual, loaded := m.roots.LoadOrStore(root, fresh); loaded {
		return actual.(*rootTable)
	}
	return fresh
}

func (m *Manager) lockRoot(root string) *rootTable {
	for {
		rt := m.rootFor(root)
		rt.mu.Lock()
		if cur, ok := m.roots.Load(root); ok && cur.(*rootTable) == rt {
			return rt
		}
		rt.mu.Unlock()
	}
}

func (a *agentState) terminal() bool {
	if a.endedNano.Load() == 0 {
		return false
	}
	switch a.status.Load().(string) {
	case "completed", "errored", "cancelled":
		return true
	}
	return false
}

func (m *Manager) Start(ctx context.Context) {
	m.reapStop = make(chan struct{})
	stop := m.reapStop
	go func() {
		defer func() { _ = recover() }()
		t := time.NewTicker(agentReapInterval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				m.reapAll()
			case <-stop:
				return
			case <-ctx.Done():
				return
			}
		}
	}()
}

func (m *Manager) Stop() {
	if m.reapStop == nil {
		return
	}
	m.reapOnce.Do(func() { close(m.reapStop) })
}

func (m *Manager) reapAll() {
	cutoff := m.clock().Add(-m.retain()).UnixNano()
	m.roots.Range(func(k, v any) bool {
		rt := v.(*rootTable)
		rt.mu.Lock()
		for id, a := range rt.agents {
			if a.terminal() && a.endedNano.Load() < cutoff {
				delete(rt.agents, id)
			}
		}
		if len(rt.agents) == 0 {
			m.roots.Delete(k)
		}
		rt.mu.Unlock()
		return true
	})
}

func (m *Manager) SpawnBatch(_ context.Context, reqs []SpawnRequest) ([]string, error) {
	if len(reqs) == 0 {
		return nil, nil
	}
	if m.runner == nil {
		return nil, ErrNoRunner
	}
	root := reqs[0].RootSession
	rt := m.lockRoot(root)

	runIDs := make([]string, len(reqs))
	states := make([]*agentState, len(reqs))

	sets := make([]Settings, len(reqs))
	for i, req := range reqs {
		depth, parentCtx, set, err := m.admit(rt, req, len(reqs))
		if err != nil {
			rt.mu.Unlock()
			return nil, err
		}
		sets[i] = set
		runID := harness.NewAgentRunID(req.AgentID)
		actx, cancel := context.WithCancel(parentCtx)
		a := &agentState{
			runID: runID, agentID: req.AgentID, rootSession: req.RootSession,
			parentRunID: req.ParentRunID, parentCallID: req.ParentCallID, task: truncateRunes(req.Task, maxTaskShown),
			depth: depth, fork: req.InheritContext, startedNano: m.clock().UnixNano(),
			ctx: actx, cancel: cancel, done: make(chan struct{}), mgr: m,
		}
		a.status.Store("running")
		rt.agents[runID] = a
		if req.ParentRunID != "" {
			if p := rt.agents[req.ParentRunID]; p != nil {
				p.children.Add(1)
				p.changed()
			}
		}
		runIDs[i] = runID
		states[i] = a
	}
	rt.started += len(reqs)
	slots := rt.slots
	rt.mu.Unlock()

	m.emitStarted(states)
	for i, a := range states {
		safego.Go("subagent.runAgent", func() { m.runAgent(a, reqs[i], sets[i], slots) })
	}
	return runIDs, nil
}

func (m *Manager) Spawn(_ context.Context, req SpawnRequest) (string, error) {
	if m.runner == nil {
		return "", ErrNoRunner
	}
	rt := m.lockRoot(req.RootSession)
	depth, parentCtx, set, err := m.admit(rt, req, 1)
	if err != nil {
		rt.mu.Unlock()
		return "", err
	}

	runID := harness.NewAgentRunID(req.AgentID)
	actx, cancel := context.WithCancel(parentCtx)
	a := &agentState{
		runID: runID, agentID: req.AgentID, rootSession: req.RootSession,
		parentRunID: req.ParentRunID, parentCallID: req.ParentCallID, task: truncateRunes(req.Task, maxTaskShown),
		depth: depth, fork: req.InheritContext, startedNano: m.clock().UnixNano(),
		ctx: actx, cancel: cancel, done: make(chan struct{}), mgr: m,
	}
	a.status.Store("running")
	rt.agents[runID] = a
	if req.ParentRunID != "" {
		if p := rt.agents[req.ParentRunID]; p != nil {
			p.children.Add(1)
			p.changed()
		}
	}
	rt.started++
	slots := rt.slots
	rt.mu.Unlock()

	m.emit(a, "running")
	safego.Go("subagent.runAgent", func() { m.runAgent(a, req, set, slots) })
	return runID, nil
}

func (m *Manager) runAgent(a *agentState, req SpawnRequest, set Settings, slots chan struct{}) {

	defer a.cancel()
	defer close(a.done)
	defer func() {
		if r := recover(); r != nil {
			m.closeInbox(a, req.RootSession)
			a.endedNano.Store(m.clock().UnixNano())
			a.errMsg.Store(fmt.Sprintf("panic: %v", r))
			a.status.Store("errored")
			m.emit(a, "errored")
			m.logger.Error("agent_panic", slog.String("run_id", a.runID), slog.Any("panic", r))
		}
	}()

	if slots != nil {
		select {
		case slots <- struct{}{}:
		default:
			a.status.Store("queued")
			m.markProgress(a)
			select {
			case slots <- struct{}{}:
			case <-a.ctx.Done():
			}
			if a.ctx.Err() == nil {
				a.status.Store("running")
				m.markProgress(a)
			}
		}
		if a.ctx.Err() == nil {
			defer func() { <-slots }()
		}
	}
	runCtx := a.ctx
	if set.RunTimeout > 0 {
		var stop context.CancelFunc
		runCtx, stop = context.WithTimeoutCause(a.ctx, set.RunTimeout, errRunTimeout(set.RunTimeout))
		defer stop()
	}
	if set.RunMaxTokens > 0 {
		a.tokenBudget = set.RunMaxTokens
	}
	ctx := harness.WithRecorder(runCtx, a)
	var res harness.AgentResult
	var err error
	if runCtx.Err() != nil {
		err = context.Cause(runCtx)
	} else {
		res, err = m.runner.RunSubAgent(ctx, harness.SubAgentSpec{
			AppID: req.AppID, ParentSession: req.RootSession, UserID: req.UserID, UserJWT: req.UserJWT,
			ClientContext: req.ClientContext,
			TraceParent:   req.TraceParent,
			AgentID:       req.AgentID, RunID: a.runID, Task: req.Task, MemorySeed: req.MemorySeed, Depth: a.depth,
			InheritContext: req.InheritContext,
			SkipFlowEntry:  true,
		})
	}

	m.closeInbox(a, req.RootSession)
	a.endedNano.Store(m.clock().UnixNano())
	a.result.Store(res)
	status := "completed"
	if err != nil {
		status = "errored"
		a.errMsg.Store(err.Error())
		if cause := context.Cause(runCtx); a.ctx.Err() == nil && cause != nil {
			a.errMsg.Store(cause.Error())
		} else if a.overBudget.Load() {
			a.errMsg.Store(a.cancelReason.Load())
		} else if a.ctx.Err() != nil {
			status = "cancelled"
			if reason, ok := a.cancelReason.Load().(string); ok && reason != "" {
				a.errMsg.Store(reason)
			} else {
				a.errMsg.Store(a.ctx.Err().Error())
			}
		}
	}
	a.status.Store(status)
	m.emit(a, status)
}

func (m *Manager) lookup(root, runID string) *agentState {
	v, ok := m.roots.Load(root)
	if !ok {
		return nil
	}
	rt := v.(*rootTable)
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.agents[runID]
}

func (m *Manager) Wait(ctx context.Context, root, runID string, timeout time.Duration) (Snapshot, error) {
	a := m.lookup(root, runID)
	if a == nil {
		return Snapshot{}, ErrNotFound
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	select {
	case <-a.done:
		return a.snapshot(), nil
	case <-ctx.Done():
		return a.snapshot(), ctx.Err()
	}
}

func (m *Manager) WaitAll(ctx context.Context, root string, runIDs []string, timeout time.Duration) ([]Snapshot, error) {
	if len(runIDs) == 0 {
		return nil, nil
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	agents := m.lookupAll(root, runIDs)
	out := make([]Snapshot, len(runIDs))
	var firstErr error
	for i, a := range agents {
		if a == nil {
			if firstErr == nil {
				firstErr = ErrNotFound
			}
			continue
		}
		select {
		case <-a.done:
		case <-ctx.Done():
			if firstErr == nil {
				firstErr = ctx.Err()
			}
		}
		out[i] = a.snapshot()
	}
	return out, firstErr
}

func (m *Manager) lookupAll(root string, runIDs []string) []*agentState {
	out := make([]*agentState, len(runIDs))
	v, ok := m.roots.Load(root)
	if !ok {
		return out
	}
	rt := v.(*rootTable)
	rt.mu.RLock()
	for i, id := range runIDs {
		out[i] = rt.agents[id]
	}
	rt.mu.RUnlock()
	return out
}

func (m *Manager) Status(root, runID string) (Snapshot, error) {
	a := m.lookup(root, runID)
	if a == nil {
		return Snapshot{}, ErrNotFound
	}
	return a.snapshot(), nil
}

func (m *Manager) List(root string) []Snapshot {
	v, ok := m.roots.Load(root)
	if !ok {
		return nil
	}
	rt := v.(*rootTable)
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	out := make([]Snapshot, 0, len(rt.agents))
	for _, a := range rt.agents {
		out = append(out, a.snapshot())
	}
	return out
}

func (m *Manager) Cancel(root, runID string) error {
	a := m.lookup(root, runID)
	if a == nil {
		return ErrNotFound
	}
	a.cancel()
	return nil
}

func (m *Manager) CancelWithReason(root, runID, reason string) (int, error) {
	a := m.lookup(root, runID)
	if a == nil {
		return 0, ErrNotFound
	}
	if reason != "" {
		a.cancelReason.Store(reason)
	}
	return m.CancelTree(root, runID), nil
}

func (m *Manager) CancelTree(root, runID string) int {
	v, ok := m.roots.Load(root)
	if !ok {
		return 0
	}
	rt := v.(*rootTable)
	rt.mu.Lock()
	var cancels []context.CancelFunc
	for _, a := range rt.agents {
		if a.runID == runID || a.parentRunID == runID || isDescendant(rt.agents, a.runID, runID) {
			cancels = append(cancels, a.cancel)
		}
	}
	rt.mu.Unlock()
	for _, c := range cancels {
		c()
	}
	return len(cancels)
}

func isDescendant(agents map[string]*agentState, runID, ancestorID string) bool {
	a, ok := agents[runID]
	if !ok {
		return false
	}
	if a.parentRunID == ancestorID {
		return true
	}
	if a.parentRunID == "" {
		return false
	}
	return isDescendant(agents, a.parentRunID, ancestorID)
}

func (m *Manager) CancelAll(root string) int {
	v, ok := m.roots.Load(root)
	if !ok {
		return 0
	}
	rt := v.(*rootTable)
	rt.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(rt.agents))
	for _, a := range rt.agents {
		cancels = append(cancels, a.cancel)
	}
	rt.mu.Unlock()
	for _, c := range cancels {
		c()
	}
	return len(cancels)
}

func (m *Manager) markProgress(a *agentState) {
	if m.sink == nil || !a.dirty.CompareAndSwap(false, true) {
		return
	}
	m.progressMu.Lock()
	m.progressQ = append(m.progressQ, a)
	start := !m.publishing
	m.publishing = true
	m.progressMu.Unlock()
	if start {
		safego.Go("subagent.progress", m.publishProgress)
	}
}

func (m *Manager) publishProgress() {
	for {
		m.progressMu.Lock()
		batch := m.progressQ
		m.progressQ = nil
		if len(batch) == 0 {
			m.publishing = false
			m.progressMu.Unlock()
			return
		}
		m.progressMu.Unlock()

		byRoot := map[string][]sessionstore.Event{}
		var order []string
		for _, a := range batch {
			a.dirty.Store(false)
			if a.endedNano.Load() != 0 {
				continue
			}
			if _, seen := byRoot[a.rootSession]; !seen {
				order = append(order, a.rootSession)
			}
			byRoot[a.rootSession] = append(byRoot[a.rootSession], m.progressEvent(a))
		}
		for _, root := range order {
			evs := byRoot[root]
			if bs, ok := m.sink.(BatchSink); ok && len(evs) > 1 {
				_, _ = bs.AppendDurableBatch(context.Background(), evs)
				continue
			}
			for _, ev := range evs {
				_, _ = m.sink.AppendDurable(context.Background(), ev)
			}
		}
	}
}

func (m *Manager) progressEvent(a *agentState) sessionstore.Event {
	status := "running"
	if v, ok := a.status.Load().(string); ok && v != "" {
		status = v
	}
	tool, _ := a.currentTool.Load().(string)
	return sessionstore.Event{
		Type:          sessionstore.EventAgentProgress,
		SessionID:     a.rootSession,
		CorrelationID: a.runID,
		Agent: &sessionstore.AgentPayload{
			RunID:       a.runID,
			ParentRunID: a.parentRunID,
			Kind:        a.agentID,
			Status:      status,
			Depth:       a.depth,
			Fork:        a.fork,
			ToolCalls:   a.toolCalls.Load(),
			LLMCalls:    a.llmCalls.Load(),
			TokensIn:    a.tokensIn.Load(),
			TokensOut:   a.tokensOut.Load(),
			Children:    a.children.Load(),
			DurationMs:  (m.clock().UnixNano() - a.startedNano) / int64(time.Millisecond),
			CurrentTool: tool,
		},
	}
}

func (m *Manager) emit(a *agentState, status string) {
	if m.sink == nil {
		m.logger.Warn("agent_emit_skipped", slog.String("reason", "no sink attached"),
			slog.String("run_id", a.runID), slog.String("status", status))
		return
	}
	m.append(m.eventFor(a, status))
}

func (m *Manager) emitStarted(states []*agentState) {
	if m.sink == nil || len(states) == 0 {
		return
	}
	if batch, ok := m.sink.(BatchSink); ok && len(states) > 1 {
		evs := make([]sessionstore.Event, len(states))
		for i, a := range states {
			evs[i] = m.eventFor(a, "running")
		}
		seqs, err := batch.AppendDurableBatch(context.Background(), evs)
		if err == nil {
			return
		}
		for i := range evs {
			if i >= len(seqs) || seqs[i] == 0 {
				m.append(evs[i])
			}
		}
		return
	}
	for _, a := range states {
		m.emit(a, "running")
	}
}

func (m *Manager) eventFor(a *agentState, status string) sessionstore.Event {
	payload := &sessionstore.AgentPayload{
		RunID:          a.runID,
		ParentRunID:    a.parentRunID,
		ParentCallID:   a.parentCallID,
		Kind:           a.agentID,
		ChildSessionID: a.rootSession + "::agent::" + a.runID,
		Status:         status,
		Depth:          a.depth,
		Fork:           a.fork,
	}
	evType := sessionstore.EventAgentSpawn
	if status == "running" {
		payload.Task = a.task
	} else {
		evType = sessionstore.EventAgentResult
		if v, ok := a.result.Load().(harness.AgentResult); ok {
			payload.ResultSummary = truncateRunes(v.Content, 500)
		}

		if status != "completed" {
			payload.Error, _ = a.errMsg.Load().(string)
		}
		payload.ToolCalls = a.toolCalls.Load()
		payload.LLMCalls = a.llmCalls.Load()
		payload.TokensIn = a.tokensIn.Load()
		payload.TokensOut = a.tokensOut.Load()
		if end := a.endedNano.Load(); end > 0 {
			payload.DurationMs = (end - a.startedNano) / int64(time.Millisecond)
		}
	}
	return sessionstore.Event{
		Type:          evType,
		SessionID:     a.rootSession,
		CorrelationID: a.runID,
		Agent:         payload,
	}
}

func (m *Manager) append(ev sessionstore.Event) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if _, err := m.sink.AppendDurable(context.Background(), ev); err == nil {
			return
		} else {
			lastErr = err
		}
		time.Sleep(time.Duration(attempt+1) * 50 * time.Millisecond)
	}
	m.logger.Warn("agent_emit_failed", slog.String("type", string(ev.Type)),
		slog.String("session", ev.SessionID), slog.String("run_id", ev.CorrelationID),
		slog.Any("err", lastErr))
}

type runTimeoutError time.Duration

func (e runTimeoutError) Error() string {
	return fmt.Sprintf("the run took longer than its %s (runtime.sub_agents.run_timeout)", time.Duration(e))
}

func errRunTimeout(d time.Duration) error { return runTimeoutError(d) }

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
