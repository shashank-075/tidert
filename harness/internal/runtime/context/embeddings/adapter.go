package embeddings

import (
	"context"
	"crypto/sha256"
	"github.com/tidert/tidert/runtime/pkg/harness/safego"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/runtime/pkg/harness/embeddings"
)

// Adapter is the semantic side of a tool index. Its vectors may arrive after the index is in use: until they do,
// SearchVector and EmbedQuery return nothing and the index ranks by keywords alone.
type Adapter struct {
	Index  *SemanticIndex
	Client EmbeddingClient

	ready atomic.Pointer[SemanticIndex]
	model string
	scope string
}

// QueryTimeout bounds how long a search waits for its query vector before it ranks by keywords instead.
var QueryTimeout = 2 * time.Second

func (a *Adapter) current() *SemanticIndex {
	if a == nil {
		return nil
	}
	if si := a.ready.Load(); si != nil {
		return si
	}
	return a.Index
}

func (a *Adapter) SearchVector(queryVec []float32, limit int) []index.SemanticHit {
	si := a.current()
	if si == nil {
		return nil
	}
	hits := si.Search(Vector(queryVec), limit)
	out := make([]index.SemanticHit, len(hits))
	for i, h := range hits {
		out[i] = index.SemanticHit{FQN: h.FQN, Score: h.Score}
	}
	return out
}

func (a *Adapter) EmbedQuery(query string) ([]float32, error) {
	if a == nil || a.Client == nil || a.current().Size() == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), QueryTimeout)
	defer cancel()
	var vecs []Vector
	var err error
	if me, ok := a.Client.(embeddings.ModelEmbedder); ok && a.model != "" {
		vecs, _, err = me.EmbedModel(ctx, a.model, embeddings.RoleQuery, []string{query})
	} else {
		vecs, err = a.Client.Embed(ctx, []string{query})
	}
	if err != nil {
		return nil, err
	}
	if len(vecs) == 0 {
		return nil, nil
	}
	return []float32(vecs[0]), nil
}

// Attach wires an already built semantic index into a tool index.
func Attach(idx *index.ToolIndex, semIdx *SemanticIndex, client EmbeddingClient) {
	if idx == nil {
		return
	}
	idx.Semantic = &Adapter{Index: semIdx, Client: client}
}

// AttachAsync gives a tool index a semantic side whose vectors are computed in the background, so building the
// index never waits for the embedding model. Vectors already computed for the same text are reused from a process
// cache. While the model is still downloading or loading, the computation is retried with a growing delay; the index
// ranks by keywords until it succeeds. A client that cannot embed with a named model (no ModelEmbedder) embeds with
// its own default model and no role.
//
// scope isolates the vector cache: vectors computed for one scope (an application) are never read for another, even
// for the same text.
func AttachAsync(idx *index.ToolIndex, client EmbeddingClient, model, scope string, log *slog.Logger) *Adapter {
	if idx == nil || client == nil || len(idx.Tools) == 0 {
		return nil
	}
	a := &Adapter{Client: client, model: model, scope: scope}
	idx.Semantic = a
	corpus := BuildCorpus(idx.Tools)
	safego.Go("toolsearch.semanticIndex", func() { a.build(corpus, log) })
	return a
}

// Retry delays of the background computation: the first attempt waits for nothing, the next ones back off up to
// RetryMax, so a model that downloads for minutes is picked up soon after, and one that never loads costs one call
// per RetryMax.
var (
	RetryMin = 5 * time.Second
	RetryMax = 10 * time.Minute
)

func (a *Adapter) build(corpus map[string]string, log *slog.Logger) {
	delay := RetryMin
	for attempt := 1; ; attempt++ {
		start := time.Now()
		si, err := a.vectors(corpus)
		if err == nil {
			a.ready.Store(si)
			if log != nil {
				log.Info("tool search: semantic index ready", "model", a.model, "tools", si.Size(),
					"ms", time.Since(start).Milliseconds(), "attempt", attempt)
			}
			return
		}
		if log != nil {
			log.Warn("tool search: semantic index not ready, ranking by keywords until it is",
				"model", a.model, "err", err.Error(), "retry_in", delay.String())
		}
		time.Sleep(delay)
		delay *= 2
		if delay > RetryMax {
			delay = RetryMax
		}
	}
}

func (a *Adapter) vectors(corpus map[string]string) (*SemanticIndex, error) {
	fqns := make([]string, 0, len(corpus))
	for fqn := range corpus {
		fqns = append(fqns, fqn)
	}
	vecs := make(map[string]Vector, len(fqns))
	var missing []string
	for _, fqn := range fqns {
		if v, ok := vectorCache.get(a.scope, a.model, corpus[fqn]); ok {
			vecs[fqn] = v
		} else {
			missing = append(missing, fqn)
		}
	}
	if len(missing) > 0 {
		texts := make([]string, len(missing))
		for i, fqn := range missing {
			texts[i] = corpus[fqn]
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		out, err := a.embedEach(ctx, texts)
		if err != nil {
			return nil, err
		}
		for i, fqn := range missing {
			Normalize(out[i]) // once, here: indexes share this vector and never change it
			vectorCache.put(a.scope, a.model, texts[i], out[i])
			vecs[fqn] = out[i]
		}
	}
	return embeddings.NewSemanticIndexOf(vecs), nil
}

// DocumentParallelism is how many tool texts are embedded at once while the index is built in the background.
var DocumentParallelism = 4

// embedEach embeds every text in its own request. A quantized model scales its activations over the whole batch, so
// a text embedded with others gets a slightly different vector (cosine 0.984 to 0.992 measured) than alone: one per
// request makes a tool's vector depend on its text only, which the vector cache relies on.
func (a *Adapter) embedEach(ctx context.Context, texts []string) ([]Vector, error) {
	out := make([]Vector, len(texts))
	errs := make(chan error, len(texts))
	sem := make(chan struct{}, max(1, DocumentParallelism))
	var wg sync.WaitGroup
	for i, text := range texts {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, text string) {
			defer safego.Recover("toolsearch.embedText")
			defer wg.Done()
			defer func() { <-sem }()
			var vecs []Vector
			var err error
			if me, ok := a.Client.(embeddings.ModelEmbedder); ok && a.model != "" {
				vecs, _, err = me.EmbedModel(ctx, a.model, embeddings.RoleDocument, []string{text})
			} else {
				vecs, err = a.Client.Embed(ctx, []string{text})
			}
			if err == nil && len(vecs) != 1 {
				err = errVectorCount
			}
			if err != nil {
				errs <- err
				return
			}
			out[i] = vecs[0]
		}(i, text)
	}
	wg.Wait()
	close(errs)
	if err := <-errs; err != nil {
		return nil, err
	}
	for _, v := range out {
		if len(v) == 0 {
			return nil, errVectorCount // a request that panicked left no vector: try the whole index again later
		}
	}
	return out, nil
}

type indexError string

func (e indexError) Error() string { return string(e) }

const errVectorCount = indexError("tool search: the embedding worker returned a different number of vectors")

// vectorCache keeps the tool vectors computed in this process, by scope (the application), model and text, so a
// rebuilt index of the same application (reloaded, another agent) reuses them instead of embedding again. A scope
// never reads another scope's entries.
var vectorCache = newTextVectors()

// VectorIdle is how long a vector no index was built with stays in memory: 327 tools take 1 MB, so an instance that
// saw thousands of applications must let go of those that left. An index in use holds its own vectors; only building
// it again after that time embeds its tools again, in the background.
var VectorIdle = 24 * time.Hour

const vectorSweepEvery = time.Minute

type vectorID [sha256.Size]byte

type textVectors struct {
	mu    sync.Mutex
	m     map[vectorID]*cachedVector
	swept time.Time
	now   func() time.Time
}

type cachedVector struct {
	vec  Vector
	used time.Time
}

func newTextVectors() *textVectors {
	return &textVectors{m: map[vectorID]*cachedVector{}, now: time.Now}
}

func vectorKey(scope, model, text string) vectorID {
	return sha256.Sum256([]byte(scope + "\x00" + model + "\x00" + text))
}

func (c *textVectors) get(scope, model, text string) (Vector, bool) {
	key := vectorKey(scope, model, text)
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[key]
	if !ok {
		return nil, false
	}
	v.used = c.now()
	return v.vec, true
}

func (c *textVectors) put(scope, model, text string, v Vector) {
	key := vectorKey(scope, model, text)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.m[key] = &cachedVector{vec: v, used: now}
	if now.Sub(c.swept) < vectorSweepEvery {
		return
	}
	c.swept = now
	for k, e := range c.m {
		if now.Sub(e.used) >= VectorIdle {
			delete(c.m, k)
		}
	}
}

func BuildCorpus(tools map[string]*index.IndexedTool) map[string]string {
	out := make(map[string]string, len(tools))
	for fqn, t := range tools {
		out[fqn] = corpusFor(t)
	}
	return out
}

// corpusFor is the text a tool is embedded as: its name in words, then its description, then its aliases and tags.
// Parameter names and descriptions are left out on purpose: on real agent searches they pulled the right tool from
// first place 58.6% of the time down to 46.9%, the long parameter text drowning what the tool is for.
func corpusFor(t *index.IndexedTool) string {
	if t == nil {
		return ""
	}
	name := strings.NewReplacer("_", " ", "-", " ", ".", " ").Replace(t.Action)
	if name == "" {
		name = t.FQN
	}
	text := name + ": " + t.Description
	if extra := append(append([]string{}, t.Aliases...), t.Tags...); len(extra) > 0 {
		text += " Also: " + strings.Join(extra, ", ") + "."
	}
	return text
}
