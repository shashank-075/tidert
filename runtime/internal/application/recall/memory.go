package recall

import (
	"container/list"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

const DerivationVersion = 1

type Settings struct {
	PassageBytes int
	ContextBytes int
	MaxSessions  int
	FuseK        float64
	Params       Params
}

func DefaultSettings() Settings {
	return Settings{PassageBytes: 800, ContextBytes: 400, MaxSessions: 256, FuseK: 60, Params: DefaultParams()}
}

func (s Settings) normalized() Settings {
	d := DefaultSettings()
	if s.PassageBytes <= 0 {
		s.PassageBytes = d.PassageBytes
	}
	if s.ContextBytes < 0 {
		s.ContextBytes = 0
	}
	if s.MaxSessions <= 0 {
		s.MaxSessions = d.MaxSessions
	}
	if s.FuseK <= 0 {
		s.FuseK = d.FuseK
	}
	return s
}

type Unit struct {
	Session string
	Seq     uint64
	Part    int
	Start   int
	End     int
	Time    int64
	Role    string
	Text    string
}

type Result struct {
	Unit
	Score float64
}

type Source interface {
	Transcript(sessionID string) ([]sessionstore.Message, error)
}

type Memory struct {
	set   Settings
	src   Source
	mu    sync.Mutex
	byID  map[string]*list.Element
	order *list.List
}

type sessionMemory struct {
	id       string
	mu       sync.RWMutex
	units    []Unit
	own      *Index
	ctx      *Index
	upTo     map[string]uint64
	tail     map[string]string
	ready    bool
	building bool
	pending  []pendingMsg
	loading  map[string][]sessionstore.Message
}

type pendingMsg struct {
	session string
	msg     sessionstore.Message
}

func NewMemory(src Source, s Settings) *Memory {
	return &Memory{set: s.normalized(), src: src, byID: map[string]*list.Element{}, order: list.New()}
}

func (m *Memory) session(sid string, create bool) *sessionMemory {
	m.mu.Lock()
	defer m.mu.Unlock()
	if el, ok := m.byID[sid]; ok {
		m.order.MoveToFront(el)
		return el.Value.(*sessionMemory)
	}
	if !create {
		return nil
	}
	sm := &sessionMemory{id: sid, own: NewIndex(m.set.Params, nil), ctx: NewIndex(m.set.Params, nil), upTo: map[string]uint64{}, tail: map[string]string{}, loading: map[string][]sessionstore.Message{}}
	m.byID[sid] = m.order.PushFront(sm)
	for m.order.Len() > m.set.MaxSessions {
		last := m.order.Back()
		m.order.Remove(last)
		delete(m.byID, last.Value.(*sessionMemory).id)
	}
	return sm
}

func (m *Memory) Observe(ev sessionstore.Event) {
	m.ObserveInto(ev.SessionID, ev)
}

func EventMessage(ev sessionstore.Event) (sessionstore.Message, bool) {
	switch {
	case ev.Type == sessionstore.EventToolResult && ev.Tool != nil && ev.Tool.CallID != "":
		return sessionstore.ToolResultMessage(&ev), true
	case ev.Message != nil && indexedEvent(ev.Type):
		msg := sessionstore.Message{Seq: ev.Seq, Role: ev.Message.Role, TsUnixNano: ev.TsUnixNano}
		msg.Parts, msg.Content, msg.ToolCallIDs, msg.Attachments = sessionstore.NormalizeMessageParts(ev.Message)
		return msg, true
	}
	return sessionstore.Message{}, false
}

func (m *Memory) ObserveInto(key string, ev sessionstore.Event) {
	if ev.SessionID == "" || key == "" {
		return
	}
	msg, ok := EventMessage(ev)
	if !ok {
		return
	}
	sm := m.session(key, false)
	if sm == nil {
		return
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if !sm.ready {
		sm.pending = append(sm.pending, pendingMsg{ev.SessionID, msg})
		return
	}
	if waiting, busy := sm.loading[ev.SessionID]; busy {
		sm.loading[ev.SessionID] = append(waiting, msg)
		return
	}
	m.addLocked(sm, ev.SessionID, msg)
}

func (m *Memory) Include(key, sid string) bool {
	sm := m.session(key, false)
	if sm == nil {
		return false
	}
	sm.mu.Lock()
	if _, busy := sm.loading[sid]; busy || !sm.ready {
		sm.mu.Unlock()
		return false
	}
	sm.loading[sid] = nil
	sm.mu.Unlock()
	msgs, _ := m.src.Transcript(sid)
	sm.mu.Lock()
	defer sm.mu.Unlock()
	for i := range msgs {
		m.addLocked(sm, sid, msgs[i])
	}
	for _, msg := range sm.loading[sid] {
		m.addLocked(sm, sid, msg)
	}
	delete(sm.loading, sid)
	return true
}

func (m *Memory) Ready(key string) bool {
	sm := m.session(key, false)
	if sm == nil {
		return false
	}
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	return sm.ready
}

func indexedEvent(t sessionstore.EventType) bool {
	switch t {
	case sessionstore.EventUserMessage, sessionstore.EventAssistantMessage:
		return true
	}
	return false
}

func (m *Memory) Warm(sid string) {
	m.WarmFrom(sid, []string{sid})
}

func (m *Memory) WarmFrom(key string, sessions []string) {
	sm := m.session(key, true)
	sm.mu.Lock()
	if sm.ready || sm.building {
		sm.mu.Unlock()
		return
	}
	sm.building = true
	sm.mu.Unlock()
	loaded := make([][]sessionstore.Message, len(sessions))
	for i, sid := range sessions {
		loaded[i], _ = m.src.Transcript(sid)
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	for i, sid := range sessions {
		for j := range loaded[i] {
			m.addLocked(sm, sid, loaded[i][j])
		}
	}
	for _, p := range sm.pending {
		m.addLocked(sm, p.session, p.msg)
	}
	sm.pending = nil
	sm.ready, sm.building = true, false
}

func (m *Memory) Tracked(sid string) bool {
	return m.session(sid, false) != nil
}

// Forget drops what is held under key; it is built again from disk when next
// needed.
func (m *Memory) Forget(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if el, ok := m.byID[key]; ok {
		m.order.Remove(el)
		delete(m.byID, key)
	}
}

func (m *Memory) Rebuild(sid string) {
	m.mu.Lock()
	if el, ok := m.byID[sid]; ok {
		m.order.Remove(el)
		delete(m.byID, sid)
	}
	m.mu.Unlock()
	m.Warm(sid)
}

func (m *Memory) addLocked(sm *sessionMemory, session string, msg sessionstore.Message) {
	if msg.Seq == 0 || msg.Seq <= sm.upTo[session] || msg.Role == "system" {
		return
	}
	sm.upTo[session] = msg.Seq
	body := MessageText(msg)
	if strings.TrimSpace(body) == "" {
		return
	}
	header := unitHeader(msg)
	for part, sp := range Split(body, m.set.PassageBytes) {
		u := Unit{Session: session, Seq: msg.Seq, Part: part, Start: sp.Start, End: sp.End, Time: msg.TsUnixNano, Role: msg.Role, Text: header + body[sp.Start:sp.End]}
		sm.units = append(sm.units, u)
		sm.own.Add(Doc{Seq: u.Seq, Part: part, Time: u.Time, Text: u.Text})
		sm.ctx.Add(Doc{Seq: u.Seq, Part: part, Time: u.Time, Text: sm.tail[session] + "\n" + u.Text})
		sm.tail[session] = lastBytes(sm.tail[session]+"\n"+u.Text, m.set.ContextBytes)
	}
}

func (m *Memory) Search(sid, query string, k int) ([]Result, bool) {
	return m.SearchExcept(sid, query, k, "")
}

func (m *Memory) SearchExcept(key, query string, k int, except string) ([]Result, bool) {
	sm := m.session(key, false)
	if sm == nil {
		return nil, false
	}
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	if !sm.ready {
		return nil, false
	}
	n := len(sm.units)
	if n == 0 || k <= 0 {
		return nil, true
	}
	depth := max(k*4, 50)
	fused := Fuse(m.set.FuseK, sm.own.Lexical(query, depth), sm.ctx.Lexical(query, depth))
	out := make([]Result, 0, min(k, len(fused)))
	for _, h := range fused {
		if len(out) >= k {
			break
		}
		if except != "" && sm.units[h.Doc].Session == except {
			continue
		}
		out = append(out, Result{Unit: sm.units[h.Doc], Score: h.Score})
	}
	return out, true
}

func (m *Memory) Stats(sid string) (units int, upTo uint64, ready bool) {
	sm := m.session(sid, false)
	if sm == nil {
		return 0, 0, false
	}
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	return len(sm.units), sm.upTo[sid], sm.ready
}

func unitHeader(msg sessionstore.Message) string {
	var b strings.Builder
	if msg.TsUnixNano > 0 {
		b.WriteString("[")
		b.WriteString(time.Unix(0, msg.TsUnixNano).UTC().Format("2006-01-02 15:04 Mon"))
		b.WriteString("] ")
	}
	b.WriteString(msg.Role)
	b.WriteString(": ")
	return b.String()
}

func lastBytes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	i := len(s) - n
	for i < len(s) && s[i]&0xC0 == 0x80 {
		i++
	}
	return s[i:]
}

func MessageText(m sessionstore.Message) string {
	var b strings.Builder
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(s)
		}
	}
	for _, p := range m.Parts {
		switch {
		case p.Type == sessionstore.PartTypeText:
			add(p.Text)
		case p.ToolCall != nil:
			args, _ := json.Marshal(p.ToolCall.Args)
			add("called " + p.ToolCall.Name + " " + string(args))
		case p.ToolResult != nil:
			if p.ToolResult.Error != "" {
				add("error: " + p.ToolResult.Error)
			}
			for _, rp := range p.ToolResult.Parts {
				if rp.Type == sessionstore.PartTypeText {
					add(rp.Text)
				}
			}
		}
	}
	if b.Len() == 0 {
		add(m.Content)
	}
	return b.String()
}
