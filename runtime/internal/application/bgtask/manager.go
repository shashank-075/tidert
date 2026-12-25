package bgtask

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness"

	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

var (
	ErrSignalINT  = errors.New("background: SIGINT requested")
	ErrSignalTERM = errors.New("background: SIGTERM requested")
)

type EventSink interface {
	AppendDurable(ctx context.Context, ev sessionstore.Event) (uint64, error)
}

type Waker interface {
	WakeSession(appID, sessionID, userID string)
}

type Manager struct {
	dispatcher harness.ToolDispatcher

	sink EventSink

	waker Waker

	WorkspaceTouched func(sessionID string)

	DevServerDetected func(sessionID, url string)

	MaxTasksPerSession int

	RetainCompleted time.Duration

	nowFn func() time.Time

	sessions sync.Map

	notMu         sync.Mutex
	notifications map[string][]CompletionNotification
}

type CompletionNotification struct {
	TaskID    string
	ToolName  string
	ElapsedMs int64
	Status    string
	Output    string
}

func (n CompletionNotification) Message() string {
	prefix := "[BACKGROUND TASK COMPLETED]"
	switch n.Status {
	case "errored":
		prefix = "[BACKGROUND TASK FAILED]"
	case "cancelled":
		prefix = "[BACKGROUND TASK CANCELLED]"
	case "pattern_matched":
		prefix = "[BACKGROUND TASK READY]"
	}
	msg := fmt.Sprintf("%s task_id=%s tool=%s elapsed=%.1fs",
		prefix, n.TaskID, n.ToolName, float64(n.ElapsedMs)/1000)
	if out := strings.TrimSpace(n.Output); out != "" && n.Status != "completed" {
		const max = 2000
		if len(out) > max {
			out = "…(truncated)…\n" + out[len(out)-max:]
		}
		msg += "\noutput:\n" + out
	}
	return msg
}

func (m *Manager) watchPattern(t *task) {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-t.done:
			if strings.Contains(t.live.tail(), t.notifyWhen) {
				m.firePatternNotification(t)
			}
			return
		case <-ticker.C:
			if strings.Contains(t.live.tail(), t.notifyWhen) {
				m.firePatternNotification(t)
				return
			}
		}
	}
}

func (m *Manager) firePatternNotification(t *task) {
	t.notifyOnce.Do(func() {
		elapsedMs := (time.Now().UnixNano() - t.startedAt*int64(time.Second)) / int64(time.Millisecond)
		if elapsedMs < 0 {
			elapsedMs = 0
		}
		tail := t.live.tailLines(20)
		m.enqueueNotification(t.sessionID, CompletionNotification{
			TaskID:    t.id,
			ToolName:  t.name,
			ElapsedMs: elapsedMs,
			Status:    "pattern_matched",
			Output: fmt.Sprintf(
				"Pattern %q detected in live output. Task is STILL RUNNING — use task_id=%q to monitor or cancel.\nRecent output:\n%s",
				t.notifyWhen, t.id, tail),
		})
		if m.waker != nil {
			m.waker.WakeSession(t.appID, t.sessionID, t.userID)
		}
	})
}

var localServerRe = regexp.MustCompile(`https?://(localhost|127\.0\.0\.1|0\.0\.0\.0):(\d{2,5})(/[^\s"'` + "`" + `\x1b]*)?`)

func detectLocalServerURL(s string) string {
	m := localServerRe.FindStringSubmatch(s)
	if m == nil {
		return ""
	}
	host := m[1]
	if host == "0.0.0.0" {
		host = "localhost"
	}
	path := m[3]
	if path == "" {
		path = "/"
	}
	return "http://" + host + ":" + m[2] + path
}

// LiveDevServerURL returns the URL of a dev server currently served by a running
// background task of the session, if any (detected from its live output). It is
// how a Next.js/Vite project — which ships no static build — stays capturable for
// as long as its `dev` server is alive: unlike the one-shot DevServerDetected
// hook, this can be polled on demand (e.g. gallery backfill on session open).
// Read-only and non-blocking. Empty when the session runs no such server.
func (m *Manager) LiveDevServerURL(sessionID string) string {
	v, ok := m.sessions.Load(sessionID)
	if !ok {
		return ""
	}
	tbl := v.(*sessionTable)
	tbl.mu.Lock()
	running := make([]*task, 0, len(tbl.tasks))
	for _, t := range tbl.tasks {
		if state, _ := t.state.Load().(string); state == "running" {
			running = append(running, t)
		}
	}
	tbl.mu.Unlock()
	for _, t := range running {
		if url := detectLocalServerURL(t.live.tail()); url != "" {
			return url
		}
	}
	return ""
}

func (m *Manager) watchDevServer(t *task) {
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(2 * time.Minute)
	fire := func() bool {
		url := detectLocalServerURL(t.live.tail())
		if url == "" {
			return false
		}
		t.devServerOnce.Do(func() { m.DevServerDetected(t.sessionID, url) })
		return true
	}
	for {
		select {
		case <-t.done:
			fire()
			return
		case <-ticker.C:
			if fire() {
				return
			}
		case <-deadline:
			return
		}
	}
}

const (
	DefaultMaxTasks = 100
	DefaultRetain   = 30 * time.Minute
)

func New() *Manager {
	return &Manager{
		nowFn:         time.Now,
		notifications: map[string][]CompletionNotification{},
	}
}

func (m *Manager) AttachDispatcher(d harness.ToolDispatcher) {
	m.dispatcher = d
}

func (m *Manager) AttachSink(s EventSink) {
	m.sink = s
}

func (m *Manager) AttachWaker(w Waker) {
	m.waker = w
}

type sessionTable struct {
	mu    sync.Mutex
	tasks map[string]*task
}

type task struct {
	id          string
	name        string
	args        map[string]any
	sessionID   string
	appID       string
	userID      string
	agentID     string
	state       atomic.Value
	startedAt   int64
	endedAt     atomic.Int64
	result      atomic.Value
	errMsg      atomic.Value
	live        *liveLog
	waiters     atomic.Int32
	cancel      context.CancelCauseFunc
	stdinReader *io.PipeReader
	stdinWriter *io.PipeWriter
	stdinClosed atomic.Bool

	done chan struct{}

	notifyWhen    string
	notifyOnce    sync.Once
	devServerOnce sync.Once
}

func (t *task) snapshot() harness.BackgroundStatus {
	s := harness.BackgroundStatus{
		TaskID:    t.id,
		Name:      t.name,
		StartedAt: t.startedAt,
	}
	if v := t.state.Load(); v != nil {
		s.State, _ = v.(string)
	}
	if v := t.result.Load(); v != nil {
		s.Result = v
	}
	if v := t.errMsg.Load(); v != nil {
		s.Error, _ = v.(string)
	}
	if t.live != nil {
		s.Log = t.live.tail()
	}
	return s
}

func (m *Manager) Launch(ctx context.Context, req harness.LaunchRequest) (string, error) {
	t, err := m.launch(ctx, req, false)
	if err != nil {
		return "", err
	}
	return t.id, nil
}

// launch starts a task. With awaited, the caller is counted as a waiter before the task runs, so a task that ends at
// once is not also reported as a notification; the caller must then call await exactly once.
func (m *Manager) launch(ctx context.Context, req harness.LaunchRequest, awaited bool) (*task, error) {
	if m.dispatcher == nil {
		return nil, errors.New("background: dispatcher not attached")
	}
	sessionID := req.SessionID
	if sessionID == "" {
		sessionID = "anon"
	}
	if req.Tool == "" {
		return nil, errors.New("background: name required")
	}

	tbl := m.tableFor(sessionID)
	tbl.mu.Lock()
	max := m.MaxTasksPerSession
	if max <= 0 {
		max = DefaultMaxTasks
	}
	if len(tbl.tasks) >= max {
		m.reapLocked(tbl)
		if len(tbl.tasks) >= max {
			tbl.mu.Unlock()
			return nil, fmt.Errorf("background: per-session cap reached (%d)", max)
		}
	}
	id := uuid.NewString()
	taskCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	stdinR, stdinW := io.Pipe()
	t := &task{
		id:          id,
		name:        req.Tool,
		args:        req.Args,
		sessionID:   sessionID,
		appID:       req.AppID,
		userID:      req.UserID,
		agentID:     req.AgentID,
		startedAt:   m.now().Unix(),
		cancel:      cancel,
		stdinReader: stdinR,
		stdinWriter: stdinW,
		live:        &liveLog{},
		done:        make(chan struct{}),
		notifyWhen:  req.NotifyWhen,
	}
	t.state.Store("running")
	if awaited {
		t.waiters.Add(1)
	}
	tbl.tasks[id] = t
	tbl.mu.Unlock()

	m.emit(t, "running", 0)

	safego.Go("bgtask.runTask", func() { m.runTask(taskCtx, t) })

	return t, nil
}

func (m *Manager) runTask(ctx context.Context, t *task) {
	defer close(t.done)
	if t.notifyWhen != "" {
		safego.Go("bgtask.watchPattern", func() { m.watchPattern(t) })
	}
	if m.DevServerDetected != nil {
		safego.Go("bgtask.watchDevServer", func() { m.watchDevServer(t) })
	}
	defer func() {
		if r := recover(); r != nil {
			if s, _ := t.state.Load().(string); s == "running" {
				t.endedAt.Store(m.now().UnixNano())
				t.errMsg.Store(fmt.Sprintf("background task panicked: %v", r))
				t.state.Store("errored")
				m.enqueueNotification(t.sessionID, CompletionNotification{
					TaskID: t.id, ToolName: t.name, Status: "errored",
					Output: fmt.Sprintf("panic: %v", r),
				})
				if m.waker != nil {
					m.waker.WakeSession(t.appID, t.sessionID, t.userID)
				}
			}
		}
	}()
	defer func() {
		t.stdinClosed.Store(true)
		_ = t.stdinWriter.Close()
		_ = t.stdinReader.Close()
	}()

	dispatchCtx := tool.WithStdinPipe(tool.WithLiveSink(tool.WithBackground(ctx), t.live), t.stdinReader)
	out := m.dispatcher.Dispatch(dispatchCtx, harness.ToolInvocation{
		CallID:    t.id,
		Name:      t.name,
		Args:      t.args,
		AppID:     t.appID,
		AgentID:   t.agentID,
		UserID:    t.userID,
		SessionID: t.sessionID,
	})
	endNano := m.now().UnixNano()

	txt := ""
	for _, p := range out.Parts {
		txt += p.Text
	}

	state := "completed"
	reason := ""
	if out.Status == "errored" {
		state = "errored"
		reason = out.Error
	}
	if ctx.Err() != nil {
		state = "cancelled"
		if reason == "" {
			reason = ctx.Err().Error()
		}
	}

	if txt != "" {
		t.result.Store(txt)
	}
	if reason != "" {
		t.errMsg.Store(reason)
	}
	t.endedAt.Store(endNano)
	t.state.Store(state)

	elapsedMs := (endNano - t.startedAt*int64(time.Second)) / int64(time.Millisecond)
	if elapsedMs < 0 {
		elapsedMs = 0
	}

	m.emit(t, state, elapsedMs)

	if m.WorkspaceTouched != nil && t.sessionID != "" {
		m.WorkspaceTouched(t.sessionID)
	}

	if t.waiters.Load() == 0 {
		const maxNotifyOutput = 8 << 10
		notifyOut := txt
		if len(notifyOut) > maxNotifyOutput {
			notifyOut = "…(truncated)…\n" + notifyOut[len(notifyOut)-maxNotifyOutput:]
		}
		m.enqueueNotification(t.sessionID, CompletionNotification{
			TaskID:    t.id,
			ToolName:  t.name,
			ElapsedMs: elapsedMs,
			Status:    state,
			Output:    notifyOut,
		})
		if m.waker != nil {
			m.waker.WakeSession(t.appID, t.sessionID, t.userID)
		}
	}
}

func (m *Manager) emit(t *task, state string, elapsedMs int64) {
	if m.sink == nil {
		return
	}
	errMsg, _ := t.errMsg.Load().(string)
	if state != "errored" {
		errMsg = ""
	}
	_, _ = m.sink.AppendDurable(context.Background(), sessionstore.Event{
		Type:          sessionstore.EventBackgroundTask,
		SessionID:     t.sessionID,
		AppID:         t.appID,
		UserID:        t.userID,
		CorrelationID: t.id,
		Background: &sessionstore.BackgroundTaskPayload{
			TaskID:        t.id,
			Tool:          t.name,
			Label:         taskLabel(t),
			State:         state,
			Error:         errMsg,
			ElapsedMs:     elapsedMs,
			StartedAtUnix: t.startedAt,
		},
	})
}

func taskLabel(t *task) string {
	action := t.name
	if idx := strings.LastIndex(action, "."); idx >= 0 {
		action = action[idx+1:]
	}
	primaryKeys := []string{"command", "query", "url", "path", "file_path", "filePath", "pattern", "task", "prompt"}
	for _, k := range primaryKeys {
		if v, ok := t.args[k].(string); ok && v != "" {
			short := strings.ReplaceAll(v, "\n", " ")
			if len(short) > 80 {
				short = short[:79] + "…"
			}
			return action + " › " + short
		}
	}
	for _, v := range t.args {
		if s, ok := v.(string); ok && s != "" {
			short := strings.ReplaceAll(s, "\n", " ")
			if len(short) > 80 {
				short = short[:79] + "…"
			}
			return action + " › " + short
		}
	}
	return action
}

const maxPendingNotifications = 256

func (m *Manager) enqueueNotification(sessionID string, n CompletionNotification) {
	m.notMu.Lock()
	defer m.notMu.Unlock()
	if m.notifications == nil {
		m.notifications = map[string][]CompletionNotification{}
	}
	q := append(m.notifications[sessionID], n)
	if len(q) > maxPendingNotifications {
		q = q[len(q)-maxPendingNotifications:]
	}
	m.notifications[sessionID] = q
}

func (m *Manager) DrainNotifications(sessionID string) []CompletionNotification {
	m.notMu.Lock()
	defer m.notMu.Unlock()
	if m.notifications == nil {
		return nil
	}
	q := m.notifications[sessionID]
	if len(q) == 0 {
		return nil
	}
	delete(m.notifications, sessionID)
	return q
}

func (m *Manager) DrainNotificationsPeek(sessionID string) []CompletionNotification {
	m.notMu.Lock()
	defer m.notMu.Unlock()
	q := m.notifications[sessionID]
	out := make([]CompletionNotification, len(q))
	copy(out, q)
	return out
}

func (m *Manager) Status(_ context.Context, sessionID, taskID string) (harness.BackgroundStatus, error) {
	tbl := m.tableFor(sessionID)
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	t, ok := tbl.tasks[taskID]
	if !ok {
		return harness.BackgroundStatus{}, fmt.Errorf("background: task %q not found", taskID)
	}
	return t.snapshot(), nil
}

func (m *Manager) Wait(ctx context.Context, sessionID, taskID string, timeoutSecs float64) (harness.BackgroundStatus, error) {
	tbl := m.tableFor(sessionID)
	tbl.mu.Lock()
	t, ok := tbl.tasks[taskID]
	tbl.mu.Unlock()
	if !ok {
		return harness.BackgroundStatus{}, fmt.Errorf("background: task %q not found", taskID)
	}

	t.waiters.Add(1)
	return m.await(ctx, t, timeoutSecs)
}

// await waits for a task on which the caller is already counted as a waiter. It leaves before it reads the state: a
// task still running at that point sees no waiter when it ends, so its completion is always notified.
func (m *Manager) await(ctx context.Context, t *task, timeoutSecs float64) (harness.BackgroundStatus, error) {
	if timeoutSecs > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSecs*float64(time.Second)))
		defer cancel()
	}
	select {
	case <-t.done:
		t.waiters.Add(-1)
		return t.snapshot(), nil
	case <-ctx.Done():
		t.waiters.Add(-1)
		return t.snapshot(), ctx.Err()
	}
}

func (m *Manager) Cancel(_ context.Context, sessionID, taskID string) error {
	tbl := m.tableFor(sessionID)
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	t, ok := tbl.tasks[taskID]
	if !ok {
		return fmt.Errorf("background: task %q not found", taskID)
	}
	t.cancel(nil)
	return nil
}

func (m *Manager) SendStdin(_ context.Context, sessionID, taskID, input string) error {
	tbl := m.tableFor(sessionID)
	tbl.mu.Lock()
	t, ok := tbl.tasks[taskID]
	tbl.mu.Unlock()
	if !ok {
		return fmt.Errorf("background: task %q not found", taskID)
	}
	if t.stdinWriter == nil || t.stdinClosed.Load() {
		return fmt.Errorf("background: task %q has no stdin pipe (task may have finished or not support stdin injection)", taskID)
	}
	_, err := io.WriteString(t.stdinWriter, input)
	return err
}

func (m *Manager) Signal(_ context.Context, sessionID, taskID, sig string) error {
	tbl := m.tableFor(sessionID)
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	t, ok := tbl.tasks[taskID]
	if !ok {
		return fmt.Errorf("background: task %q not found", taskID)
	}
	switch strings.ToUpper(sig) {
	case "SIGINT", "INT", "2":
		t.cancel(ErrSignalINT)
	case "SIGTERM", "TERM", "15":
		t.cancel(ErrSignalTERM)
	default:
		return fmt.Errorf("background: unsupported signal %q (use SIGINT or SIGTERM)", sig)
	}
	return nil
}

func (m *Manager) CancelAllForSession(sessionID string) int {
	tbl := m.tableFor(sessionID)
	tbl.mu.Lock()
	cancels := make([]context.CancelCauseFunc, 0, len(tbl.tasks))
	for _, t := range tbl.tasks {
		if state, _ := t.state.Load().(string); state == "running" {
			cancels = append(cancels, t.cancel)
		}
	}
	tbl.mu.Unlock()
	for _, c := range cancels {
		c(nil)
	}
	return len(cancels)
}

func (m *Manager) List(_ context.Context, sessionID string) ([]harness.BackgroundStatus, error) {
	tbl := m.tableFor(sessionID)
	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	m.reapLocked(tbl)
	out := make([]harness.BackgroundStatus, 0, len(tbl.tasks))
	for _, t := range tbl.tasks {
		out = append(out, t.snapshot())
	}
	return out, nil
}

func (m *Manager) reapLocked(tbl *sessionTable) {
	retain := m.RetainCompleted
	if retain <= 0 {
		retain = DefaultRetain
	}
	cutoff := m.now().Add(-retain).UnixNano()
	for id, t := range tbl.tasks {
		state, _ := t.state.Load().(string)
		if state == "running" {
			continue
		}
		ended := t.endedAt.Load()
		if ended == 0 || ended < cutoff {
			delete(tbl.tasks, id)
		}
	}
}

func (m *Manager) tableFor(sessionID string) *sessionTable {
	if v, ok := m.sessions.Load(sessionID); ok {
		return v.(*sessionTable)
	}
	fresh := &sessionTable{tasks: make(map[string]*task)}
	if actual, loaded := m.sessions.LoadOrStore(sessionID, fresh); loaded {
		return actual.(*sessionTable)
	}
	return fresh
}

func (m *Manager) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

var _ harness.BackgroundManager = (*Manager)(nil)
