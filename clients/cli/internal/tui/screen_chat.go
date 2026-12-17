package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/tidert/tidert/clients/cli/internal/client"
	"github.com/tidert/tidert/clients/cli/internal/theme"
)

type ChatScreen struct {
	client          *client.Client
	appID           string
	appName         string
	appVersion      string
	sessionID       string
	resumeSessionID string
	workdir         string
	reqWorkdir      string
	userID          string
	theme           *theme.Theme

	input    *Input
	messages *Messages
	sidebar  *Sidebar

	rt       *client.Realtime
	connStop chan struct{}
	envCh    chan client.Envelope

	width  int
	height int

	pendingTurn  bool
	currentPhase string

	sendQueue []string

	streamBuf string

	streamingTools   map[string]*streamingTool
	streamingToolIDs []string

	thinkBuf string

	turnTokens      int
	turnTokensExact bool

	turnTokensBase int
	turnRounds     int

	ctxUsed   int
	ctxWindow int

	compacting bool

	connState client.ConnState
	lastErr   error

	connRetrying bool

	loadingSession bool

	lastSent string

	searching     bool
	searchQuery   string
	searchMatches []int
	searchPos     int

	picker     *Picker
	pickerKind string

	approval *ApprovalPrompt

	askForm *AskForm

	complActive   bool
	complCursor   int
	complFiltered []slashCmdSpec

	toasts       []toastItem
	ticking      bool
	shimmerFrame int

	help bool

	drillParent string

	model string

	seenSeq map[string]uint64

	agentCalls map[string]bool

	agentRunCall map[string]string

	agentChild    map[string]string
	agentRunChild map[string]string

	agentRunKind map[string]string

	agentToolCount      map[string]int
	lastAgentCallByKind map[string]string

	parallelArgs map[string][]string

	todos []todoItem

	subActivity []*subAgentActivity

	pendingApproval string

	approvalCallID string

	modes   []client.Mode
	modeIdx int
}

type subAgentActivity struct {
	runID    string
	kind     string
	finished []TimelineEntry
	running  []TimelineEntry
	settling []TimelineEntry
	hidden   int
}

const (
	subActivityFinishedMax = 2
	subActivityRunMax      = 4

	activityFadeTicks   = 1
	activitySettleTicks = 3
)

type animTickMsg struct{}

const animInterval = 120 * time.Millisecond

func (s *ChatScreen) ensureTick() tea.Cmd {
	if s.ticking || !s.animating() {
		return nil
	}
	s.ticking = true
	return s.tickCmd()
}

func (s *ChatScreen) animating() bool {
	return s.pendingTurn || len(s.toasts) > 0 || s.shimmering() || s.messages.HasRunning() ||
		len(s.streamingToolIDs) > 0 || s.loadingSession || (s.picker != nil && s.picker.Loading())
}

func (s *ChatScreen) tickCmd() tea.Cmd {
	return tea.Tick(animInterval, func(time.Time) tea.Msg { return animTickMsg{} })
}

type slashCmdSpec struct {
	Name string
	Desc string
}

var allSlashCommands = []slashCmdSpec{
	{Name: "sessions", Desc: "switch to another session of this app"},
	{Name: "apps", Desc: "switch to another installed app"},
	{Name: "new", Desc: "start a fresh session"},
	{Name: "theme", Desc: "switch color theme (live)"},
	{Name: "help", Desc: "show all slash commands"},
	{Name: "quit", Desc: "exit the TUI"},
}

type TimelineEntry struct {
	Type  string
	Label string

	CallID string

	age    int
	settle int
	ok     bool
}

func NewChatScreen(c *client.Client, appID string, m *Model) *ChatScreen {
	uid := ""
	if m.creds != nil {
		uid = client.DefaultUserID(m.creds)
	} else {
		uid = client.DefaultUserID(nil)
	}
	return &ChatScreen{
		client:    c,
		appID:     appID,
		appName:   m.statusBar.AppName,
		theme:     m.theme,
		userID:    uid,
		input:     NewInput(m.theme),
		messages:  NewMessages(m.theme),
		sidebar:   NewSidebar(m.theme),
		envCh:     make(chan client.Envelope, 1024),
		connState: client.ConnStateConnecting,
	}
}

type sessionCreatedMsg struct {
	sessionID string
	workdir   string
	workspace string

	resume bool
	err    error
}

type messagePostedMsg struct {
	err error
}

type realtimeReadyMsg struct {
	rt   *client.Realtime
	stop chan struct{}
	err  error
}

type envelopeMsg struct {
	env client.Envelope
}

type approvalResolvedMsg struct {
	err error
}

type connStateMsg struct {
	state client.ConnState
	err   error
}

type sessionLoadTimeoutMsg struct{ sessionID string }

type connectRetryMsg struct{}

type abortResultMsg struct {
	err error
}

type modelLoadedMsg struct {
	model string
}

type modesLoadedMsg struct {
	modes  []client.Mode
	active string
}

func (s *ChatScreen) FetchModel() tea.Cmd {
	c := s.client
	appID := s.appID
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		model, err := c.AppModel(ctx, appID)
		if err != nil {
			client.Debugf("chat: AppModel failed: %v", err)
			return modelLoadedMsg{}
		}
		return modelLoadedMsg{model: model}
	}
}

type appInfoMsg struct{ name, version string }

func (s *ChatScreen) FetchAppInfo() tea.Cmd {
	c := s.client
	appID := s.appID
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		app, err := c.GetApp(ctx, appID)
		if err != nil {
			return appInfoMsg{}
		}
		return appInfoMsg{name: app.Name, version: app.Version}
	}
}

func (s *ChatScreen) FetchModes() tea.Cmd {
	c := s.client
	appID := s.appID
	sid := s.sessionID
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		modes, err := c.AppModes(ctx, appID)
		if err != nil {
			client.Debugf("chat: AppModes failed: %v", err)
			return modesLoadedMsg{}
		}
		active := ""
		if sid != "" {
			active, _ = c.SessionActiveMode(ctx, appID, sid)
		}
		return modesLoadedMsg{modes: modes, active: active}
	}
}

func (s *ChatScreen) applyModes(modes []client.Mode, active string) {
	s.modes = modes
	s.modeIdx = 0
	if active != "" {
		for i, md := range modes {
			if md.ID == active {
				s.modeIdx = i
				break
			}
		}
	}
	s.syncModeFooter()
}

func (s *ChatScreen) cycleMode() {
	if len(s.modes) == 0 {
		return
	}
	s.modeIdx = (s.modeIdx + 1) % len(s.modes)
	s.syncModeFooter()
}

func (s *ChatScreen) activeModeID() string {
	if s.modeIdx < 0 || s.modeIdx >= len(s.modes) {
		return ""
	}
	return s.modes[s.modeIdx].ID
}

func (s *ChatScreen) syncModeFooter() {
	if s.modeIdx < 0 || s.modeIdx >= len(s.modes) {
		s.input.SetMode("")
		return
	}
	md := s.modes[s.modeIdx]
	label := md.Label
	if md.Icon != "" {
		label = md.Icon + " " + label
	}
	s.input.SetMode(label)
}

func (s *ChatScreen) Bootstrap() tea.Cmd {
	c := s.client
	appID := s.appID
	resume := s.resumeSessionID
	return func() tea.Msg {
		if resume != "" {
			return sessionCreatedMsg{sessionID: resume, resume: true}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp, err := c.CreateSession(ctx, appID, client.CreateSessionRequest{
			Workdir: s.reqWorkdir,
		})
		if err != nil {
			return sessionCreatedMsg{err: err}
		}
		return sessionCreatedMsg{sessionID: resp.SessionID, workdir: resp.Workdir, workspace: resp.Workspace}
	}
}

func (s *ChatScreen) connectRealtime() tea.Cmd {
	return func() tea.Msg {
		rt, err := client.NewRealtime(client.RealtimeOptions{
			BaseURL: s.client.BaseURL(),
			Token:   s.client.BearerToken(),
			UserID:  s.userID,
		})
		if err != nil {
			return realtimeReadyMsg{err: err}
		}
		ch := s.envCh
		rt.OnEnvelope(func(env client.Envelope) {
			select {
			case ch <- env:
			default:

				if isTransientEnvelope(env) {
					return
				}
				select {
				case <-ch:
				default:
				}
				select {
				case ch <- env:
				default:
				}
			}
		})
		stateCh := make(chan struct {
			state client.ConnState
			err   error
		}, 16)
		rt.OnState(func(st client.ConnState, e error) {
			select {
			case stateCh <- struct {
				state client.ConnState
				err   error
			}{st, e}:
			default:
			}
		})

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client.Debugf("chat: rt.Connect starting...")
		if err := rt.Connect(ctx); err != nil {
			client.Debugf("chat: rt.Connect failed: %v", err)
			_ = rt.Close()
			return realtimeReadyMsg{err: err}
		}
		client.Debugf("chat: rt.Connect ok ; joining session=%s", s.sessionID)
		if err := rt.JoinSession(s.appID, s.sessionID); err != nil {
			client.Debugf("chat: rt.JoinSession failed: %v", err)
			_ = rt.Close()
			return realtimeReadyMsg{err: err}
		}

		stop := make(chan struct{})
		go s.pumpStates(stateCh, stop)

		return realtimeReadyMsg{rt: rt, stop: stop}
	}
}

func (s *ChatScreen) scheduleConnectRetry() tea.Cmd {
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg { return connectRetryMsg{} })
}

func (s *ChatScreen) scheduleSessionLoadTimeout() tea.Cmd {
	sid := s.sessionID
	return tea.Tick(8*time.Second, func(time.Time) tea.Msg { return sessionLoadTimeoutMsg{sessionID: sid} })
}

func (s *ChatScreen) pumpStates(in <-chan struct {
	state client.ConnState
	err   error
}, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case ev := <-in:
			payload := map[string]any{"state": int(ev.state)}
			if ev.err != nil {
				payload["err"] = ev.err.Error()
			}
			select {
			case s.envCh <- client.Envelope{Type: "__conn__", Payload: payload}:
			case <-stop:
				return
			}
		}
	}
}

func (s *ChatScreen) PostMessage(content string) tea.Cmd {
	c := s.client
	appID := s.appID
	sid := s.sessionID
	mode := s.activeModeID()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := c.PostMessage(ctx, appID, sid, content, mode); err != nil {
			return messagePostedMsg{err: err}
		}
		return messagePostedMsg{}
	}
}

func (s *ChatScreen) sendOrQueue(content string) tea.Cmd {
	s.lastSent = content
	if s.pendingTurn {
		s.sendQueue = append(s.sendQueue, content)

		return s.ensureTick()
	}
	s.pendingTurn = true
	return s.PostMessage(content)
}

func (s *ChatScreen) retryLast() tea.Cmd {
	if s.pendingTurn || strings.TrimSpace(s.lastSent) == "" {
		return nil
	}
	s.addToast(toastInfo, "retrying…")
	return tea.Batch(s.sendOrQueue(s.lastSent), s.ensureTick())
}

func (s *ChatScreen) enterSearch() {
	s.searching = true
	s.searchQuery = ""
	s.searchMatches = nil
	s.searchPos = 0
	s.input.Blur()
}

func (s *ChatScreen) exitSearch() {
	s.searching = false
	s.searchQuery = ""
	s.searchMatches = nil
	s.messages.ClearSelection()
	s.input.Focus()
}

func (s *ChatScreen) runSearch() {
	s.searchMatches = nil
	q := strings.ToLower(strings.TrimSpace(s.searchQuery))
	if q == "" {
		s.messages.ClearSelection()
		return
	}
	for i, m := range s.messagesSnapshot() {
		if strings.Contains(strings.ToLower(m.Content+"\n"+m.ToolArg+"\n"+m.ToolOutput), q) {
			s.searchMatches = append(s.searchMatches, i)
		}
	}
	if len(s.searchMatches) == 0 {
		s.messages.ClearSelection()
		return
	}
	s.searchPos = 0
	s.messages.SelectIndex(s.searchMatches[0])
}

func (s *ChatScreen) searchStep(d int) {
	n := len(s.searchMatches)
	if n == 0 {
		return
	}
	s.searchPos = ((s.searchPos+d)%n + n) % n
	s.messages.SelectIndex(s.searchMatches[s.searchPos])
}

func (s *ChatScreen) welcomeCard(width int) string {
	th := s.theme
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color(th.TextMuted))
	title := lipgloss.NewStyle().Foreground(lipgloss.Color(th.Primary)).Bold(true).Render(s.appName)

	meta := []string{}
	if s.model != "" {
		meta = append(meta, "model "+s.model)
	}
	if i := s.modeIdx; i >= 0 && i < len(s.modes) {
		meta = append(meta, "mode "+s.modes[i].Label)
	}
	lines := []string{title}
	if len(meta) > 0 {
		lines = append(lines, muted.Render(strings.Join(meta, "  ·  ")))
	}
	lines = append(lines, "")

	key := lipgloss.NewStyle().Foreground(lipgloss.Color(th.Accent)).Bold(true)
	tip := func(k, d string) string { return key.Render(k) + muted.Render("  "+d) }
	lines = append(lines, muted.Italic(true).Render("type a message to start"))
	lines = append(lines, "")
	lines = append(lines, tip("/help", "all commands"))
	if len(s.modes) > 1 {
		lines = append(lines, tip("⇧⇥   ", "switch mode"))
	}
	lines = append(lines, tip("^f   ", "search transcript"))

	body := lipgloss.JoinVertical(lipgloss.Center, lines...)
	bw := width - 8
	if bw > 56 {
		bw = 56
	}
	if bw < 24 {
		bw = 24
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(th.BorderSubtle)).
		Padding(1, 3).
		Width(bw).
		Align(lipgloss.Center).
		Render(body)
}

func overlayBottomRight(area string, areaW int, pill string) string {
	lines := strings.Split(area, "\n")
	if len(lines) == 0 {
		return area
	}
	x := areaW - lipgloss.Width(pill) - 1
	if x < 0 {
		x = 0
	}
	li := len(lines) - 1
	left := ansi.Truncate(lines[li], x, "")
	if w := lipgloss.Width(left); w < x {
		left += strings.Repeat(" ", x-w)
	}
	lines[li] = left + pill
	return strings.Join(lines, "\n")
}

func (s *ChatScreen) searchBar(width int) string {
	th := s.theme
	label := lipgloss.NewStyle().Foreground(lipgloss.Color(th.Primary)).Bold(true).Render("🔍 ")
	var query string
	if s.searchQuery == "" {
		query = lipgloss.NewStyle().Foreground(lipgloss.Color(th.TextMuted)).Italic(true).Render("type to search…")
	} else {
		query = lipgloss.NewStyle().Foreground(lipgloss.Color(th.Text)).Render(s.searchQuery)
	}
	info := ""
	if s.searchQuery != "" {
		if len(s.searchMatches) == 0 {
			info = lipgloss.NewStyle().Foreground(lipgloss.Color(th.Warning)).Render("no matches")
		} else {
			info = lipgloss.NewStyle().Foreground(lipgloss.Color(th.TextMuted)).
				Render(fmt.Sprintf("%d/%d", s.searchPos+1, len(s.searchMatches)))
		}
	}
	hint := lipgloss.NewStyle().Foreground(lipgloss.Color(th.TextMuted)).Faint(true).
		Render("↑↓ nav · ↵ next · esc close")
	left := label + query
	right := info
	if right != "" {
		right += "  "
	}
	right += hint
	gap := width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		gap = 1
	}
	return left + strings.Repeat(" ", gap) + right
}

func (s *ChatScreen) handleSearchKey(key string) {
	switch key {
	case "esc":
		s.exitSearch()
	case "enter", "down", "ctrl+n":
		s.searchStep(+1)
	case "up", "ctrl+p":
		s.searchStep(-1)
	case "backspace":
		if r := []rune(s.searchQuery); len(r) > 0 {
			s.searchQuery = string(r[:len(r)-1])
			s.runSearch()
		}
	case "ctrl+u":
		s.searchQuery = ""
		s.runSearch()
	default:
		if r := []rune(key); len(r) == 1 && unicode.IsPrint(r[0]) {
			s.searchQuery += key
			s.runSearch()
		}
	}
}

func (s *ChatScreen) dequeueSend() tea.Cmd {
	if s.pendingTurn || len(s.sendQueue) == 0 {
		return nil
	}
	next := s.sendQueue[0]
	s.sendQueue = s.sendQueue[1:]
	s.pendingTurn = true
	return s.PostMessage(next)
}

func waitForEnvelope(ch <-chan client.Envelope) tea.Cmd {
	return func() tea.Msg {
		env, ok := <-ch
		if !ok {
			return nil
		}
		if env.Type == "__conn__" {
			st := client.ConnStateConnecting
			if v, ok := env.Payload["state"].(int); ok {
				st = client.ConnState(v)
			}
			var err error
			if v, ok := env.Payload["err"].(string); ok && v != "" {
				err = fmt.Errorf("%s", v)
			}
			return connStateMsg{state: st, err: err}
		}
		return envelopeMsg{env: env}
	}
}

const sidebarFraction = 0.20

const sidebarMin = 24

const bodySidebarGap = 1

func computeSidebarWidth(totalWidth int) int {
	w := int(float64(totalWidth) * sidebarFraction)
	if w < sidebarMin {
		w = sidebarMin
	}
	return w
}

func (s *ChatScreen) SetSize(w, h int) {
	s.width = w
	s.height = h

	sidebarW := computeSidebarWidth(w)
	bodyW := w - sidebarW - bodySidebarGap
	if bodyW < 30 {
		bodyW = 30
	}
	s.input.SetWidth(bodyW)
	inputH := s.input.Height()
	bodyH := h - inputH
	if bodyH < 3 {
		bodyH = 3
	}
	s.messages.SetSize(bodyW, bodyH)
	s.sidebar.SetSize(sidebarW, h)
}

func (s *ChatScreen) View() string {
	if s.width == 0 || s.height == 0 {
		return ""
	}

	bodyW := s.width - computeSidebarWidth(s.width) - bodySidebarGap
	if bodyW < 30 {
		bodyW = 30
	}

	s.input.SetQueued(len(s.sendQueue))
	bottomBlock := s.input.View()
	if s.searching {
		bottomBlock = lipgloss.JoinVertical(lipgloss.Left, s.searchBar(bodyW), s.input.View())
	} else if s.askForm != nil {
		bottomBlock = lipgloss.JoinVertical(lipgloss.Left, s.askForm.Card(bodyW), s.input.View())
	} else if s.approval != nil {
		bottomBlock = lipgloss.JoinVertical(lipgloss.Left, s.approval.Card(bodyW), s.input.View())
	}
	msgsH := s.height - lipgloss.Height(bottomBlock)
	if msgsH < 1 {
		msgsH = 1
	}

	var messagesFilled string
	if s.loadingSession {

		glyph := shimmerGlyphs[(s.shimmerFrame/shimmerSlow)%len(shimmerGlyphs)]
		spinner := lipgloss.NewStyle().Foreground(lipgloss.Color(s.theme.Primary)).Render(glyph) +
			lipgloss.NewStyle().Foreground(lipgloss.Color(s.theme.TextMuted)).Render("  loading session…")
		messagesFilled = lipgloss.Place(bodyW, msgsH, lipgloss.Center, lipgloss.Center,
			spinner, lipgloss.WithWhitespaceChars(" "))
	} else if s.messages.Empty() && s.streamBuf == "" {

		messagesFilled = lipgloss.Place(bodyW, msgsH, lipgloss.Center, lipgloss.Center,
			s.welcomeCard(bodyW), lipgloss.WithWhitespaceChars(" "))
	} else {
		rendered := s.messages.View()
		if lines := strings.Split(rendered, "\n"); len(lines) > msgsH {
			rendered = strings.Join(lines[len(lines)-msgsH:], "\n")
		}
		messagesFilled = lipgloss.NewStyle().
			Width(bodyW).
			MaxWidth(bodyW).
			Height(msgsH).
			Render(rendered)

		if !s.messages.AtBottom() {
			label := "↓ latest"
			if n := s.messages.BelowCount(); n > 0 {
				label = fmt.Sprintf("↓ %d new", n)
			}
			pill := lipgloss.NewStyle().
				Foreground(lipgloss.Color(s.theme.Background)).
				Background(lipgloss.Color(s.theme.Primary)).
				Bold(true).
				Render(" " + label + " ")
			messagesFilled = overlayBottomRight(messagesFilled, bodyW, pill)
		}
	}

	if s.askForm == nil && s.approval == nil && s.complActive && len(s.complFiltered) > 0 {
		popup := s.renderCompletionPopup(bodyW)
		popupH := lipgloss.Height(popup)

		msgsLines := strings.Split(messagesFilled, "\n")
		keep := len(msgsLines) - popupH
		if keep < 1 {
			keep = 1
		}
		messagesFilled = strings.Join(msgsLines[:keep], "\n")
		bottomBlock = lipgloss.JoinVertical(lipgloss.Left, popup, s.input.View())
	} else if s.askForm == nil && s.approval == nil && s.shimmering() {

		shimmer := lipgloss.NewStyle().Width(bodyW).Render(s.renderShimmer())

		msgsLines := strings.Split(messagesFilled, "\n")
		if len(msgsLines) > 2 {
			messagesFilled = strings.Join(msgsLines[:len(msgsLines)-2], "\n")
		}
		bottomBlock = lipgloss.JoinVertical(lipgloss.Left, "", shimmer, s.input.View())
	}
	body := lipgloss.JoinVertical(lipgloss.Left, messagesFilled, bottomBlock)

	body = lipgloss.NewStyle().Width(bodyW).MaxWidth(bodyW).Render(body)

	body = lipgloss.NewStyle().MarginRight(bodySidebarGap).Render(body)

	stats := SidebarStats{
		AppName:     s.appName,
		Workdir:     s.workdir,
		Phase:       s.currentPhase,
		PendingTurn: s.pendingTurn,
		Todos:       s.todos,
		SubAgents:   s.subAgentViews(),
		Approval:    s.pendingApproval,
		SpinFrame:   s.messages.SpinFrame(),
		Mode:        s.activeModeID(),
		Version:     s.appVersion,
	}
	base := lipgloss.JoinHorizontal(lipgloss.Top, body, s.sidebar.View(stats))

	if s.help {
		return renderHelp(s.theme, s.width, s.height)
	}
	if s.picker != nil {
		s.picker.SetSize(s.width, s.height)
		if s.picker.Loading() {
			s.picker.SetSpin(s.shimmerFrame)
		}
		return s.picker.View()
	}
	return s.overlayToasts(base)
}

func (s *ChatScreen) Update(msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case sessionCreatedMsg:
		if m.err != nil {
			client.Debugf("chat: sessionCreated err=%v", m.err)
			s.fail("session", m.err)
			return nil
		}
		client.Debugf("chat: sessionCreated id=%s", m.sessionID)
		s.sessionID = m.sessionID
		if m.workdir != "" {
			s.workdir = m.workdir
		} else if m.workspace != "" {
			s.workdir = m.workspace
		}

		cmds := []tea.Cmd{
			s.connectRealtime(),
			waitForEnvelope(s.envCh),

			s.FetchModes(),
		}
		if m.resume {

			s.loadingSession = true
			cmds = append(cmds, s.scheduleSessionLoadTimeout(), s.ensureTick())
		}
		return tea.Batch(cmds...)

	case realtimeReadyMsg:
		if m.err != nil {

			s.connState = client.ConnStateReconnecting
			s.lastErr = m.err
			s.loadingSession = false
			s.connRetrying = true
			return tea.Batch(s.scheduleConnectRetry(), s.ensureTick())
		}

		s.connRetrying = false
		if s.connStop != nil {
			close(s.connStop)
		}
		if s.rt != nil {
			_ = s.rt.Close()
		}
		s.rt = m.rt
		s.connStop = m.stop
		s.connState = client.ConnStateConnected

		return nil

	case connectRetryMsg:

		if s.connState == client.ConnStateConnected || s.sessionID == "" {
			return nil
		}
		return s.connectRealtime()

	case sessionLoadTimeoutMsg:

		if m.sessionID == s.sessionID && s.loadingSession {
			s.loadingSession = false
			s.messages.GotoBottom()
		}
		return nil

	case connStateMsg:
		s.connState = m.state
		if m.err != nil {
			s.lastErr = m.err
		}

		return tea.Batch(waitForEnvelope(s.envCh), s.ensureTick())

	case envelopeMsg:
		s.handleEnvelope(m.env)

		return tea.Batch(waitForEnvelope(s.envCh), s.dequeueSend(), s.ensureTick())

	case animTickMsg:
		s.pruneToasts()
		s.advanceActivity()
		s.shimmerFrame++

		s.messages.RefreshRunning()

		if len(s.streamingToolIDs) > 0 {
			s.refreshStreamingTools()
		}
		if s.animating() {
			return s.tickCmd()
		}
		s.ticking = false
		return nil

	case messagePostedMsg:

		if m.err != nil {
			s.fail("send failed", m.err)
			s.pendingTurn = false
			return s.dequeueSend()
		}

		return nil

	case modelLoadedMsg:
		s.model = m.model
		return nil

	case appInfoMsg:
		if m.name != "" {
			s.appName = m.name
		}
		s.appVersion = m.version
		return nil

	case modesLoadedMsg:
		s.applyModes(m.modes, m.active)
		return nil

	case abortResultMsg:
		if m.err != nil {
			s.addToast(toastError, "interrupt failed: "+m.err.Error())
			return s.ensureTick()
		}
		return nil

	case approvalResolvedMsg:

		if m.err != nil && s.approval != nil {
			s.lastErr = m.err
			s.approval.submitting = false
			s.approval.decision = ""
			s.appendInlineSystem("approval failed: " + m.err.Error())
		}
		if m.err != nil && s.askForm != nil {
			s.lastErr = m.err
			s.askForm.submitting = false
			s.appendInlineSystem("answer failed: " + m.err.Error())
		}
		return nil

	case tea.KeyMsg:

		if s.help {
			s.help = false
			return nil
		}

		if s.askForm != nil {
			if s.askForm.submitting {
				return nil
			}
			action := s.askForm.Update(msg)
			switch {
			case action.Cancelled:
				s.askForm.submitting = true
				return s.resolveAsk("denied", "")
			case action.Submit:
				s.askForm.submitting = true
				return s.resolveAsk("approved", action.Answer)
			}
			return nil
		}

		if s.approval != nil {
			if s.approval.submitting {
				return nil
			}
			switch m.String() {
			case "y", "a":
				s.approval.submitting = true
				s.approval.decision = "approved"
				return s.resolveApproval("approved")
			case "n", "d", "esc":
				s.approval.submitting = true
				s.approval.decision = "denied"
				return s.resolveApproval("denied")
			}
			return nil
		}

		if s.picker != nil {
			action := s.picker.Update(msg)
			if action.Cancelled {
				s.picker = nil
				s.pickerKind = ""
				return nil
			}
			if action.Selected != "" {
				kind := s.pickerKind
				selected := action.Selected
				s.picker = nil
				s.pickerKind = ""
				return s.handlePickerSelection(kind, selected)
			}
			if action.Deleted != "" {

				return s.deleteSession(action.Deleted)
			}
			return nil
		}

		if s.searching {
			s.handleSearchKey(m.String())
			return nil
		}

		if m.String() == "ctrl+f" {
			s.enterSearch()
			return nil
		}
		if m.String() == "ctrl+r" {
			return s.retryLast()
		}

		if m.String() == "end" && strings.TrimSpace(s.input.Value()) == "" {
			s.messages.GotoBottom()
			return nil
		}

		if !s.complActive {
			switch m.String() {
			case "ctrl+p":
				s.messages.SelectPrev()
				return nil
			case "ctrl+n":
				s.messages.SelectNext()
				return nil
			}
		}

		if m.String() == "enter" && s.messages.HasSelection() {
			if sel, ok := s.messages.SelectedMessage(); ok {
				if child := s.agentChild[sel.CallID]; child != "" {
					return s.drillIntoChild(child)
				}
			}
		}

		if m.String() == "esc" && !s.complActive {
			if s.drillParent != "" {
				return s.popDrill()
			}
			if s.messages.HasSelection() {
				s.messages.ClearSelection()
				return nil
			}
			if s.pendingTurn {
				return s.abortTurn()
			}
		}

		if m.String() == "ctrl+y" {
			return s.copyMessage()
		}

		if m.String() == "ctrl+o" {
			s.messages.ToggleAllTools()
			return nil
		}

		if m.String() == "shift+tab" && !s.complActive && len(s.modes) > 1 {
			s.cycleMode()
			return nil
		}

		if s.complActive {
			switch m.String() {
			case "esc":
				s.complActive = false
				s.complCursor = 0
				return nil
			case "up", "ctrl+p":
				if s.complCursor > 0 {
					s.complCursor--
				}
				return nil
			case "down", "ctrl+n":
				if s.complCursor < len(s.complFiltered)-1 {
					s.complCursor++
				}
				return nil
			case "tab":

				if len(s.complFiltered) > 0 {
					name := s.complFiltered[s.complCursor].Name
					s.replaceInputWith("/" + name + " ")
					s.refreshCompletion()
				}
				return nil
			case "enter":

				if len(s.complFiltered) > 0 {
					name := s.complFiltered[s.complCursor].Name
					s.input.ta.Reset()
					s.complActive = false
					s.complCursor = 0
					return s.dispatchCommand("/" + name)
				}
				return nil
			}
		}

		s.messages.ClearSelection()
		inputCmd := s.input.Update(msg)

		s.refreshCompletion()
		if content, ok := s.input.Submit(); ok {
			s.complActive = false
			s.complCursor = 0
			s.input.Remember(content)

			if strings.HasPrefix(content, "/") {
				return tea.Batch(inputCmd, s.dispatchCommand(content))
			}
			return tea.Batch(inputCmd, s.sendOrQueue(content))
		}

		var vpCmd tea.Cmd
		if k := m.String(); k == "pgup" || k == "pgdown" {
			vpCmd = s.messages.Update(msg)
		}
		return tea.Batch(inputCmd, vpCmd)

	case pickerItemsMsg:
		if m.err != nil {
			s.picker = nil
			s.fail("load", m.err)
			return nil
		}

		if s.picker != nil && s.picker.Loading() {
			s.picker.title = m.title
			s.picker.SetItems(m.items, m.deletable)
		} else {
			s.picker = NewPicker(s.theme, m.title, m.items)
			s.picker.deletable = m.deletable
		}
		s.pickerKind = m.kind
		return nil

	case sessionDeletedMsg:
		if m.err != nil {
			s.fail("delete session", m.err)
			return s.ensureTick()
		}
		s.addToast(toastSuccess, "session deleted")
		if m.wasCurrent {

			s.picker = nil
			s.pickerKind = ""
			return tea.Batch(s.newSession(), s.ensureTick())
		}

		return tea.Batch(s.loadSessionsPicker(), s.ensureTick())

	case switchSessionMsg:
		if m.err != nil {
			s.fail("switch", m.err)
			return nil
		}
		s.workdir = m.workdir
		return s.applySessionSwitch(m.sessionID)

	case quitMsg:
		return tea.Quit

	case tea.PasteMsg:

		if s.approval != nil || s.picker != nil {
			return nil
		}
		s.input.Insert(m.Content)
		s.refreshCompletion()
		return nil

	case tea.MouseClickMsg:

		if m.Button == tea.MouseLeft && s.approval == nil && !s.complActive &&
			m.X < s.messages.Width() && m.Y < s.messages.Height() {
			if s.messages.ToggleAt(m.Y) {
				return nil
			}
		}
		return s.messages.Update(msg)

	case tea.MouseMsg:
		return s.messages.Update(msg)
	}
	return nil
}

func (s *ChatScreen) handleEnvelope(env client.Envelope) {
	client.Debugf("chat: handleEnvelope type=%s seq=%d session=%s active=%s", env.Type, env.Seq, env.SessionID, s.sessionID)
	s.ensureAgentMaps()

	if env.Seq > 0 {
		if last, ok := s.seenSeq[env.SessionID]; ok && env.Seq <= last {
			client.Debugf("chat: dropping duplicate envelope session=%s seq=%d", env.SessionID, env.Seq)
			return
		}
		s.seenSeq[env.SessionID] = env.Seq
	}

	if env.AgentRunID != "" && env.RootSessionID != "" && env.RootSessionID == s.sessionID {
		s.handleSubAgentActivity(env)
		return
	}

	if env.SessionID != "" && s.sessionID != "" && env.SessionID != s.sessionID {
		client.Debugf("chat: dropping cross-session envelope")
		return
	}

	if env.Type == "replay_done" {
		if s.loadingSession {
			s.loadingSession = false
			s.messages.GotoBottom()
		}
		return
	}

	switch env.Type {
	case "user_message", "assistant_message", "system_message":
		s.appendMessageFromEnvelope(env)

		if env.Type == "assistant_message" {
			s.streamBuf = ""
			s.messages.SetStreaming("")

			s.thinkBuf = ""
			s.messages.SetThinking("")

			s.turnRounds++
			s.turnTokensBase = s.turnTokens
		}

	case "assistant_delta":

		delta := payloadPartsText(env.Payload)
		s.streamBuf += delta
		if env.LiveOutputTokens > 0 {

			s.turnTokens = s.turnTokensBase + env.LiveOutputTokens
		}
		s.messages.SetStreaming(s.streamBuf)

	case "assistant_reasoning_delta":

		s.thinkBuf += payloadStr(env.Payload, "reasoning")
		s.messages.SetThinking(s.thinkBuf)

	case "turn_started":
		s.pendingTurn = true
		s.currentPhase = "running"
		s.turnTokens = 0
		s.turnTokensBase = 0
		s.turnRounds = 0
		s.turnTokensExact = false
		s.subActivity = nil
		s.compacting = false
		s.thinkBuf = ""
		s.messages.SetThinking("")

	case "turn_phase_changed":
		phase := ""
		if v, ok := env.Payload["phase"].(string); ok {
			phase = v
		}
		s.currentPhase = phase

	case "token_usage", "cost_update":

		if v, ok := env.Payload["tokens_out"].(float64); ok && v > 0 {
			if s.turnRounds <= 1 {
				s.turnTokens = int(v)
				s.turnTokensExact = true
			} else if int(v) > s.turnTokens {
				s.turnTokens = int(v)
			}
		}

	case "context_tokens":

		if v, ok := env.Payload["total"].(float64); ok {
			s.ctxUsed = int(v)
		}
		if v, ok := env.Payload["window"].(float64); ok && v > 0 {
			s.ctxWindow = int(v)
		}
		s.input.SetContext(s.ctxUsed, s.ctxWindow)

	case "context_compacting":

		s.compacting = true

	case "context_compacted":

		s.compacting = false

		if payloadInt(env.Payload, "messages_dropped") <= 0 {
			return
		}
		freed := payloadInt(env.Payload, "tokens_freed")
		summary := "compaction complete"
		if freed > 0 {
			summary = fmt.Sprintf("compaction complete · %s tokens freed", humanizeTokens(int(freed)))
		}

		used := payloadInt(env.Payload, "new_context_tokens")
		if used <= 0 {
			used = payloadInt(env.Payload, "tokens_before") - freed
		}
		gauge := ""
		if used > 0 && s.ctxWindow > 0 {
			gauge = fmt.Sprintf("ctx %s/%s", humanizeTokens(int(used)), humanizeTokens(s.ctxWindow))
		}

		if used > 0 {
			s.ctxUsed = int(used)
			s.input.SetContext(s.ctxUsed, s.ctxWindow)
		}
		s.injectCompaction(env, summary, gauge)

	case "turn_ended":
		s.pendingTurn = false
		s.currentPhase = ""

		s.streamBuf = ""
		s.messages.SetStreaming("")
		s.thinkBuf = ""
		s.messages.SetThinking("")
		s.clearAllStreamingTools()

		s.messages.FinalizeRunning()

		s.finalizeActivity()
		s.compacting = false

		status := payloadStr(env.Payload, "status")
		reason := payloadStr(env.Payload, "reason")
		switch status {
		case "errored":
			s.injectMessage("error", friendlyError(reason))
		case "interrupted":
			s.injectMessage("error", friendlyInterrupt(reason))
		}

	case "session_interrupted":

		s.pendingTurn = false
		s.currentPhase = ""
		s.streamBuf = ""
		s.messages.SetStreaming("")
		s.messages.FinalizeRunning()
		s.finalizeActivity()

	case "message_started", "message_done":

		if env.Type == "message_started" {
			s.streamBuf = ""
			s.messages.SetStreaming("")
		}

	case "tool_call":

		if kind, task, ok := agentSpawnArgs(env.Payload); ok {
			callID := payloadStr(env.Payload, "call_id")
			s.ensureAgentMaps()
			s.agentCalls[callID] = true

			s.lastAgentCallByKind[kind] = callID

			s.clearStreamingTool(callID)

			s.upsertChip(env, "agent", callID, kind, "running", 0, oneLine(task, 64), "", "")
			break
		}
		name := toolDisplayName(env.Payload)
		if isHiddenTool(stripModulePrefix(name)) {
			break
		}

		if payloadStr(env.Payload, "status") == "streaming" {

			s.setStreamingTool(payloadStr(env.Payload, "call_id"), name)
			if env.LiveOutputTokens > 0 {
				s.turnTokens = s.turnTokensBase + env.LiveOutputTokens
			}
			break
		}
		callID := payloadStr(env.Payload, "call_id")
		if stripModulePrefix(name) == "run_parallel" {

			s.clearStreamingTool(callID)
			s.ensureAgentMaps()
			if callID != "" {
				s.parallelArgs[callID] = parallelTaskArgs(effectiveToolArgs(env.Payload))
			}
		} else {

			s.clearStreamingTool(callID)
		}

		s.upsertToolChip(env, callID, name, "running", 0, toolArgHint(env.Payload), "", "")

	case "tool_result":

		if callID := payloadStr(env.Payload, "call_id"); s.agentCalls[callID] {

			snap := parseAgentSnapshot(env.Payload)
			kind := snapStr(snap, "agent_id")
			status := snapStr(snap, "status")
			if status == "" {
				status = payloadStr(env.Payload, "status")
			}
			s.removeSubActivity(snapStr(snap, "run_id"))
			s.upsertChip(env, "agent", callID, kind,
				status, snapInt(snap, "duration_ms"), "", agentSnapBody(snap), "")

			if rid := snapStr(snap, "run_id"); rid != "" {
				s.agentRunCall[rid] = callID
				if child := s.agentRunChild[rid]; child != "" {
					s.agentChild[callID] = child
				}
			}
			break
		}
		name := toolDisplayName(env.Payload)
		if isHiddenTool(stripModulePrefix(name)) {
			break
		}

		s.clearStreamingTool(payloadStr(env.Payload, "call_id"))

		resultArg, output := "", formatToolResult(env.Payload)
		if stripModulePrefix(name) == "run_parallel" {
			resultArg = parallelResultLabel(env.Payload)
			output = s.parallelGroupBody(env.Payload, payloadStr(env.Payload, "call_id"))
		}
		s.upsertToolChip(env, payloadStr(env.Payload, "call_id"), name,
			payloadStr(env.Payload, "status"), payloadInt(env.Payload, "duration_ms"),
			resultArg, output, toolDiffText(env.Payload))

	case "tool_progress":

		if parent := env.CorrelationID; parent != "" {
			if done, total := parallelProgressCounts(env.Payload); total > 0 {
				s.setParallelProgress(parent, fmt.Sprintf("%d/%d done", done, total))
			}
		}

	case "agent_spawn":

		if rid := payloadStr(env.Payload, "run_id"); rid != "" {
			s.ensureAgentMaps()
			k := payloadStr(env.Payload, "kind")
			if k != "" {
				s.agentRunKind[rid] = k
			}

			if pc := payloadStr(env.Payload, "parent_call_id"); pc != "" {
				s.agentRunCall[rid] = pc
			} else if cid := s.lastAgentCallByKind[k]; cid != "" {
				s.agentRunCall[rid] = cid
			}
			if child := payloadStr(env.Payload, "child_session_id"); child != "" {
				s.agentRunChild[rid] = child
			}

			s.addSubActivity(rid, k)
		}

	case "agent_result":

		rid := payloadStr(env.Payload, "run_id")
		s.removeSubActivity(rid)
		if cid := s.agentRunCall[rid]; cid != "" {
			detail := payloadStr(env.Payload, "result_summary")
			if detail == "" {
				detail = payloadStr(env.Payload, "error")
			}
			s.upsertChip(env, "agent", cid, payloadStr(env.Payload, "kind"),
				payloadStr(env.Payload, "status"), payloadInt(env.Payload, "duration_ms"), "", detail, "")
		}

	case "todo_added":
		s.applyTodoAdded(env)
	case "todo_updated":
		s.applyTodoUpdated(env)

	case "approval_request":

		if payloadStr(env.Payload, "kind") == "question" {
			if q := NewAskForm(s.theme, env.Payload); q != nil {
				s.askForm = q
				s.input.Blur()
				s.pendingApproval = "question: " + orDash(payloadStr(env.Payload, "reason"))
			}
		} else if p := NewApprovalPrompt(s.theme, env.Payload); p != nil {
			s.approval = p
			s.pendingApproval = "approval: " + orDash(payloadStr(env.Payload, "tool_name"))

			s.approvalCallID = payloadStr(env.Payload, "call_id")
			s.setChipStatus(s.approvalCallID, "awaiting")
		}

	case "approval_granted", "approval_denied":
		id := payloadStr(env.Payload, "id")
		if s.approval != nil && (id == "" || id == s.approval.ID()) {
			s.approval = nil
		}
		if s.askForm != nil && (id == "" || id == s.askForm.ID()) {
			s.askForm = nil
			s.input.Focus()
		}

		if s.approvalCallID != "" {
			if env.Type == "approval_granted" {
				s.setChipStatus(s.approvalCallID, "running")
			} else {
				s.setChipStatus(s.approvalCallID, "ended")
			}
			s.approvalCallID = ""
		}

		s.pendingApproval = ""

	case "error":
		msg := payloadStr(env.Payload, "error")
		if msg == "" {
			msg = payloadStr(env.Payload, "message")
		}
		if msg == "" {
			msg = payloadStr(env.Payload, "detail")
		}
		if msg == "" {
			msg = "error"
		}
		s.injectMessage("error", msg)
	}
}

func (s *ChatScreen) fail(context string, err error) {
	if err == nil {
		return
	}
	s.lastErr = err
	s.injectMessage("error", context+": "+friendlyError(err.Error()))
}

func (s *ChatScreen) injectMessage(role, content string) {
	if content == "" {
		return
	}
	existing := s.messagesSnapshot()
	existing = append(existing, client.Message{
		Role:       role,
		Content:    content,
		Seq:        maxMsgSeq(existing),
		TsUnixNano: time.Now().UnixNano(),
	})
	sort.SliceStable(existing, func(i, j int) bool { return existing[i].Seq < existing[j].Seq })
	s.messages.SetMessages(existing)
}

func (s *ChatScreen) injectCompaction(env client.Envelope, summary, gauge string) {
	existing := s.messagesSnapshot()
	seq := env.Seq
	if seq == 0 {
		seq = maxMsgSeq(existing)
	}
	existing = append(existing, client.Message{
		Role:       "compaction",
		Content:    summary,
		ToolArg:    gauge,
		Seq:        seq,
		TsUnixNano: parseEnvelopeTs(env.Ts).UnixNano(),
	})
	sort.SliceStable(existing, func(i, j int) bool { return existing[i].Seq < existing[j].Seq })
	s.messages.SetMessages(existing)
}

func maxMsgSeq(msgs []client.Message) uint64 {
	var mx uint64
	for i := range msgs {
		if msgs[i].Seq > mx {
			mx = msgs[i].Seq
		}
	}
	return mx
}

func friendlyError(reason string) string {
	if reason == "" {
		return "the assistant turn failed"
	}
	low := strings.ToLower(reason)
	switch {
	case strings.Contains(low, "401") && (strings.Contains(low, "provider") || strings.Contains(low, "gateway") || strings.Contains(low, "bifrost")):
		return "gateway rejected your token (401) — run `tide login` to renew"
	case strings.Contains(low, "context deadline exceeded"), strings.Contains(low, "timeout"):
		return "LLM call timed out — try again, or check the gateway"
	case strings.Contains(low, "connection refused"), strings.Contains(low, "no such host"):
		return "couldn't reach the LLM gateway — is it running ?"
	}
	return reason
}

func friendlyInterrupt(reason string) string {
	if reason == "" {
		return "turn interrupted"
	}
	return "interrupted : " + reason
}

func (s *ChatScreen) appendMessageFromEnvelope(env client.Envelope) {
	role := ""
	switch env.Type {
	case "user_message":
		role = "user"
	case "assistant_message":
		role = "assistant"
	case "system_message":
		role = "system"

		if isHiddenDirective(env.Payload) {
			return
		}
	}
	content := payloadStr(env.Payload, "content")
	if content == "" {
		return
	}
	msg := client.Message{
		Role:       role,
		Content:    content,
		Reasoning:  payloadStr(env.Payload, "reasoning"),
		Seq:        env.Seq,
		TsUnixNano: parseEnvelopeTs(env.Ts).UnixNano(),
	}

	existing := s.messagesSnapshot()
	replaced := false
	for i := range existing {
		if existing[i].Seq == msg.Seq && msg.Seq > 0 {
			existing[i] = msg
			replaced = true
			break
		}
	}
	if !replaced {
		existing = append(existing, msg)
	}
	sort.SliceStable(existing, func(i, j int) bool { return existing[i].Seq < existing[j].Seq })
	s.messages.SetMessages(existing)
}

func (s *ChatScreen) setChipStatus(callID, status string) {
	if callID == "" {
		return
	}
	msgs := s.messagesSnapshot()
	for i := range msgs {
		if (msgs[i].Role == "tool" || msgs[i].Role == "agent") && msgs[i].CallID == callID {
			if msgs[i].Status == status {
				return
			}
			msgs[i].Status = status
			s.messages.SetMessages(msgs)
			return
		}
	}
}

func (s *ChatScreen) upsertToolChip(env client.Envelope, callID, name, status string, durationMs int64, arg, output, diff string) {
	s.upsertChip(env, "tool", callID, name, status, durationMs, arg, output, diff)
}

func isTransientEnvelope(env client.Envelope) bool {
	switch env.Type {
	case "assistant_delta", "assistant_reasoning_delta", "context_tokens":
		return true
	case "tool_call":
		return payloadStr(env.Payload, "status") == "streaming"
	}
	return false
}

type streamingTool struct {
	name string
}

func (s *ChatScreen) setStreamingTool(callID, name string) {
	if callID == "" {
		return
	}
	if s.streamingTools == nil {
		s.streamingTools = map[string]*streamingTool{}
	}
	st := s.streamingTools[callID]
	if st == nil {
		st = &streamingTool{}
		s.streamingTools[callID] = st
		s.streamingToolIDs = append(s.streamingToolIDs, callID)
	}
	st.name = name
	s.refreshStreamingTools()
}

func (s *ChatScreen) clearStreamingTool(callID string) {
	if callID == "" || s.streamingTools[callID] == nil {
		return
	}
	delete(s.streamingTools, callID)
	for i, id := range s.streamingToolIDs {
		if id == callID {
			s.streamingToolIDs = append(s.streamingToolIDs[:i], s.streamingToolIDs[i+1:]...)
			break
		}
	}
	s.refreshStreamingTools()
}

func (s *ChatScreen) clearAllStreamingTools() {
	if len(s.streamingToolIDs) == 0 {
		return
	}
	s.streamingTools = map[string]*streamingTool{}
	s.streamingToolIDs = nil
	s.refreshStreamingTools()
}

func (s *ChatScreen) refreshStreamingTools() {
	if len(s.streamingToolIDs) == 0 {
		s.messages.SetStreamingTools("")
		return
	}

	var lines []string
	for _, id := range s.streamingToolIDs {
		st := s.streamingTools[id]
		if st == nil {
			continue
		}
		lines = append(lines, s.messages.StreamingToolLine(st.name, s.shimmerFrame))
	}
	if len(lines) == 0 {
		s.messages.SetStreamingTools("")
		return
	}
	s.messages.SetStreamingTools("\n" + strings.Join(lines, "\n"))
}

func (s *ChatScreen) ensureAgentMaps() {
	if s.seenSeq == nil {
		s.seenSeq = map[string]uint64{}
	}
	if s.agentCalls == nil {
		s.agentCalls = map[string]bool{}
	}
	if s.agentRunCall == nil {
		s.agentRunCall = map[string]string{}
	}
	if s.agentChild == nil {
		s.agentChild = map[string]string{}
	}
	if s.agentRunChild == nil {
		s.agentRunChild = map[string]string{}
	}
	if s.agentRunKind == nil {
		s.agentRunKind = map[string]string{}
	}
	if s.parallelArgs == nil {
		s.parallelArgs = map[string][]string{}
	}
	if s.agentToolCount == nil {
		s.agentToolCount = map[string]int{}
	}
	if s.lastAgentCallByKind == nil {
		s.lastAgentCallByKind = map[string]string{}
	}
}

func (s *ChatScreen) handleSubAgentActivity(env client.Envelope) {
	kind := s.agentRunKind[env.AgentRunID]
	if kind == "" {
		kind = "agent"
	}
	switch env.Type {
	case "tool_call":
		label := stripModulePrefix(toolDisplayName(env.Payload))
		if isHiddenTool(label) {
			return
		}

		if payloadStr(env.Payload, "status") == "streaming" {
			return
		}
		if arg := toolArgHint(env.Payload); arg != "" {
			label += " " + arg
		}
		s.subActivityTool(env.AgentRunID, kind, payloadStr(env.Payload, "call_id"), label)

		s.ensureAgentMaps()
		s.agentToolCount[env.AgentRunID]++
		if cid := s.agentRunCall[env.AgentRunID]; cid != "" {
			s.setAgentToolCount(cid, s.agentToolCount[env.AgentRunID])
		}
	case "tool_result":
		if isHiddenTool(stripModulePrefix(toolDisplayName(env.Payload))) {
			return
		}
		s.subActivityComplete(env.AgentRunID, payloadStr(env.Payload, "call_id"),
			stripModulePrefix(toolDisplayName(env.Payload)), timelineToolOK(env.Payload))
	}
}

func (s *ChatScreen) upsertChip(env client.Envelope, role, callID, name, status string, durationMs int64, arg, output, diff string) {
	if name == "" {
		name = callID
	}
	existing := s.messagesSnapshot()
	for i := range existing {
		if existing[i].Role == role && callID != "" && existing[i].CallID == callID {
			existing[i].Status = status
			existing[i].DurationMs = durationMs

			if arg != "" {
				existing[i].ToolArg = arg
			}
			if output != "" {
				existing[i].ToolOutput = output
			}
			if diff != "" {
				existing[i].ToolDiff = diff
			}
			s.messages.SetMessages(existing)
			return
		}
	}
	existing = append(existing, client.Message{
		Role:       role,
		Content:    name,
		CallID:     callID,
		Status:     status,
		Seq:        env.Seq,
		DurationMs: durationMs,
		ToolArg:    arg,
		ToolOutput: output,
		ToolDiff:   diff,
		TsUnixNano: parseEnvelopeTs(env.Ts).UnixNano(),
	})
	sort.SliceStable(existing, func(i, j int) bool { return existing[i].Seq < existing[j].Seq })
	s.messages.SetMessages(existing)
}

func (s *ChatScreen) setParallelProgress(callID, hint string) {
	if callID == "" {
		return
	}
	existing := s.messagesSnapshot()
	for i := range existing {
		if existing[i].Role == "tool" && existing[i].CallID == callID {
			existing[i].ToolArg = hint
			s.messages.SetMessages(existing)
			return
		}
	}
}

func parallelProgressCounts(p map[string]any) (done, total int) {
	m, _ := p["metadata"].(map[string]any)
	if m == nil {
		return 0, 0
	}
	toInt := func(v any) int {
		switch n := v.(type) {
		case float64:
			return int(n)
		case int:
			return n
		case int64:
			return int(n)
		}
		return 0
	}
	return toInt(m["completed"]), toInt(m["total"])
}

func (s *ChatScreen) setAgentToolCount(callID string, n int) {
	if callID == "" {
		return
	}
	existing := s.messagesSnapshot()
	for i := range existing {
		if existing[i].Role == "agent" && existing[i].CallID == callID {
			if existing[i].ToolCount == n {
				return
			}
			existing[i].ToolCount = n
			s.messages.SetMessages(existing)
			return
		}
	}
}

func (s *ChatScreen) applyTodoAdded(env client.Envelope) {
	id := payloadStr(env.Payload, "id")
	if id == "" {
		return
	}
	text := payloadStr(env.Payload, "text")
	status := payloadStr(env.Payload, "status")
	if status == "" {
		status = "pending"
	}
	for i := range s.todos {
		if s.todos[i].ID == id {
			if text != "" {
				s.todos[i].Text = text
			}
			s.todos[i].Status = status
			s.syncTodoBlock(env)
			return
		}
	}
	s.todos = append(s.todos, todoItem{ID: id, Text: text, Status: status})
	s.syncTodoBlock(env)
}

func (s *ChatScreen) applyTodoUpdated(env client.Envelope) {
	id := payloadStr(env.Payload, "id")
	if id == "" {
		return
	}
	status := payloadStr(env.Payload, "status")
	text := payloadStr(env.Payload, "text")
	for i := range s.todos {
		if s.todos[i].ID == id {
			if status != "" {
				s.todos[i].Status = status
			}
			if text != "" {
				s.todos[i].Text = text
			}
			s.syncTodoBlock(env)
			return
		}
	}
	if status == "" {
		status = "pending"
	}
	s.todos = append(s.todos, todoItem{ID: id, Text: text, Status: status})
	s.syncTodoBlock(env)
}

func (s *ChatScreen) syncTodoBlock(env client.Envelope) {
	if len(s.todos) == 0 {
		return
	}
	s.upsertChip(env, "todo", "__todos__", "Tasks", "", 0, "", renderTodoLines(s.todos, s.theme, s.messages.Width()-3), "")
}

func isAgentTool(p map[string]any) bool {
	return stripModulePrefix(toolDisplayName(p)) == "agent"
}

func agentSpawnArgs(p map[string]any) (kind, task string, ok bool) {
	if !isAgentTool(p) {
		return "", "", false
	}
	args := effectiveToolArgs(p)
	if args == nil {
		return "", "", false
	}
	if kind, _ = args["agent"].(string); kind == "" {
		kind, _ = args["specialist"].(string)
	}
	if kind == "" {
		return "", "", false
	}
	if task, _ = args["task"].(string); task == "" {
		task, _ = args["prompt"].(string)
	}
	return kind, task, true
}

func parseAgentSnapshot(p map[string]any) map[string]any {
	raw := strings.TrimSpace(payloadPartsText(p))
	if raw == "" {
		raw = strings.TrimSpace(payloadStr(p, "output"))
	}
	if raw == "" {
		return nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) != nil {
		return nil
	}
	return m
}

func snapStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

func snapInt(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	}
	return 0
}

func agentSnapBody(m map[string]any) string {
	if m == nil {
		return ""
	}
	var meta []string
	if n := snapInt(m, "tool_calls"); n > 0 {
		meta = append(meta, fmt.Sprintf("%d tools", n))
	}
	if in, out := snapInt(m, "tokens_in"), snapInt(m, "tokens_out"); in > 0 || out > 0 {
		meta = append(meta, fmt.Sprintf("%s↑ %s↓ tok", humanizeTokens(int(in)), humanizeTokens(int(out))))
	}
	var b strings.Builder
	if len(meta) > 0 {
		b.WriteString(strings.Join(meta, " · ") + "\n\n")
	}
	if e := snapStr(m, "error"); e != "" {
		b.WriteString(e)
	} else if c := snapStr(m, "content"); c != "" {
		b.WriteString(c)
	}
	return strings.TrimSpace(b.String())
}

func effectiveToolArgs(p map[string]any) map[string]any {
	args, _ := p["arguments"].(map[string]any)
	if args == nil {
		return nil
	}
	if stripModulePrefix(payloadStr(p, "name")) == "execute_tool" {
		if params, ok := args["params"].(map[string]any); ok {
			return params
		}
	}
	return args
}

func baseName(p string) string {
	p = strings.TrimRight(p, `/\`)
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

func cleanToolName(s string) string {
	return strings.ReplaceAll(s, "__", ".")
}

func extractParallelTasks(args map[string]any) []map[string]any {
	asArr := func(v any) []any {
		switch t := v.(type) {
		case []any:
			return t
		case string:
			if s := strings.TrimSpace(t); strings.HasPrefix(s, "[") {
				var a []any
				if json.Unmarshal([]byte(s), &a) == nil {
					return a
				}
			}
		}
		return nil
	}
	var arr []any
	for _, k := range []string{"tasks", "actions", "calls", "tools", "invocations", "steps", "items"} {
		if a := asArr(args[k]); len(a) > 0 {
			arr = a
			break
		}
	}
	if arr == nil {
		for _, v := range args {
			if a := asArr(v); len(a) > 0 {
				arr = a
				break
			}
		}
	}
	var out []map[string]any
	for _, e := range arr {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func parallelTaskName(task map[string]any) string {
	for _, k := range []string{"tool", "name", "action", "tool_name"} {
		if s, ok := task[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func parallelNames(args map[string]any) string {
	var names []string
	for _, t := range extractParallelTasks(args) {
		if n := parallelTaskName(t); n != "" {
			names = append(names, stripModulePrefix(cleanToolName(n)))
		}
	}
	return parallelLabel(names)
}

func parallelTaskArgs(args map[string]any) []string {
	tasks := extractParallelTasks(args)
	out := make([]string, len(tasks))
	for i, t := range tasks {
		action := stripModulePrefix(cleanToolName(parallelTaskName(t)))
		var ta map[string]any
		for _, k := range []string{"args", "params", "arguments", "input"} {
			if m, ok := t[k].(map[string]any); ok {
				ta = m
				break
			}
		}
		out[i] = argHintFor(action, ta)
	}
	return out
}

func parallelLabel(names []string) string {
	if len(names) == 0 {
		return ""
	}
	var order []string
	count := map[string]int{}
	for _, n := range names {
		if _, seen := count[n]; !seen {
			order = append(order, n)
		}
		count[n]++
	}
	const max = 4
	overflow := false
	if len(order) > max {
		order = order[:max]
		overflow = true
	}
	parts := make([]string, 0, len(order))
	for _, n := range order {
		if count[n] > 1 {
			parts = append(parts, fmt.Sprintf("%s *%d", n, count[n]))
		} else {
			parts = append(parts, n)
		}
	}
	out := strings.Join(parts, " · ")
	if overflow {
		out += " · …"
	}
	return out
}

func (s *ChatScreen) parallelGroupBody(p map[string]any, callID string) string {
	raw := payloadPartsText(p)
	if raw == "" {
		raw = payloadStr(p, "output")
	}
	var m map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(raw)), &m) != nil {
		return formatToolResult(p)
	}
	arr, ok := m["results"].([]any)
	if !ok {
		return formatToolResult(p)
	}
	storedArgs := s.parallelArgs[callID]
	var lines []string
	for i, e := range arr {
		r, _ := e.(map[string]any)
		if r == nil {
			continue
		}
		action := stripModulePrefix(cleanToolName(mapStr(r, "name")))
		glyph := "·"
		switch mapStr(r, "status") {
		case "completed", "done", "ok", "success":
			glyph = "✓"
		case "errored", "error", "failed", "cancelled":
			glyph = "✗"
		}
		line := glyph + " " + action
		if i < len(storedArgs) && storedArgs[i] != "" {
			line += " " + storedArgs[i]
		}
		if errMsg := mapStr(r, "error"); errMsg != "" {
			line += " — " + oneLine(errMsg, 50)
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return formatToolResult(p)
	}
	return strings.Join(lines, "\n")
}

func parallelResultLabel(p map[string]any) string {
	raw := payloadPartsText(p)
	if raw == "" {
		raw = payloadStr(p, "output")
	}
	var m map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(raw)), &m) != nil {
		return ""
	}
	arr, ok := m["results"].([]any)
	if !ok {
		return ""
	}
	var names []string
	for _, e := range arr {
		if r, ok := e.(map[string]any); ok {
			names = append(names, stripModulePrefix(cleanToolName(mapStr(r, "name"))))
		}
	}
	return parallelLabel(names)
}

func toolArgHint(p map[string]any) string {
	return argHintFor(stripModulePrefix(toolDisplayName(p)), effectiveToolArgs(p))
}

func argHintFor(action string, args map[string]any) string {
	if args == nil {
		return ""
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	var h string
	switch action {
	case "read", "write", "edit", "multi_edit":

		h = baseName(pick("path", "file_path"))
	case "ls", "glob":
		h = pick("path", "pattern", "file_path")
	case "grep", "search":
		h = pick("pattern", "query")
	case "run", "bash", "exec", "shell":
		h = pick("command", "cmd")
	case "background_run":

		if t := pick("tool", "agent", "kind", "name"); t != "" {
			h = cleanToolName(t)
		} else if id := pick("task_id", "id"); id != "" {
			if i := strings.IndexByte(id, '-'); i > 0 {
				h = id[:i]
			} else {
				h = shortID(id)
			}
		}
	case "run_parallel":

		h = parallelNames(args)
	default:
		for _, v := range args {
			if sv, ok := v.(string); ok && sv != "" {
				h = sv
				break
			}
		}
	}
	return oneLine(h, 56)
}

func toolDiffText(p map[string]any) string {
	return payloadStr(p, "unified_diff")
}

func oneLine(s string, max int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "\t", " "))
	for strings.Contains(s, "  ") {
		s = strings.ReplaceAll(s, "  ", " ")
	}
	r := []rune(s)
	if len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return s
}

func toolDisplayName(p map[string]any) string {
	name := payloadStr(p, "name")
	if stripModulePrefix(name) == "execute_tool" {
		if args, ok := p["arguments"].(map[string]any); ok {
			if target, _ := args["name"].(string); target != "" {
				return target
			}
		}
	}
	return name
}

func payloadInt(p map[string]any, key string) int64 {
	if p == nil {
		return 0
	}
	switch v := p[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	}
	return 0
}

func (s *ChatScreen) Model() string { return s.model }

func (s *ChatScreen) messagesSnapshot() []client.Message {

	return append([]client.Message(nil), s.messages.messages...)
}

func isHiddenTool(action string) bool {
	switch action {
	case "task_create", "task_update", "set_goal", "remember":
		return true
	}
	return false
}

func timelineToolOK(p map[string]any) bool {
	if payloadStr(p, "error") != "" {
		return false
	}
	switch st := payloadStr(p, "status"); st {
	case "errored", "error", "failed", "cancelled":
		return false
	}
	return true
}

func (s *ChatScreen) subAgentViews() []SubAgentView {
	if len(s.subActivity) == 0 {
		return nil
	}
	out := make([]SubAgentView, len(s.subActivity))
	for i, sa := range s.subActivity {
		out[i] = SubAgentView{Kind: sa.kind, Finished: sa.finished, Running: sa.running, Settling: sa.settling, Hidden: sa.hidden}
	}
	return out
}

func (s *ChatScreen) addSubActivity(runID, kind string) {
	if runID == "" {
		return
	}
	for _, sa := range s.subActivity {
		if sa.runID == runID {
			if kind != "" {
				sa.kind = kind
			}
			return
		}
	}
	s.subActivity = append(s.subActivity, &subAgentActivity{runID: runID, kind: kind})
}

func (s *ChatScreen) removeSubActivity(runID string) {
	if runID == "" {
		return
	}
	out := s.subActivity[:0]
	for _, sa := range s.subActivity {
		if sa.runID != runID {
			out = append(out, sa)
		}
	}
	s.subActivity = out
}

func (sa *subAgentActivity) addTool(callID, text string) {
	for i := range sa.running {
		if sa.running[i].CallID == callID && callID != "" {
			sa.running[i].Label = text
			return
		}
	}
	sa.running = append(sa.running, TimelineEntry{Label: text, CallID: callID})
}

func (sa *subAgentActivity) completeTool(callID, fallback string, ok bool) {
	label := fallback
	for i := range sa.running {
		if sa.running[i].CallID == callID {
			label = sa.running[i].Label
			sa.running = append(sa.running[:i], sa.running[i+1:]...)
			break
		}
	}
	glyph := "✓"
	if !ok {
		glyph = "✗"
	}
	sa.finished = append(sa.finished, TimelineEntry{Label: glyph + " " + label, CallID: callID, Type: "tool_result"})
	n := len(sa.finished)
	sa.finished = trimFinished(sa.finished)
	sa.hidden += n - len(sa.finished)

	sa.settling = append(sa.settling, TimelineEntry{Label: label, CallID: callID, ok: ok, settle: activitySettleTicks})
}

func (sa *subAgentActivity) finalize() {

	sa.running = nil
	sa.settling = nil
}

func (s *ChatScreen) advanceActivity() {
	step := func(sa *subAgentActivity) {
		for i := range sa.running {
			sa.running[i].age++
		}
		if len(sa.settling) == 0 {
			return
		}
		kept := sa.settling[:0]
		for _, e := range sa.settling {
			if e.settle--; e.settle > 0 {
				kept = append(kept, e)
			}
		}
		sa.settling = kept
	}
	for _, sa := range s.subActivity {
		step(sa)
	}
}

func (s *ChatScreen) finalizeActivity() {
	for _, sa := range s.subActivity {
		sa.finalize()
	}
	s.pendingApproval = ""
}

func (s *ChatScreen) subActivityTool(runID, kind, callID, text string) {
	var sa *subAgentActivity
	for _, g := range s.subActivity {
		if g.runID == runID {
			sa = g
			break
		}
	}
	if sa == nil {
		s.addSubActivity(runID, kind)
		sa = s.subActivity[len(s.subActivity)-1]
	}
	sa.addTool(callID, text)
}

func trimFinished(rows []TimelineEntry) []TimelineEntry {
	if len(rows) <= subActivityFinishedMax {
		return rows
	}
	return rows[len(rows)-subActivityFinishedMax:]
}

func (s *ChatScreen) subActivityComplete(runID, callID, fallback string, ok bool) {
	for _, sa := range s.subActivity {
		if sa.runID == runID {
			sa.completeTool(callID, fallback, ok)
			return
		}
	}
}

func isHiddenDirective(p map[string]any) bool {
	extra, ok := p["extra"].(map[string]any)
	if !ok {
		return false
	}
	switch extra["source"] {
	case "behavior_enforcement", "behavior_classifier", "mode_switch":

		return true
	}
	return false
}

func payloadStr(p map[string]any, key string) string {
	if p == nil {
		return ""
	}
	if v, ok := p[key].(string); ok {
		return v
	}
	return ""
}

func payloadPartsText(p map[string]any) string {
	if p == nil {
		return ""
	}
	parts, ok := p["parts"].([]any)
	if !ok {
		return ""
	}
	var b strings.Builder
	for _, it := range parts {
		if m, ok := it.(map[string]any); ok {
			if t, ok := m["text"].(string); ok {
				b.WriteString(t)
			}
		}
	}
	return b.String()
}

func parseEnvelopeTs(s string) time.Time {
	if s == "" {
		return time.Now()
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	return time.Now()
}

func relTime(iso string) string {
	if iso == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339Nano, iso)
	if err != nil {
		if t, err = time.Parse(time.RFC3339, iso); err != nil {
			return ""
		}
	}
	d := time.Since(t)
	switch {
	case d < 0:
		return "just now"
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	default:
		return t.Format("Jan 2")
	}
}

type pickerItemsMsg struct {
	kind      string
	title     string
	items     []PickerItem
	deletable bool
	err       error
}

type sessionDeletedMsg struct {
	sid        string
	wasCurrent bool
	err        error
}

type switchSessionMsg struct {
	sessionID string
	workdir   string
	err       error
}

type quitMsg struct{}

func (s *ChatScreen) dispatchCommand(line string) tea.Cmd {
	parts := strings.Fields(strings.TrimPrefix(line, "/"))
	if len(parts) == 0 {
		return nil
	}
	cmd := strings.ToLower(parts[0])
	switch cmd {
	case "sessions":
		return s.openSessionsPicker()
	case "apps":
		return s.openAppsPicker()
	case "new":
		return s.newSession()
	case "theme":

		if len(parts) > 1 {
			s.applyTheme(parts[1])
			return s.ensureTick()
		}
		return s.loadThemePicker()
	case "help", "?":
		return s.showHelp()
	case "quit", "exit", "q":
		return func() tea.Msg { return quitMsg{} }
	default:
		s.appendInlineSystem(fmt.Sprintf("unknown command: /%s — try /help", cmd))
		return nil
	}
}

func (s *ChatScreen) loadSessionsPicker() tea.Cmd {
	c := s.client
	appID := s.appID
	current := s.sessionID
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp, err := c.ListSessions(ctx, appID, 200, 0)
		if err != nil {
			return pickerItemsMsg{err: fmt.Errorf("list sessions: %w", err)}
		}
		items := make([]PickerItem, 0, len(resp.Sessions))
		for _, sess := range resp.Sessions {

			name := sess.Preview
			if name == "" {
				name = sess.Title
			}
			if name == "" || name == "TUI chat" {
				name = "(untitled)"
			}
			label := name + "  " + shortID(sess.SessionID)
			if sess.SessionID == current {
				label = "● " + label
			}

			hint := fmt.Sprintf("%d events", sess.EventCount)
			if rel := relTime(sess.UpdatedAt); rel != "" {
				hint = rel + " · " + hint
			}
			items = append(items, PickerItem{
				ID:    sess.SessionID,
				Label: label,
				Hint:  hint,
			})
		}
		return pickerItemsMsg{kind: "sessions", title: "sessions · " + appID, items: items, deletable: true}
	}
}

func (s *ChatScreen) loadAppsPicker() tea.Cmd {
	c := s.client
	currentApp := s.appID
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		apps, err := c.ListApps(ctx, false)
		if err != nil {
			return pickerItemsMsg{err: fmt.Errorf("list apps: %w", err)}
		}
		items := make([]PickerItem, 0, len(apps))
		for _, a := range apps {
			label := a.Name
			if a.AppID == currentApp {
				label = "● " + label
			}
			items = append(items, PickerItem{
				ID:    a.AppID,
				Label: label,
				Hint:  a.AppID + " · " + a.Version,
			})
		}
		return pickerItemsMsg{kind: "apps", title: "installed apps", items: items}
	}
}

func (s *ChatScreen) abortTurn() tea.Cmd {
	if !s.pendingTurn {
		return nil
	}
	c := s.client
	appID := s.appID
	sid := s.sessionID
	s.addToast(toastInfo, "interrupting…")
	return tea.Batch(
		func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return abortResultMsg{err: c.AbortTurn(ctx, appID, sid)}
		},
		s.ensureTick(),
	)
}

func (s *ChatScreen) copyMessage() tea.Cmd {
	if content, ok := s.messages.SelectedContent(); ok {
		s.addToast(toastSuccess, "copied message to clipboard")
		return tea.Batch(tea.SetClipboard(content), s.ensureTick())
	}
	return s.copyLastAssistant()
}

func (s *ChatScreen) copyLastAssistant() tea.Cmd {
	msgs := s.messages.messages
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" && msgs[i].Content != "" {
			s.addToast(toastSuccess, "copied reply to clipboard")
			return tea.Batch(tea.SetClipboard(msgs[i].Content), s.ensureTick())
		}
	}
	s.addToast(toastWarning, "no assistant reply to copy")
	return s.ensureTick()
}

func (s *ChatScreen) OpenCommandPalette() tea.Cmd {
	if s.approval != nil || s.picker != nil {
		return nil
	}
	s.complActive = false
	s.complCursor = 0
	cmds := allSlashCommands
	return func() tea.Msg {
		items := make([]PickerItem, 0, len(cmds))
		for _, c := range cmds {
			items = append(items, PickerItem{ID: c.Name, Label: "/" + c.Name, Hint: c.Desc})
		}
		return pickerItemsMsg{kind: "commands", title: "commands", items: items}
	}
}

func (s *ChatScreen) OpenPicker(kind string) tea.Cmd {
	if s.approval != nil || s.picker != nil {
		return nil
	}
	switch kind {
	case "sessions":
		return s.openSessionsPicker()
	case "apps":
		return s.openAppsPicker()
	}
	return nil
}

func (s *ChatScreen) openSessionsPicker() tea.Cmd {
	s.picker = NewLoadingPicker(s.theme, "sessions · "+s.appID)
	s.pickerKind = "sessions"
	return tea.Batch(s.loadSessionsPicker(), s.ensureTick())
}

func (s *ChatScreen) openAppsPicker() tea.Cmd {
	s.picker = NewLoadingPicker(s.theme, "apps")
	s.pickerKind = "apps"
	return tea.Batch(s.loadAppsPicker(), s.ensureTick())
}

func (s *ChatScreen) loadThemePicker() tea.Cmd {
	current := s.theme.Name
	names := theme.Names()
	return func() tea.Msg {
		items := make([]PickerItem, 0, len(names))
		for _, n := range names {
			label := n
			if n == current {
				label = "● " + n
			}
			items = append(items, PickerItem{ID: n, Label: label, Hint: "theme"})
		}
		return pickerItemsMsg{kind: "themes", title: "themes", items: items}
	}
}

func (s *ChatScreen) applyTheme(name string) {
	if !s.theme.Apply(name) {
		s.addToast(toastWarning, "unknown theme: "+name)
		return
	}
	s.messages.Rebuild()
	theme.SavePreferred(name)
	s.addToast(toastSuccess, "theme → "+name)
}

func (s *ChatScreen) drillIntoChild(child string) tea.Cmd {
	s.drillParent = s.sessionID
	s.messages.ClearSelection()
	s.addToast(toastInfo, "viewing sub-agent — esc to go back")
	return tea.Batch(s.applySessionSwitch(child), s.ensureTick())
}

func (s *ChatScreen) popDrill() tea.Cmd {
	parent := s.drillParent
	s.drillParent = ""
	s.addToast(toastInfo, "back to main session")
	return tea.Batch(s.applySessionSwitch(parent), s.ensureTick())
}

func (s *ChatScreen) deleteSession(sid string) tea.Cmd {
	c := s.client
	appID := s.appID
	wasCurrent := sid == s.sessionID
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.DeleteSession(ctx, appID, sid); err != nil {
			return sessionDeletedMsg{err: err}
		}
		return sessionDeletedMsg{sid: sid, wasCurrent: wasCurrent}
	}
}

func (s *ChatScreen) newSession() tea.Cmd {
	c := s.client
	appID := s.appID
	reqWD := s.reqWorkdir
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp, err := c.CreateSession(ctx, appID, client.CreateSessionRequest{Workdir: reqWD})
		if err != nil {
			return switchSessionMsg{err: err}
		}
		wd := resp.Workdir
		if wd == "" {
			wd = resp.Workspace
		}
		return switchSessionMsg{sessionID: resp.SessionID, workdir: wd}
	}
}

func (s *ChatScreen) showHelp() tea.Cmd {
	s.help = true
	return nil
}

func (s *ChatScreen) resolveApproval(action string) tea.Cmd {
	if s.approval == nil {
		return nil
	}
	c := s.client
	appID := s.appID
	sessionID := s.sessionID
	approvalID := s.approval.ID()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return approvalResolvedMsg{err: c.ResolveApproval(ctx, appID, sessionID, approvalID, action, "")}
	}
}

func (s *ChatScreen) resolveAsk(action, answer string) tea.Cmd {
	if s.askForm == nil {
		return nil
	}
	c := s.client
	appID := s.appID
	sessionID := s.sessionID
	approvalID := s.askForm.ID()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return approvalResolvedMsg{err: c.ResolveApproval(ctx, appID, sessionID, approvalID, action, answer)}
	}
}

func (s *ChatScreen) appendInlineSystem(text string) {
	s.injectMessage("system", text)
}

func (s *ChatScreen) handlePickerSelection(kind, selectedID string) tea.Cmd {
	switch kind {
	case "sessions":
		if selectedID == s.sessionID {
			return nil
		}
		return func() tea.Msg { return switchSessionMsg{sessionID: selectedID} }
	case "apps":

		if selectedID == s.appID {
			return nil
		}
		return s.switchApp(selectedID)
	case "themes":
		s.applyTheme(selectedID)
		return s.ensureTick()
	case "commands":

		return s.dispatchCommand("/" + selectedID)
	}
	return nil
}

func (s *ChatScreen) switchApp(appID string) tea.Cmd {

	s.appID = appID
	s.model = ""

	s.modes = nil
	s.modeIdx = 0
	s.input.SetMode("")
	c := s.client
	return tea.Batch(
		func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			app, err := c.GetApp(ctx, appID)
			if err != nil {
				return switchSessionMsg{err: fmt.Errorf("get app %s: %w", appID, err)}
			}
			s.appName = app.Name
			return s.newSession()()
		},
		s.FetchModel(),
		s.FetchModes(),
		s.FetchAppInfo(),
	)
}

func (s *ChatScreen) applySessionSwitch(newSessionID string) tea.Cmd {
	if s.rt != nil {
		_ = s.rt.Close()
		s.rt = nil
	}
	if s.connStop != nil {
		close(s.connStop)
		s.connStop = nil
	}
	s.sessionID = newSessionID
	s.pendingTurn = false
	s.currentPhase = ""
	s.subActivity = nil

	s.agentCalls = nil
	s.agentRunCall = nil
	s.agentChild = nil
	s.agentRunChild = nil
	s.agentRunKind = nil
	s.agentToolCount = nil
	s.lastAgentCallByKind = nil
	s.parallelArgs = nil
	s.seenSeq = nil
	s.todos = nil
	s.pendingApproval = ""
	s.sendQueue = nil
	if s.askForm != nil || s.approval != nil {
		s.askForm = nil
		s.approval = nil
		s.input.Focus()
	}
	s.messages.SetMessages(nil)
	s.loadingSession = true

	return tea.Batch(s.connectRealtime(), s.scheduleSessionLoadTimeout(), s.ensureTick())
}

func (s *ChatScreen) SessionID() string { return s.sessionID }

func (s *ChatScreen) AppName() string { return s.appName }

func (s *ChatScreen) PendingTurn() bool { return s.pendingTurn }

func (s *ChatScreen) refreshCompletion() {
	val := s.input.Value()
	if !strings.HasPrefix(val, "/") {
		s.complActive = false
		s.complCursor = 0
		return
	}

	rest := strings.TrimPrefix(val, "/")
	if strings.Contains(rest, " ") || strings.Contains(rest, "\n") {
		s.complActive = false
		s.complCursor = 0
		return
	}
	prefix := strings.ToLower(rest)
	s.complFiltered = s.complFiltered[:0]
	for _, c := range allSlashCommands {
		if strings.HasPrefix(strings.ToLower(c.Name), prefix) {
			s.complFiltered = append(s.complFiltered, c)
		}
	}
	if len(s.complFiltered) == 0 {
		s.complActive = false
		s.complCursor = 0
		return
	}
	if s.complCursor >= len(s.complFiltered) {
		s.complCursor = 0
	}
	s.complActive = true
}

func (s *ChatScreen) replaceInputWith(text string) {
	s.input.ta.Reset()
	s.input.ta.InsertString(text)
}

func (s *ChatScreen) renderCompletionPopup(width int) string {
	if !s.complActive || len(s.complFiltered) == 0 {
		return ""
	}
	rowStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(s.theme.Text))
	selStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color(s.theme.Background)).
		Background(lipgloss.Color(s.theme.Primary)).
		Bold(true)
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color(s.theme.TextMuted))

	var rows []string
	for i, c := range s.complFiltered {
		name := "/" + c.Name
		desc := muted.Render("— " + c.Desc)

		raw := " " + name + "  " + desc + " "

		visible := lipgloss.Width(raw)
		if visible < width-2 {
			raw += strings.Repeat(" ", (width-2)-visible)
		}
		if i == s.complCursor {
			rows = append(rows, selStyle.Render(" "+name+"  "+desc+strings.Repeat(" ", max(0, (width-2)-lipgloss.Width(" "+name+"  "+desc)))+" "))
		} else {
			rows = append(rows, rowStyle.Render(raw))
		}
	}
	hint := muted.Render(" ↑↓ navigate · tab complete · enter run · esc cancel ")

	rows = append(rows, hint)
	body := lipgloss.JoinVertical(lipgloss.Left, rows...)
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(s.theme.BorderActive)).
		Width(width - 2).
		Render(body)
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (s *ChatScreen) ConnState() client.ConnState {
	if s.rt != nil {
		return s.rt.State()
	}
	return s.connState
}
