package server

import (
	"container/list"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/recall"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/summarytree"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

const treeDerivationVersion = 1

type treeSettings struct {
	shape       summarytree.Config
	wordsBase   int
	wordsStep   int
	jobsPerRun  int
	maxSessions int
	timeout     time.Duration
}

func treeSettingsFromEnv() treeSettings {
	d := summarytree.DefaultConfig()
	return treeSettings{
		shape: summarytree.Config{
			BlockMessages: envPositiveInt("TIDE_CONTEXT_TREE_BLOCK_MESSAGES", d.BlockMessages),
			BlockBytes:    envPositiveInt("TIDE_CONTEXT_TREE_BLOCK_BYTES", d.BlockBytes),
			Fanout:        envPositiveInt("TIDE_CONTEXT_TREE_FANOUT", d.Fanout),
			InputBytes:    envPositiveInt("TIDE_CONTEXT_TREE_INPUT_BYTES", d.InputBytes),
		},
		wordsBase:   envPositiveInt("TIDE_CONTEXT_TREE_WORDS", 120),
		wordsStep:   envPositiveInt("TIDE_CONTEXT_TREE_WORDS_STEP", 80),
		jobsPerRun:  envPositiveInt("TIDE_CONTEXT_TREE_JOBS_PER_RUN", 64),
		maxSessions: envPositiveInt("TIDE_CONTEXT_TREE_SESSIONS", 1024),
		timeout:     time.Duration(envPositiveInt("TIDE_CONTEXT_TREE_TIMEOUT_S", 180)) * time.Second,
	}
}

type treeMembers struct {
	sid     string
	members []summarytree.Member
	lastSeq uint64
}

type treeSource interface {
	State(sid string) (*sessionstore.SessionState, error)
	Transcript(sid string) ([]sessionstore.Message, error)
	AppendDurable(ctx context.Context, ev sessionstore.Event) (uint64, error)
}

type spanSummarizer func(ctx context.Context, sid, jwt string, system, user string, maxTokens int) (string, string, error)

type treeBuilder struct {
	store     treeSource
	summarize spanSummarizer
	logger    *slog.Logger
	set       treeSettings
	sem       chan struct{}
	base      context.Context
	halt      context.CancelFunc
	wg        sync.WaitGroup

	mu      sync.Mutex
	running map[string]bool
	again   map[string]bool
	jwts    map[string]string
	cache   map[string]*list.Element
	order   *list.List
}

func newTreeBuilder(store treeSource, summarize spanSummarizer, logger *slog.Logger, set treeSettings, workers int) *treeBuilder {
	base, halt := context.WithCancel(context.Background())
	if workers <= 0 {
		workers = 2
	}
	return &treeBuilder{
		store: store, summarize: summarize, logger: logger, set: set,
		sem: make(chan struct{}, workers), base: base, halt: halt,
		running: map[string]bool{}, again: map[string]bool{}, jwts: map[string]string{},
		cache: map[string]*list.Element{}, order: list.New(),
	}
}

func (b *treeBuilder) Stop() {
	if b == nil {
		return
	}
	b.halt()
	b.wg.Wait()
}

// Forget drops the session's token unless a build runs for it.
func (b *treeBuilder) Forget(sid string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	if !b.running[sid] {
		delete(b.jwts, sid)
		delete(b.again, sid)
	}
	b.mu.Unlock()
}

func (b *treeBuilder) Touch(sid, jwt string) {
	if b == nil || sid == "" || b.base.Err() != nil {
		return
	}
	b.mu.Lock()
	if jwt != "" {
		b.jwts[sid] = jwt
	}
	if b.running[sid] {
		b.again[sid] = true
		b.mu.Unlock()
		return
	}
	b.running[sid] = true
	b.mu.Unlock()
	b.wg.Add(1)
	safego.Go("server.treeBuilder", func() {
		defer b.wg.Done()
		for {
			b.run(sid)
			b.mu.Lock()
			if !b.again[sid] || b.base.Err() != nil {
				delete(b.running, sid)
				delete(b.again, sid)
				b.mu.Unlock()
				return
			}
			delete(b.again, sid)
			b.mu.Unlock()
		}
	})
}

func treeMember(m *sessionstore.Message) (summarytree.Member, bool) {
	if m.Seq == 0 || m.Role == "system" || m.Internal {
		return summarytree.Member{}, false
	}
	text := recall.MessageText(*m)
	if strings.TrimSpace(text) == "" {
		return summarytree.Member{}, false
	}
	return summarytree.Member{Seq: m.Seq, Bytes: len(text)}, true
}

func (b *treeBuilder) members(sid string, snap *sessionstore.SessionSnapshot) ([]summarytree.Member, error) {
	b.mu.Lock()
	var tm *treeMembers
	if el, ok := b.cache[sid]; ok {
		b.order.MoveToFront(el)
		tm = el.Value.(*treeMembers)
	}
	b.mu.Unlock()
	if tm == nil || (snap.ContextCompaction != nil && snap.ContextCompaction.CutoffSeq > tm.lastSeq) {
		full, err := b.store.Transcript(sid)
		if err != nil && len(full) == 0 {
			return nil, err
		}
		tm = &treeMembers{sid: sid}
		for i := range full {
			if mb, ok := treeMember(&full[i]); ok {
				tm.members = append(tm.members, mb)
			}
			if full[i].Seq > tm.lastSeq {
				tm.lastSeq = full[i].Seq
			}
		}
	}
	for i := range snap.Messages {
		m := &snap.Messages[i]
		if m.Seq <= tm.lastSeq {
			continue
		}
		if mb, ok := treeMember(m); ok {
			tm.members = append(tm.members, mb)
		}
		tm.lastSeq = m.Seq
	}
	b.mu.Lock()
	if el, ok := b.cache[sid]; ok {
		el.Value = tm
		b.order.MoveToFront(el)
	} else {
		b.cache[sid] = b.order.PushFront(tm)
		for b.order.Len() > b.set.maxSessions {
			last := b.order.Back()
			b.order.Remove(last)
			delete(b.cache, last.Value.(*treeMembers).sid)
		}
	}
	out := tm.members[:len(tm.members):len(tm.members)]
	b.mu.Unlock()
	return out, nil
}

func latestNodes(nodes []sessionstore.TreeNode, version int) map[summarytree.Key]sessionstore.TreeNode {
	out := make(map[summarytree.Key]sessionstore.TreeNode, len(nodes))
	for _, n := range nodes {
		if n.Version < version {
			continue
		}
		k := summarytree.Key{Level: n.Level, From: n.FromSeq, To: n.ToSeq}
		if o, ok := out[k]; !ok || n.Version >= o.Version {
			out[k] = n
		}
	}
	return out
}

const treeNodePrompt = "Below is a span of a long conversation, with the date of each message. Write a dense summary of at most %d words. Keep every concrete fact: who did or said what, names, places, numbers, plans, preferences, and the exact dates. Write only the summary."

const treeChildrenPrompt = "Below are the summaries, in order, of consecutive spans of a long conversation. Write one dense summary of at most %d words that covers all of them. Keep every concrete fact: who did or said what, names, places, numbers, plans, preferences, and the exact dates. Write only the summary."

func renderSpan(msgs []sessionstore.Message) string {
	var sb strings.Builder
	for i := range msgs {
		m := &msgs[i]
		if _, ok := treeMember(m); !ok {
			continue
		}
		fmt.Fprintf(&sb, "[seq %d", m.Seq)
		if m.TsUnixNano > 0 {
			sb.WriteString(" · ")
			sb.WriteString(time.Unix(0, m.TsUnixNano).UTC().Format("2006-01-02 15:04 Mon"))
		}
		sb.WriteString("] ")
		sb.WriteString(m.Role)
		sb.WriteString(": ")
		sb.WriteString(recall.MessageText(*m))
		sb.WriteByte('\n')
	}
	return sb.String()
}

func (b *treeBuilder) run(sid string) {
	defer safego.Recover("server.treeBuilder.run")
	state, err := b.store.State(sid)
	if err != nil || state == nil {
		return
	}
	snap := state.Snapshot()
	members, err := b.members(sid, &snap)
	if err != nil || len(members) == 0 {
		return
	}
	shape := summarytree.Build(members, b.set.shape)
	have := latestNodes(snap.TreeNodes, treeDerivationVersion)
	exists := func(k summarytree.Key) bool { _, ok := have[k]; return ok }
	var full []sessionstore.Message
	done := 0
	for b.base.Err() == nil {
		jobs := shape.Missing(exists, b.set.shape)
		if len(jobs) == 0 {
			return
		}
		progressed := false
		for _, job := range jobs {
			if b.base.Err() != nil {
				return
			}
			if done >= b.set.jobsPerRun {
				b.mu.Lock()
				b.again[sid] = true
				b.mu.Unlock()
				return
			}
			var user string
			words := b.set.wordsBase + b.set.wordsStep*(job.Span.Level-1)
			system := fmt.Sprintf(treeNodePrompt, words)
			switch job.Source {
			case summarytree.FromChildren:
				system = fmt.Sprintf(treeChildrenPrompt, words)
				var sb strings.Builder
				for _, c := range job.Span.Children {
					child := have[shape.Levels[job.Span.Level-2][c].Key()]
					sb.WriteString(child.Text)
					sb.WriteString("\n\n")
				}
				user = sb.String()
			default:
				src := snap.Messages
				if len(src) == 0 || src[0].Seq > job.Span.From {
					if full == nil {
						full, _ = b.store.Transcript(sid)
					}
					src = full
				}
				var span []sessionstore.Message
				for i := range src {
					if src[i].Seq >= job.Span.From && src[i].Seq <= job.Span.To {
						span = append(span, src[i])
					}
				}
				user = renderSpan(span)
			}
			if strings.TrimSpace(user) == "" {
				return
			}
			text, model, err := b.write(sid, system, user, words)
			if err != nil || strings.TrimSpace(text) == "" {
				if b.logger != nil {
					b.logger.Warn("tree: a node could not be written; it is retried at the next turn",
						slog.String("session_id", sid), slog.Int("level", job.Span.Level),
						slog.Uint64("from_seq", job.Span.From), slog.Uint64("to_seq", job.Span.To))
				}
				return
			}
			node := sessionstore.TreeNodePayload{Level: job.Span.Level, FromSeq: job.Span.From, ToSeq: job.Span.To,
				Messages: job.Span.Last - job.Span.First + 1, Text: strings.TrimSpace(text), Model: model, Source: job.Source, Version: treeDerivationVersion}
			ctx, cancel := context.WithTimeout(b.base, 10*time.Second)
			_, err = b.store.AppendDurable(ctx, sessionstore.Event{Type: sessionstore.EventContextNodeSummarized, SessionID: sid,
				AppID: snap.AppID, UserID: snap.UserID, TreeNode: &node})
			cancel()
			if err != nil {
				return
			}
			have[job.Span.Key()] = sessionstore.TreeNode{Level: node.Level, FromSeq: node.FromSeq, ToSeq: node.ToSeq, Text: node.Text, Source: node.Source, Version: node.Version}
			done++
			progressed = true
		}
		if !progressed {
			return
		}
	}
}

func (b *treeBuilder) write(sid, system, user string, words int) (string, string, error) {
	select {
	case b.sem <- struct{}{}:
	case <-b.base.Done():
		return "", "", b.base.Err()
	}
	defer func() { <-b.sem }()
	b.mu.Lock()
	jwt := b.jwts[sid]
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(b.base, b.set.timeout)
	defer cancel()
	return b.summarize(ctx, sid, jwt, system, user, words*2)
}
