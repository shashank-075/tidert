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
	Seq   uint64
	Part  int
	Start int
	End   int
	Time  int64
	Role  string
	Text  string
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
	upTo     uint64
	tail     string
	ready    bool
	building bool
	pending  []sessionstore.Message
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
	sm := &sessionMemory{id: sid, own: NewIndex(m.set.Params, nil), ctx: NewIndex(m.set.Params, nil)}
	m.byID[sid] = m.order.PushFront(sm)
	for m.order.Len() > m.set.MaxSessions {
		last := m.order.Back()
		m.order.Remove(last)
		delete(m.byID, last.Value.(*sessionMemory).id)
	}
	return sm
}

func (m *Memory) Observe(ev sessionstore.Event) {
	if ev.SessionID == "" {
		return
	}
	var msg sessionstore.Message
	switch {
	case ev.Type == sessionstore.EventToolResult && ev.Tool != nil && ev.Tool.CallID != "":
		msg = sessionstore.ToolResultMessage(&ev)
	case ev.Message != nil && indexedEvent(ev.Type):
		msg = sessionstore.Message{Seq: ev.Seq, Role: ev.Message.Role, TsUnixNano: ev.TsUnixNano}
		msg.Parts, msg.Content, msg.ToolCallIDs, msg.Attachments = sessionstore.NormalizeMessageParts(ev.Message)
	default:
		return
	}
	sm := m.session(ev.SessionID, false)
	if sm == nil {
		return
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if !sm.ready {
		sm.pending = append(sm.pending, msg)
		return
	}
	m.addLocked(sm, msg)
}

func indexedEvent(t sessionstore.EventType) bool {
	switch t {
	case sessionstore.EventUserMessage, sessionstore.EventAssistantMessage:
		return true
	}
	return false
}

func (m *Memory) Warm(sid string) {
	sm := m.session(sid, true)
	sm.mu.Lock()
	if sm.ready || sm.building {
		sm.mu.Unlock()
		return
	}
	sm.building = true
	sm.mu.Unlock()
	msgs, _ := m.src.Transcript(sid)
	sm.mu.Lock()
	defer sm.mu.Unlock()
	for i := range msgs {
		m.addLocked(sm, msgs[i])
	}
	for _, p := range sm.pending {
		m.addLocked(sm, p)
	}
	sm.pending = nil
	sm.ready, sm.building = true, false
}

func (m *Memory) Tracked(sid string) bool {
	return m.session(sid, false) != nil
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

func (m *Memory) addLocked(sm *sessionMemory, msg sessionstore.Message) {
	if msg.Seq == 0 || msg.Seq <= sm.upTo || msg.Role == "system" {
		return
	}
	sm.upTo = msg.Seq
	body := MessageText(msg)
	if strings.TrimSpace(body) == "" {
		return
	}
	header := unitHeader(msg)
	for part, sp := range Split(body, m.set.PassageBytes) {
		u := Unit{Seq: msg.Seq, Part: part, Start: sp.Start, End: sp.End, Time: msg.TsUnixNano, Role: msg.Role, Text: header + body[sp.Start:sp.End]}
		sm.units = append(sm.units, u)
		sm.own.Add(Doc{Seq: u.Seq, Part: part, Time: u.Time, Text: u.Text})
		sm.ctx.Add(Doc{Seq: u.Seq, Part: part, Time: u.Time, Text: sm.tail + "\n" + u.Text})
		sm.tail = lastBytes(sm.tail+"\n"+u.Text, m.set.ContextBytes)
	}
}

func (m *Memory) Search(sid, query string, k int) ([]Result, bool) {
	sm := m.session(sid, false)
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
	if len(fused) > k {
		fused = fused[:k]
	}
	out := make([]Result, len(fused))
	for i, h := range fused {
		out[i] = Result{Unit: sm.units[h.Doc], Score: h.Score}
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
	return len(sm.units), sm.upTo, sm.ready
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
