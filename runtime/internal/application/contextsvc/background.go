package contextsvc

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

type Auth struct {
	APIKey  string
	BaseURL string
	UserJWT string
}

type TokenCounter interface {
	CountTotal(ctx context.Context, texts []string, provider, model string, auth Auth) (int, error)
}

type ConversationCounter interface {
	CountConversation(ctx context.Context, provider, model string, auth Auth, system, tools []string, messages []Msg) (total int, ok bool)
}

type Msg struct {
	Seq    uint64
	Role   string
	Text   string
	Tokens int
	Model  string
}

type View struct {
	System   []string
	Tools    []string
	Messages []Msg
	Provider string
	Model    string
	Auth     Auth
}

type ViewSource interface {
	ContextView(sessionID string) (View, bool)
}

// Counted is a message tokenised on this pass. The caller persists these so no
// message is ever counted twice.
type Counted struct {
	Seq    uint64
	Tokens int
}

type Result struct {
	SessionID  string
	System     int
	Tools      int
	Messages   int
	Total      int
	Model      string
	Counted    []Counted
	Exact      bool
	Generation uint64
}

// maxCountPerPass bounds one pass. A model change voids every count in a
// session; counting a million tokens in one go would be a spike.
const maxCountPerPass = 64

type Background struct {
	counter     TokenCounter
	convCounter ConversationCounter
	view        ViewSource
	onResult    func(Result)
	timeout     time.Duration
	logger      *slog.Logger

	cache   *textCache
	mu      sync.Mutex
	pending map[string]struct{}
	queue   chan string
	stop    chan struct{}
	wg      sync.WaitGroup
	started bool

	genSeq atomic.Uint64
}

func NewBackground(counter TokenCounter, view ViewSource, onResult func(Result)) *Background {
	return &Background{
		counter:  counter,
		view:     view,
		onResult: onResult,
		timeout:  5 * time.Second,
		cache:    newTextCache(8192),
		pending:  make(map[string]struct{}),
		queue:    make(chan string, 4096),
		stop:     make(chan struct{}),
	}
}

func (b *Background) WithLogger(l *slog.Logger) *Background {
	b.logger = l
	return b
}

func (b *Background) WithConversationCounter(c ConversationCounter) *Background {
	b.convCounter = c
	return b
}

func (b *Background) log() *slog.Logger {
	if b.logger != nil {
		return b.logger
	}
	return slog.Default()
}

func (b *Background) Start(workers int) {
	b.mu.Lock()
	if b.started {
		b.mu.Unlock()
		return
	}
	b.started = true
	b.mu.Unlock()
	if workers <= 0 {
		workers = 4
	}
	for i := 0; i < workers; i++ {
		b.wg.Add(1)
		safego.Go("contextsvc.background", func() {
			defer b.wg.Done()
			b.loop()
		})
	}
}

func (b *Background) Stop() {
	b.mu.Lock()
	if !b.started {
		b.mu.Unlock()
		return
	}
	b.started = false
	close(b.stop)
	b.mu.Unlock()
	b.wg.Wait()
}

func (b *Background) Touch(sessionID string) {
	if b == nil || sessionID == "" {
		return
	}
	b.mu.Lock()
	if _, dup := b.pending[sessionID]; dup {
		b.mu.Unlock()
		return
	}
	b.pending[sessionID] = struct{}{}
	b.mu.Unlock()

	select {
	case b.queue <- sessionID:
	default:
		b.mu.Lock()
		delete(b.pending, sessionID)
		b.mu.Unlock()
	}
}

func (b *Background) loop() {
	for {
		select {
		case <-b.stop:
			return
		case sid := <-b.queue:
			b.mu.Lock()
			delete(b.pending, sid)
			b.mu.Unlock()
			b.recompute(sid)
		}
	}
}

func (b *Background) Recompute(sid string) {
	b.recompute(sid)
}

func (b *Background) recompute(sid string) {
	defer safego.Recover("contextsvc.recompute")
	if b.view == nil || b.counter == nil {
		return
	}
	v, ok := b.view.ContextView(sid)
	if !ok {
		return
	}
	gen := b.genSeq.Add(1)
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()

	if b.convCounter != nil {
		if total, ok := b.convCounter.CountConversation(ctx, v.Provider, v.Model, v.Auth, v.System, v.Tools, v.Messages); ok {
			sys, tools := 0, 0
			if sysTools, err := b.countEach(ctx, append(append([]string{}, v.System...), v.Tools...), v.Provider, v.Model, v.Auth); err == nil {
				for i := range v.System {
					sys += sysTools[i]
				}
				for i := len(v.System); i < len(sysTools); i++ {
					tools += sysTools[i]
				}
			}
			msgs := total - sys - tools
			if msgs < 0 {
				msgs = 0
			}
			if b.onResult != nil {
				b.onResult(Result{
					SessionID: sid, System: sys, Tools: tools, Messages: msgs,
					Total: total, Model: v.Model,
					Exact:      true,
					Generation: gen,
				})
			}
			return
		}
	}

	// Only what carries no count for this vocabulary. A message is tokenised
	// once in its life, so a session of a million tokens costs the message that
	// just arrived - not the million.
	var todo, deferred []int
	for i := len(v.Messages) - 1; i >= 0; i-- {
		if v.Messages[i].Tokens > 0 && v.Messages[i].Model == v.Model {
			continue
		}
		// Newest first: the end of a conversation is what moves, and what the
		// reader is looking at.
		if len(todo) < maxCountPerPass {
			todo = append(todo, i)
		} else {
			deferred = append(deferred, i)
		}
	}

	// One batched pass: the fixed sections plus only the messages that carry
	// no count for this vocabulary.
	texts := append(append([]string{}, v.System...), v.Tools...)
	for _, idx := range todo {
		texts = append(texts, v.Messages[idx].Text)
	}
	counts, err := b.countEach(ctx, texts, v.Provider, v.Model, v.Auth)
	if err != nil {
		b.log().Warn("contextsvc: recompute failed, session's context total is stale until the next attempt",
			slog.String("session_id", sid), slog.String("provider", v.Provider), slog.String("model", v.Model),
			slog.Bool("has_byok_key", v.Auth.APIKey != ""), slog.Bool("has_user_jwt", v.Auth.UserJWT != ""),
			slog.String("err", err.Error()))
		return
	}

	sys, tools := 0, 0
	for i := range v.System {
		sys += counts[i]
	}
	for i := range v.Tools {
		tools += counts[len(v.System)+i]
	}
	base := len(v.System) + len(v.Tools)
	counted := make([]Counted, 0, len(todo))
	for k, idx := range todo {
		v.Messages[idx].Tokens = counts[base+k]
		v.Messages[idx].Model = v.Model
		counted = append(counted, Counted{Seq: v.Messages[idx].Seq, Tokens: counts[base+k]})
	}

	if len(deferred) > 0 {
		b.Touch(sid)
		return
	}

	msgs := 0
	for i := range v.Messages {
		msgs += v.Messages[i].Tokens
	}
	total := sys + tools + msgs
	if total <= 0 {
		return
	}
	if b.onResult != nil {
		b.onResult(Result{
			SessionID: sid, System: sys, Tools: tools, Messages: msgs,
			Total: total, Model: v.Model, Counted: counted,
			Exact:      true,
			Generation: gen,
		})
	}
}

// countEach answers from the cache where it can and only asks the tokeniser
// for what it has never seen in this vocabulary.
func (b *Background) CountTexts(ctx context.Context, texts []string, provider, model string, auth Auth) ([]int, error) {
	if b == nil || b.counter == nil {
		return nil, fmt.Errorf("contextsvc: no token counter")
	}
	return b.countEach(ctx, texts, provider, model, auth)
}

func (b *Background) countEach(ctx context.Context, texts []string, provider, model string, auth Auth) ([]int, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	out := make([]int, len(texts))
	keys := make([][32]byte, len(texts))
	var missIdx []int
	for i, t := range texts {
		keys[i] = cacheKey(t, provider, model)
		if n, ok := b.cache.get(keys[i]); ok {
			out[i] = n
			continue
		}
		missIdx = append(missIdx, i)
	}
	if len(missIdx) == 0 {
		return out, nil
	}
	missTexts := make([]string, len(missIdx))
	for k, i := range missIdx {
		missTexts[k] = texts[i]
	}
	counts, err := b.countUncached(ctx, missTexts, provider, model, auth)
	if err != nil {
		return nil, err
	}
	for k, i := range missIdx {
		out[i] = counts[k]
		b.cache.put(keys[i], counts[k])
	}
	return out, nil
}

func (b *Background) countUncached(ctx context.Context, texts []string, provider, model string, auth Auth) ([]int, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	if bc, ok := b.counter.(batchCounter); ok {
		counts, err := bc.CountEach(ctx, texts, provider, model, auth)
		if err != nil {
			return nil, err
		}
		if len(counts) != len(texts) {
			return nil, fmt.Errorf("contextsvc: per-text count length mismatch (%d vs %d)", len(counts), len(texts))
		}
		return counts, nil
	}
	out := make([]int, len(texts))
	for i := range texts {
		n, err := b.counter.CountTotal(ctx, texts[i:i+1], provider, model, auth)
		if err != nil {
			return nil, err
		}
		out[i] = n
	}
	return out, nil
}

type batchCounter interface {
	CountEach(ctx context.Context, texts []string, provider, model string, auth Auth) ([]int, error)
}
