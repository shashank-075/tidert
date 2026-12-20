package runtime

import (
	"context"
	"encoding/json"
	"hash/maphash"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/pkg/harness/safego"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
	"github.com/tidert/tidert/runtime/pkg/harness/tokencount"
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
	mu     sync.Mutex
	model  string
	bySeq  map[uint64]sized
	byHash map[uint64]sized
	frame  int
	image  int
	// base is what the provider adds to a request once, whatever its number of messages.
	base    int
	learned bool
	prior   int
	refused bool
	stated  int
	room    int
	// scale is how much heavier than the nearest vocabulary the provider counts, for a model only it can count.
	scale float64
	// drift is how much more than the engine the provider was seen to count, for a name that hides another vocabulary.
	drift    float64
	near     map[pieceKey]int32
	counting map[pieceKey]struct{}
	memoKeys []pieceKey
	memoTok  []int32
	// anchor is what the provider counted for the last request: the exact number of tokens it read, and the pieces
	// that request was made of. The next request is that count plus what was added since.
	anchor *promptAnchor
	// fixed, system and brain are those of the last request prepared: a session at rest is measured with them.
	fixed  []promptPiece
	system int
	brain  schema.Brain
	ready  bool
}

type promptAnchor struct {
	tokens int
	keys   map[pieceKey]struct{}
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
	keys []pieceKey
	// anchored is the provider's count of the last request plus the pieces added since, when there was one.
	anchored  int
	hasAnchor bool
	known     int
	// counted is known before any drift.
	counted int
	unknown int
	// nearest is the size, in the closest vocabulary, of the text only the provider can count.
	nearest  int
	messages int
	images   int
	missing  []promptPiece
	frame    int
	image    int
	base     int
}

func (m promptMeasure) exact() bool { return len(m.missing) == 0 }

// total is the size of the request in tokens. The provider's count of the last request, with what was added since, wins
// over pieces that are not all counted; once they all are, the smaller of the two is used.
func (m promptMeasure) total() int {
	best := m.pieces()
	if m.hasAnchor && (!m.exact() || m.anchored < best) {
		best = m.anchored
	}
	return best
}

// pieces is the size made of the pieces' own counts alone, the one that still holds once a piece is put out of view.
func (m promptMeasure) pieces() int {
	return m.known + m.unknown + m.frame*m.messages + m.image*m.images + m.base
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
		l.frame, l.image, l.base, l.learned, l.ready = 0, 0, 0, false, false
		l.memoKeys, l.memoTok = nil, nil
		l.anchor = nil
		l.near = map[pieceKey]int32{}
		l.refused, l.stated, l.room, l.scale, l.drift = false, 0, 0, 0, 0
	}
	l.mu.Unlock()
	return l
}

func (l *promptLedger) measure(fixed []promptPiece, msgs []sessionstore.Message) promptMeasure {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := promptMeasure{frame: l.frameNow(), image: l.image, base: l.base, messages: len(msgs), keys: make([]pieceKey, 0, len(fixed)+len(msgs))}
	if l.anchor != nil {
		out.anchored, out.hasAnchor = l.anchor.tokens, true
	}
	added := func(p promptPiece, n int, message bool) {
		if out.hasAnchor {
			if _, sent := l.anchor.keys[p.key]; !sent {
				out.anchored += n + l.image*p.images
				if message {
					out.anchored += out.frame
				}
			}
		}
	}
	miss := func(p promptPiece) {
		text := p.text()
		p.msg, p.raw = nil, text
		near := l.nearest(p.key, text)
		out.unknown += l.uncounted(near, len(text))
		out.nearest += near
		out.missing = append(out.missing, p)
	}
	for _, p := range fixed {
		out.keys = append(out.keys, p.key)
		if n, ok := l.count(p); ok {
			out.counted += n
			out.known += l.weigh(n)
			added(p, l.weigh(n), false)
			continue
		}
		u := out.unknown
		miss(p)
		added(p, out.unknown-u, false)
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
			n, ok = l.count(p)
		}
		keys = append(keys, p.key)
		out.keys = append(out.keys, p.key)
		if ok {
			out.counted += n
			out.known += l.weigh(n)
			toks = append(toks, int32(n))
			added(p, l.weigh(n), true)
			continue
		}
		toks = append(toks, -1)
		u := out.unknown
		miss(p)
		added(p, out.unknown-u, true)
	}
	l.memoKeys, l.memoTok = keys, toks
	if out.hasAnchor {
		present := 0
		for _, k := range out.keys {
			if _, ok := l.anchor.keys[k]; ok {
				present++
			}
		}
		out.hasAnchor = present == len(l.anchor.keys)
	}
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

// seed gives a ledger that has seen no request yet, after a restart, the provider's count of the session's last one,
// kept with the session: it covers the messages before it.
func (l *promptLedger) seed(snap sessionstore.SessionSnapshot, view []sessionstore.Message) {
	if snap.ContextProviderTokens <= 0 || snap.ContextProviderSeq == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.anchor != nil {
		return
	}
	keys := make(map[pieceKey]struct{}, len(view))
	size := 0
	for i := range view {
		if view[i].Seq > 0 && view[i].Seq < snap.ContextProviderSeq {
			p := messagePiece(&view[i])
			keys[p.key] = struct{}{}
			n, ok := l.count(p)
			if !ok {
				n = l.nearest(p.key, p.text())
			}
			size += n
		}
	}
	if !plausibleCount(snap.ContextProviderTokens, size) {
		return
	}
	l.anchor = &promptAnchor{tokens: snap.ContextProviderTokens, keys: keys}
}

// learn takes the provider's count of a request it read. It becomes the anchor of the next measures, and, when every
// piece of the request was counted, it also teaches the cost of a message's framing.
func (l *promptLedger) learn(sent promptMeasure, real int) {
	if real <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refused, l.room = false, 0
	if !plausibleCount(real, sent.counted+sent.nearest) {
		return
	}
	keys := make(map[pieceKey]struct{}, len(sent.keys))
	for _, k := range sent.keys {
		keys[k] = struct{}{}
	}
	l.anchor = &promptAnchor{tokens: real, keys: keys}
	if sent.nearest >= minScaleTokens && real > sent.counted {
		l.scale = math.Min(math.Max(float64(real-sent.counted)/float64(sent.nearest), 1), maxScale)
	}
	if !sent.exact() || sent.messages == 0 {
		return
	}
	if size := sent.counted + l.prior*sent.messages; size >= minPlausibleTokens && sent.images == 0 && float64(real) > float64(size)*driftFrom {
		// The drift explains the whole gap: what was set aside as the request's own would be counted twice.
		l.drift, l.base, l.frame, l.learned = math.Min(float64(real)/float64(size), maxScale), 0, 0, false
		return
	}
	l.drift = 0
	rest := real - sent.counted - l.base
	if rest < 0 {
		l.base = max(l.base+rest, 0)
	}
	if sent.images == 0 {
		f := ceilDiv(rest, sent.messages)
		if f > maxMessageFrame {
			f = l.prior
			l.base += rest - f*sent.messages
		}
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

// count is the exact size of a piece: the one already known, or the one counted now for a model with a public tokenizer.
func (l *promptLedger) count(p promptPiece) (int, bool) {
	if n, ok := l.lookup(p.key); ok {
		return n, true
	}
	n, ok := tokencount.OfflineExactCount(p.text(), l.model)
	if ok {
		l.store(p.key, n)
	}
	return n, ok
}

func (l *promptLedger) nearest(k pieceKey, text string) int {
	if n, ok := l.near[k]; ok {
		return int(n)
	}
	n := tokencount.NearestCount(text, l.model)
	if l.near == nil {
		l.near = map[pieceKey]int32{}
	}
	l.near[k] = int32(n)
	return n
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

// plausibleCount tells whether a provider's count can be the size of the request. Some report a fixed number, or leave out
// what they read from their cache: such a count would hide a conversation that no longer fits.
func plausibleCount(count, size int) bool {
	return size < minPlausibleTokens || count >= size/4
}

const (
	minPlausibleTokens = 4096
	// maxMessageFrame is the most a chat template puts around one message. What is above it is the request's own.
	maxMessageFrame = 64
	minScaleTokens  = 1024
	maxScale        = 4
	refusedMargin   = 1.1
	// requestedMargin is kept above the count a provider gave when it refused a request.
	requestedMargin = 1.02
	// driftFrom is how much more than the engine a provider must count for its counts to weigh on the next requests.
	driftFrom = 1.05
)

// weigh is the size of a counted text as this provider counts it.
func (l *promptLedger) weigh(n int) int {
	if l.drift <= 1 {
		return n
	}
	return int(math.Ceil(float64(n) * l.drift))
}

// uncounted is the weight of a text only the provider can count, until it has: its size in the nearest vocabulary, or more
// when the provider's last count showed that this model counts more. The provider has the last word: once it has refused a
// request as too long, the weight is the most a text can hold, one token a byte, until it accepts one.
func (l *promptLedger) uncounted(nearest, bytes int) int {
	if l.refused {
		return bytes
	}
	if l.scale > 0 {
		return int(math.Ceil(float64(nearest) * l.scale))
	}
	return nearest
}

// refuse records that the provider found a request too long. stated is the model's window when the provider gave it, and
// it holds from then on. room bounds the requests sent until one is accepted.
func (l *promptLedger) refuse(stated, room int, sent promptMeasure, window, requested int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.anchor = nil
	if stated > 0 {
		l.stated = stated
	}
	if room > 0 {
		l.room = room
	}
	if measured := sent.total(); requested > 0 && measured > 0 {
		f := float64(requested) / float64(measured) * requestedMargin
		l.drift = math.Min(math.Max(l.drift, 1)*f, maxScale)
		l.scale = math.Min(math.Max(l.scale, 1)*f, maxScale)
		return
	}
	l.refused = true
	if limit := smallestKnown(window, stated); sent.exact() && sent.counted > 0 && sent.total() <= limit {
		l.drift = math.Min(float64(limit)/float64(sent.counted)*refusedMargin, maxScale)
	}
}

func (l *promptLedger) window(known int) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return smallestKnown(known, l.stated)
}

func (l *promptLedger) ceiling(known int) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return smallestKnown(known, l.room)
}

func smallestKnown(a, b int) int {
	if a <= 0 || (b > 0 && b < a) {
		return b
	}
	return a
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

// countLater counts pieces in the background. The fixed pieces go first, then the messages from the newest, in batches
// that double in size: each batch is usable as soon as it is done.
func (e *Engine) countLater(sessionID, provider, model string, l *promptLedger, pieces []promptPiece) {
	if e.PromptCounter == nil || len(pieces) == 0 {
		return
	}
	l.mu.Lock()
	todo := make([]promptPiece, 0, len(pieces))
	claim := func(p promptPiece) {
		if _, busy := l.counting[p.key]; !busy {
			l.counting[p.key] = struct{}{}
			todo = append(todo, p)
		}
	}
	for _, p := range pieces {
		if p.key.seq == 0 {
			claim(p)
		}
	}
	for i := len(pieces) - 1; i >= 0; i-- {
		if pieces[i].key.seq > 0 {
			claim(pieces[i])
		}
	}
	l.mu.Unlock()
	if len(todo) == 0 {
		return
	}
	safego.Go("runtime.promptCount", func() {
		ctx, cancel := context.WithTimeout(context.Background(), promptCountTimeout)
		defer cancel()
		for room := firstCountBatch; len(todo) > 0; room *= 2 {
			n, size := 0, 0
			for n < len(todo) && (n == 0 || size+todo[n].key.size <= room) {
				size += todo[n].key.size
				n++
			}
			if err := e.countPieces(ctx, sessionID, provider, model, l, todo[:n]); err != nil {
				l.record(todo[n:], nil)
				return
			}
			todo = todo[n:]
		}
	})
}

const firstCountBatch = 16 << 10

const promptCountTimeout = 30 * time.Second

const DefaultMessageFramePrior = 16
