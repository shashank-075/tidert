package runtime

import (
	"context"
	"encoding/json"
	"hash/maphash"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness/safego"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

type PromptCounter interface {
	CountTexts(ctx context.Context, sessionID, provider, model string, texts []string) ([]int, error)
}

type sized struct {
	size   int32
	tokens int32
}

type pieceKey struct {
	seq  uint64
	size int
	hash uint64
}

type promptLedger struct {
	mu       sync.Mutex
	model    string
	bySeq    map[uint64]sized
	byHash   map[uint64]sized
	frame    int
	image    int
	learned  bool
	prior    int
	counting map[pieceKey]struct{}
	memoKeys []pieceKey
	memoTok  []int32
}

var pieceSeed = maphash.MakeSeed()

type promptPiece struct {
	key    pieceKey
	msg    *sessionstore.Message
	raw    string
	images int
}

func (p promptPiece) text() string {
	if p.msg != nil {
		return messageText(p.msg)
	}
	return p.raw
}

type promptMeasure struct {
	known    int
	unknown  int
	messages int
	images   int
	missing  []promptPiece
	frame    int
	image    int
}

func (m promptMeasure) exact() bool { return len(m.missing) == 0 }

func (m promptMeasure) total() int {
	return m.known + m.unknown + m.frame*m.messages + m.image*m.images
}

func textPiece(text string) promptPiece {
	return promptPiece{key: pieceKey{size: len(text), hash: maphash.String(pieceSeed, text)}, raw: text}
}

func messagePiece(m *sessionstore.Message) promptPiece {
	size, images := messageShape(m)
	if m.Seq > 0 {
		return promptPiece{key: pieceKey{seq: m.Seq, size: size}, msg: m, images: images}
	}
	text := messageText(m)
	return promptPiece{key: pieceKey{size: len(text), hash: maphash.String(pieceSeed, text)}, raw: text, images: images}
}

func messageShape(m *sessionstore.Message) (size, images int) {
	saw := false
	for i := range m.Parts {
		p := &m.Parts[i]
		switch p.Type {
		case sessionstore.PartTypeText:
			size += len(p.Text)
			saw = saw || p.Text != ""
		case sessionstore.PartTypeImage:
			images++
		case sessionstore.PartTypeToolCall:
			if p.ToolCall != nil {
				size += len(p.ToolCall.Name) + 1
				saw = true
			}
		case sessionstore.PartTypeToolResult:
			if p.ToolResult != nil {
				size += len(p.ToolResult.Error)
				for j := range p.ToolResult.Parts {
					rp := &p.ToolResult.Parts[j]
					if rp.Type == sessionstore.PartTypeImage {
						images++
						continue
					}
					size += len(rp.Text)
				}
				saw = true
			}
		}
	}
	if !saw {
		size += len(m.Content)
	}
	return size, images
}

func messageText(m *sessionstore.Message) string {
	var b strings.Builder
	saw := false
	for i := range m.Parts {
		p := &m.Parts[i]
		switch p.Type {
		case sessionstore.PartTypeText:
			if p.Text != "" {
				b.WriteString(p.Text)
				b.WriteByte('\n')
				saw = true
			}
		case sessionstore.PartTypeToolCall:
			if p.ToolCall != nil {
				b.WriteString(p.ToolCall.Name)
				b.WriteByte('\n')
				if len(p.ToolCall.Args) > 0 {
					if raw, err := json.Marshal(p.ToolCall.Args); err == nil {
						b.Write(raw)
						b.WriteByte('\n')
					}
				}
				saw = true
			}
		case sessionstore.PartTypeToolResult:
			if p.ToolResult != nil {
				for j := range p.ToolResult.Parts {
					if rp := &p.ToolResult.Parts[j]; rp.Type == sessionstore.PartTypeText && rp.Text != "" {
						b.WriteString(rp.Text)
						b.WriteByte('\n')
					}
				}
				if p.ToolResult.Error != "" {
					b.WriteString(p.ToolResult.Error)
					b.WriteByte('\n')
				}
				saw = true
			}
		}
	}
	if !saw && m.Content != "" {
		b.WriteString(m.Content)
	}
	return b.String()
}

func (e *Engine) ledger(sessionID, model string) *promptLedger {
	l := e.promptLedgers.get(sessionID, e.SessionCacheSize, func() *promptLedger { return &promptLedger{} })
	l.mu.Lock()
	l.prior = e.MessageFramePrior
	if l.prior <= 0 {
		l.prior = DefaultMessageFramePrior
	}
	if l.model != model {
		l.model = model
		l.bySeq = map[uint64]sized{}
		l.byHash = map[uint64]sized{}
		l.counting = map[pieceKey]struct{}{}
		l.frame, l.image, l.learned = 0, 0, false
		l.memoKeys, l.memoTok = nil, nil
	}
	l.mu.Unlock()
	return l
}

func (l *promptLedger) measure(fixed []promptPiece, msgs []sessionstore.Message) promptMeasure {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := promptMeasure{frame: l.frameNow(), image: l.image, messages: len(msgs)}
	miss := func(p promptPiece) {
		text := p.text()
		p.msg, p.raw = nil, text
		out.unknown += len(text)
		out.missing = append(out.missing, p)
	}
	for _, p := range fixed {
		if n, ok := l.lookup(p.key); ok {
			out.known += n
			continue
		}
		miss(p)
	}
	memoKeys, memoTok := l.memoKeys, l.memoTok
	keys := l.memoKeys[:0]
	if cap(keys) < len(msgs) {
		keys = make([]pieceKey, 0, len(msgs))
	}
	toks := l.memoTok[:0]
	if cap(toks) < len(msgs) {
		toks = make([]int32, 0, len(msgs))
	}
	for i := range msgs {
		p := messagePiece(&msgs[i])
		out.images += p.images
		n, ok := 0, false
		if i < len(memoKeys) && memoKeys[i] == p.key && memoTok[i] >= 0 {
			n, ok = int(memoTok[i]), true
		} else {
			n, ok = l.lookup(p.key)
		}
		keys = append(keys, p.key)
		if ok {
			out.known += n
			toks = append(toks, int32(n))
			continue
		}
		toks = append(toks, -1)
		miss(p)
	}
	l.memoKeys, l.memoTok = keys, toks
	return out
}

func (l *promptLedger) record(pieces []promptPiece, counts []int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, p := range pieces {
		if i < len(counts) && counts[i] >= 0 {
			l.store(p.key, counts[i])
		}
		delete(l.counting, p.key)
	}
}

func (l *promptLedger) learn(sent promptMeasure, real int) {
	if real <= 0 || !sent.exact() || sent.messages == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	rest := real - sent.known
	if sent.images == 0 {
		f := ceilDiv(rest, sent.messages)
		if !l.learned || f > l.frame {
			l.frame = f
		}
		l.learned = true
		return
	}
	if l.frame > 0 {
		if img := ceilDiv(rest-l.frame*sent.messages, sent.images); img > l.image {
			l.image = img
		}
	}
}

func (l *promptLedger) lookup(k pieceKey) (int, bool) {
	var v sized
	var ok bool
	if k.seq > 0 {
		v, ok = l.bySeq[k.seq]
	} else {
		v, ok = l.byHash[k.hash]
	}
	if !ok || int(v.size) != k.size {
		return 0, false
	}
	return int(v.tokens), true
}

func (l *promptLedger) store(k pieceKey, tokens int) {
	v := sized{size: int32(k.size), tokens: int32(tokens)}
	if k.seq > 0 {
		l.bySeq[k.seq] = v
		return
	}
	l.byHash[k.hash] = v
}

func (l *promptLedger) frameNow() int {
	if l.learned {
		return l.frame
	}
	return l.prior
}

func ceilDiv(a, b int) int {
	if a <= 0 || b <= 0 {
		return 0
	}
	return (a + b - 1) / b
}

func (e *Engine) countPieces(ctx context.Context, sessionID, provider, model string, l *promptLedger, pieces []promptPiece) error {
	if e.PromptCounter == nil || len(pieces) == 0 {
		return nil
	}
	texts := make([]string, len(pieces))
	for i, p := range pieces {
		texts[i] = p.text()
	}
	counts, err := e.PromptCounter.CountTexts(ctx, sessionID, provider, model, texts)
	if err != nil {
		l.record(pieces, nil)
		return err
	}
	l.record(pieces, counts)
	return nil
}

func (e *Engine) countLater(sessionID, provider, model string, l *promptLedger, pieces []promptPiece) {
	if e.PromptCounter == nil || len(pieces) == 0 {
		return
	}
	l.mu.Lock()
	todo := pieces[:0:0]
	for _, p := range pieces {
		if _, busy := l.counting[p.key]; busy {
			continue
		}
		l.counting[p.key] = struct{}{}
		todo = append(todo, p)
	}
	l.mu.Unlock()
	if len(todo) == 0 {
		return
	}
	safego.Go("runtime.promptCount", func() {
		ctx, cancel := context.WithTimeout(context.Background(), promptCountTimeout)
		defer cancel()
		_ = e.countPieces(ctx, sessionID, provider, model, l, todo)
	})
}

const promptCountTimeout = 30 * time.Second

const DefaultMessageFramePrior = 16
