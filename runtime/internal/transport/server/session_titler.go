package server

import (
	"context"
	"fmt"
	coremw "github.com/tidert/tidert/runtime/internal/application/core/middleware"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

const (
	sessionTitleRunes     = 70
	sessionTitleExcerpt   = 1500
	sessionTitleActions   = 12
	sessionTitleNeighbors = 10
	sessionTitleAttempts  = 2
	sessionTitleParallel  = 2
	sessionTitleTimeout   = 45 * time.Second
	sessionTitleRole      = "session_title"
	sessionTitleSystem    = `You write the one permanent title of a conversation, like the label a colleague writes on a folder so anyone finds it again months later. It is written once and never changes, so name what the conversation is about and what was done, with the concrete thing it concerns (a client, a project, a file, a place, an amount, a date) when there is one.
Rules: 3 to 8 words. Write in the language the user writes in. Do not repeat the name of the place the conversation lives in. Make it clearly different from the other titles you are shown. No quotes, no emoji, no trailing punctuation, no "Conversation about". Reply with the title only.`
)

var (
	sessionTitling       sync.Map
	sessionTitleFailures sync.Map
	sessionTitleSlots    = make(chan struct{}, sessionTitleParallel)
)

var titleArgKeys = []string{"path", "file_path", "filename", "file", "to", "title", "name", "url", "query"}

type sessionTitleInput struct {
	appID, userID, firstUser, firstReply string
	actions                              []string
}

var sessionTitlesOff = sync.OnceValue(func() bool { return titlesOff(os.Getenv("TIDE_SESSION_TITLES")) })

func titlesOff(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "off", "false", "0", "no":
		return true
	}
	return false
}

func (d *Daemon) titleSessionAfterTurn(sessionID, userJWT string) {
	if d.sessionStore == nil || sessionID == "" || sessionTitlesOff() {
		return
	}
	in, ok := d.sessionTitleInput(sessionID)
	if !ok {
		return
	}
	if _, busy := sessionTitling.LoadOrStore(sessionID, struct{}{}); busy {
		return
	}
	select {
	case sessionTitleSlots <- struct{}{}:
	default:
		sessionTitling.Delete(sessionID)
		return
	}
	safego.Go("daemon.sessionTitle", func() {
		defer func() { <-sessionTitleSlots }()
		defer sessionTitling.Delete(sessionID)
		ctx, cancel := context.WithTimeout(llm.WithUserJWT(context.Background(), userJWT), sessionTitleTimeout)
		defer cancel()
		if !d.appTitlesSessions(ctx, in.appID) {
			return
		}
		entries := d.appTurnMiddleware(ctx, in.appID)
		screened, blocked := coremw.ScreenUserText(entries, in.firstUser)
		if blocked {
			sessionTitleFailures.Delete(sessionID)
			return
		}
		in.firstUser = screened
		in.firstReply = coremw.ScreenAnswerText(entries, in.firstReply)
		title := d.generateSessionTitle(ctx, sessionID, in)
		if title == "" {
			n, _ := sessionTitleFailures.LoadOrStore(sessionID, new(int))
			failures := n.(*int)
			*failures++
			if *failures < sessionTitleAttempts {
				return
			}
			title = fallbackSessionTitle(in.firstUser)
		}
		sessionTitleFailures.Delete(sessionID)
		d.applySessionTitle(ctx, sessionID, in, title)
	})
}

func (d *Daemon) appTitlesSessions(ctx context.Context, appID string) bool {
	if d.appMgr == nil || appID == "" {
		return true
	}
	def, err := d.appMgr.GetManifest(ctx, appID)
	if err != nil || def == nil || def.Runtime == nil || def.Runtime.SessionTitles == nil {
		return true
	}
	return *def.Runtime.SessionTitles
}

func (d *Daemon) appTurnMiddleware(ctx context.Context, appID string) []schema.MiddlewareEntry {
	if d.appMgr == nil || appID == "" {
		return nil
	}
	def, err := d.appMgr.GetManifest(ctx, appID)
	if err != nil || def == nil || def.Runtime == nil {
		return nil
	}
	return def.Runtime.Middleware
}

func (d *Daemon) sessionTitleInput(sessionID string) (sessionTitleInput, bool) {
	st, err := d.sessionStore.State(sessionID)
	if err != nil || st == nil {
		return sessionTitleInput{}, false
	}
	st.RLock()
	defer st.RUnlock()
	if strings.TrimSpace(st.Title) != "" {
		return sessionTitleInput{}, false
	}
	in := sessionTitleInput{appID: st.AppID, userID: st.UserID}
	for _, m := range st.Messages {
		switch {
		case m.Role == "user" && in.firstUser == "" && strings.TrimSpace(m.Content) != "":
			in.firstUser = m.Content
		case m.Role == "assistant" && in.firstUser != "" && in.firstReply == "" && strings.TrimSpace(m.Content) != "":
			in.firstReply = m.Content
		}
	}
	in.actions = titleActions(st.ToolCalls)
	return in, in.firstUser != ""
}

func titleActions(calls map[string]*sessionstore.ToolCallState) []string {
	ordered := make([]*sessionstore.ToolCallState, 0, len(calls))
	for _, c := range calls {
		if c != nil && c.Name != "" && c.Error == "" {
			ordered = append(ordered, c)
		}
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].StartedSeq < ordered[j].StartedSeq })
	out := make([]string, 0, sessionTitleActions)
	for _, c := range ordered {
		if len(out) == sessionTitleActions {
			break
		}
		line := c.Name
		for _, k := range titleArgKeys {
			if v, ok := c.Arguments[k].(string); ok && strings.TrimSpace(v) != "" {
				line += " " + k + "=" + excerpt(v, 80)
				break
			}
		}
		out = append(out, line)
	}
	return out
}

func (d *Daemon) titlePlace(ctx context.Context, appID string) string {
	if d.appMgr == nil {
		return ""
	}
	app, err := d.appMgr.GetApp(ctx, appID)
	if err != nil || app == nil {
		return ""
	}
	return strings.TrimSpace(app.Name)
}

type shelvedTitle struct {
	session string
	title   string
	updated int64
}

type titleShelf struct {
	mu    sync.Mutex
	byKey map[string][]shelvedTitle
	order []string
}

const titleShelfKeys = 4096

var recentTitles = &titleShelf{byKey: map[string][]shelvedTitle{}}

func titleShelfKey(root, appID, userID string) string {
	return root + "\x00" + appID + "\x00" + userID
}

func (s *titleShelf) get(key string) ([]shelvedTitle, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, ok := s.byKey[key]
	return list, ok
}

func (s *titleShelf) put(key string, list []shelvedTitle) {
	sort.Slice(list, func(i, j int) bool { return list[i].updated > list[j].updated })
	if len(list) > sessionTitleNeighbors+1 {
		list = list[:sessionTitleNeighbors+1]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, known := s.byKey[key]; !known {
		s.order = append(s.order, key)
		if len(s.order) > titleShelfKeys {
			delete(s.byKey, s.order[0])
			s.order = s.order[1:]
		}
	}
	s.byKey[key] = list
}

func (s *titleShelf) add(key string, t shelvedTitle) {
	s.mu.Lock()
	list, known := s.byKey[key]
	s.mu.Unlock()
	if !known {
		return
	}
	next := []shelvedTitle{t}
	for _, old := range list {
		if old.session != t.session {
			next = append(next, old)
		}
	}
	s.put(key, next)
}

func (d *Daemon) neighborTitles(appID, userID, sessionID string) []string {
	if d.sessionPaths.Root == "" {
		return nil
	}
	key := titleShelfKey(d.sessionPaths.Root, appID, userID)
	list, ok := recentTitles.get(key)
	if !ok {
		list = d.readNeighborTitles(appID, userID)
		recentTitles.put(key, list)
	}
	out := make([]string, 0, sessionTitleNeighbors)
	for _, t := range list {
		if len(out) == sessionTitleNeighbors {
			break
		}
		if t.session != sessionID {
			out = append(out, t.title)
		}
	}
	return out
}

func (d *Daemon) readNeighborTitles(appID, userID string) []shelvedTitle {
	var recent []shelvedTitle
	for _, path := range sessionstore.MetaIndexOf(d.sessionPaths.Root).Files(userID) {
		m, err := readSessionMeta(path)
		if err != nil || m == nil || m.AppID != appID || strings.TrimSpace(m.Title) == "" ||
			(userID != "" && m.UserID != "" && m.UserID != userID) {
			continue
		}
		if _, _, isSub := sessionstore.SubAgentSession(m.SessionID); isSub {
			continue
		}
		recent = append(recent, shelvedTitle{m.SessionID, m.Title, m.UpdatedAtNano})
	}
	return recent
}

var readSessionMeta = sessionstore.ReadMeta

func (d *Daemon) rememberSessionTitle(appID, userID, sessionID, title string) {
	if d.sessionPaths.Root == "" || strings.TrimSpace(title) == "" {
		return
	}
	if _, _, isSub := sessionstore.SubAgentSession(sessionID); isSub {
		return
	}
	recentTitles.add(titleShelfKey(d.sessionPaths.Root, appID, userID), shelvedTitle{sessionID, title, time.Now().UnixNano()})
}

func sessionTitlePrompt(in sessionTitleInput, place string, neighbors []string) string {
	var b strings.Builder
	if place != "" {
		fmt.Fprintf(&b, "Place: %s\n\n", place)
	}
	fmt.Fprintf(&b, "User: %s\n", excerpt(in.firstUser, sessionTitleExcerpt))
	if in.firstReply != "" {
		fmt.Fprintf(&b, "\nAssistant: %s\n", excerpt(stripInlineReasoning(in.firstReply), sessionTitleExcerpt))
	}
	if len(in.actions) > 0 {
		b.WriteString("\nWhat the assistant did:\n")
		for _, a := range in.actions {
			b.WriteString("- " + a + "\n")
		}
	}
	if len(neighbors) > 0 {
		b.WriteString("\nOther titles in the same place (yours must be clearly different):\n")
		for _, t := range neighbors {
			b.WriteString("- " + t + "\n")
		}
	}
	return b.String()
}

func (d *Daemon) titleBrains(conversation schema.Brain, byok bool) []schema.Brain {
	var out []schema.Brain
	if !byok && d.cfg != nil && d.cfg.Runtime.TitleProvider != "" && d.cfg.Runtime.TitleModel != "" {
		out = append(out, schema.Brain{Provider: d.cfg.Runtime.TitleProvider, Model: d.cfg.Runtime.TitleModel})
	}
	if conversation.Provider != "" && conversation.Model != "" {
		out = append(out, conversation)
	}
	return out
}

func (d *Daemon) generateSessionTitle(ctx context.Context, sessionID string, in sessionTitleInput) string {
	if d.compactor == nil || d.compactor.llm == nil {
		return ""
	}
	_, conversation, agentID, byok := d.compactor.resolveContextConfig(ctx, in.appID, sessionID)
	brains := d.titleBrains(conversation, byok)
	if len(brains) == 0 {
		return ""
	}
	prompt := sessionTitlePrompt(in, d.titlePlace(ctx, in.appID), d.neighborTitles(in.appID, in.userID, sessionID))
	for _, brain := range brains {
		if title := d.askSessionTitle(ctx, sessionID, agentID, in, brain, byok, prompt); title != "" {
			return title
		}
	}
	return ""
}

func (d *Daemon) askSessionTitle(ctx context.Context, sessionID, agentID string, in sessionTitleInput, brain schema.Brain, byok bool, prompt string) string {
	var apiKey, baseURL string
	if byok {
		apiKey, baseURL = embeddedBrainAuth(brain, d.compactor.appSecrets, in.appID, in.userID)
		if d.compactor.credResolver != nil && in.userID != "" {
			if uk, ub, ok := d.compactor.credResolver.Lookup(ctx, in.userID, brain.Provider); ok {
				apiKey = uk
				if ub != "" {
					baseURL = ub
				}
			}
		}
	}
	budget := summaryMinBudget
	resp, err := d.compactor.llm.Chat(ctx, &llm.ChatRequest{
		BYOK:          byok,
		Provider:      brain.Provider,
		Model:         brain.Model,
		APIKey:        apiKey,
		BaseURL:       baseURL,
		UserJWT:       llm.UserJWTFromContext(ctx),
		MaxTokens:     &budget,
		Messages:      []llm.ChatMessage{{Role: "system", Content: sessionTitleSystem}, {Role: "user", Content: prompt}},
		AppID:         in.appID,
		SessionID:     sessionID,
		UserID:        in.userID,
		AgentID:       agentID,
		AgentRole:     sessionTitleRole,
		OneShot:       true,
		CorrelationID: "title:" + sessionID,
	})
	if err != nil || resp == nil {
		if d.logger != nil && err != nil {
			d.logger.Warn("session title: model call failed", "session", sessionID, "model", brain.Model, "err", err.Error())
		}
		return ""
	}
	return cleanSessionTitle(stripInlineReasoning(resp.Content))
}

func (d *Daemon) applySessionTitle(ctx context.Context, sessionID string, in sessionTitleInput, title string) {
	if title == "" {
		return
	}
	if st, err := d.sessionStore.State(sessionID); err == nil && st != nil {
		st.RLock()
		current := st.Title
		st.RUnlock()
		if strings.TrimSpace(current) != "" {
			return
		}
	}
	if _, err := d.sessionStore.AppendDurable(ctx, sessionstore.Event{
		Type: sessionstore.EventSessionRenamed, SessionID: sessionID, AppID: in.appID, UserID: in.userID,
		Meta: &sessionstore.MetaPayload{Title: title},
	}); err != nil {
		if d.logger != nil {
			d.logger.Warn("session title: saving the title failed", "session", sessionID, "err", err.Error())
		}
		return
	}
	_ = d.sessionStore.SyncMetaToDisk(sessionID)
	d.rememberSessionTitle(in.appID, in.userID, sessionID, title)
}

func cleanSessionTitle(raw string) string {
	line := strings.TrimSpace(raw)
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	line = strings.TrimLeft(line, "#*-> ")
	for _, prefix := range []string{"Title:", "Titre :", "Titre:"} {
		line = strings.TrimSpace(strings.TrimPrefix(line, prefix))
	}
	for {
		next := strings.Trim(line, "\"'`«»“”*_ ")
		next = strings.TrimRightFunc(next, func(r rune) bool { return r == '.' || r == '!' || r == ':' || r == ';' || unicode.IsSpace(r) })
		if next == line {
			break
		}
		line = next
	}
	return titleRunes(line, sessionTitleRunes)
}

func fallbackSessionTitle(firstUser string) string {
	return titleRunes(strings.Join(strings.Fields(firstUser), " "), sessionTitleRunes)
}

func excerpt(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func titleRunes(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}
