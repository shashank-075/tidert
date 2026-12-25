package index

import (
	"context"
	"fmt"
	"time"
)

// RerankCandidate is one tool the decision model may choose, as the agent would read it.
type RerankCandidate struct {
	FQN         string
	Name        string
	Description string
}

// Ranked is a tool the decision model placed, with how sure it is (0..1).
type Ranked struct {
	FQN   string
	Score float64
}

// Reranker reorders the best candidates of a search with a decision model. It is optional and off unless the
// operator configures one: it sends the query and the candidates' names and descriptions to that model.
type Reranker interface {
	Rerank(ctx context.Context, query string, candidates []RerankCandidate) ([]Ranked, error)
}

// SearchInfo says how a search was ranked, for the trace.
type SearchInfo struct {
	// Ranking is "semantic", "keyword" or "decision" (a decision model reordered the semantic or keyword ranking), or
	// "stopped" when the search was not run (tool_focus.max_idle_searches).
	Ranking string
	// Decision is "", "ok", "timeout" or "error": what the decision model did, when one is configured.
	Decision   string
	DecisionMs int64
}

// Defaults of the decision step, used when the index leaves them at zero.
const (
	DefaultRerankCandidates = 20
	DefaultRerankTimeout    = 2 * time.Second
)

// rerank lets the decision model reorder the first candidates of out. On any failure, or past the timeout, out keeps
// the local order: a search never fails nor waits longer because the decision model is slow or down.
func (i *ToolIndex) rerank(ctx context.Context, query string, out []SearchResult, info *SearchInfo) []SearchResult {
	if i.Reranker == nil || len(out) < 2 {
		return out
	}
	n := i.RerankCandidates
	if n <= 0 {
		n = DefaultRerankCandidates
	}
	if n > len(out) {
		n = len(out)
	}
	timeout := i.RerankTimeout
	if timeout <= 0 {
		timeout = DefaultRerankTimeout
	}
	candidates := make([]RerankCandidate, n)
	byFQN := make(map[string]SearchResult, n)
	for k := 0; k < n; k++ {
		t := out[k].Tool
		candidates[k] = RerankCandidate{FQN: t.FQN, Name: t.Action, Description: t.Description}
		byFQN[t.FQN] = out[k]
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	ranked, err := i.safeRerank(ctx, query, candidates)
	info.DecisionMs = time.Since(start).Milliseconds()
	switch {
	case ctx.Err() != nil:
		info.Decision = "timeout"
		return out
	case err != nil || len(ranked) == 0:
		info.Decision = "error"
		return out
	}

	reordered := make([]SearchResult, 0, len(out))
	placed := make(map[string]bool, n)
	for _, r := range ranked {
		res, ok := byFQN[r.FQN]
		if !ok || placed[r.FQN] {
			continue // the model may only reorder the candidates it was given
		}
		placed[r.FQN] = true
		res.Score = int(r.Score*100 + 0.5)
		res.Match = "decision"
		reordered = append(reordered, res)
	}
	for k := 0; k < n; k++ {
		if !placed[out[k].Tool.FQN] {
			reordered = append(reordered, out[k])
		}
	}
	reordered = append(reordered, out[n:]...)
	info.Decision = "ok"
	info.Ranking = "decision"
	return reordered
}

// safeRerank calls the decision model and turns a panic in it into an error: a faulty decision step never takes the
// search, the tool call or the turn down with it.
func (i *ToolIndex) safeRerank(ctx context.Context, query string, candidates []RerankCandidate) (ranked []Ranked, err error) {
	defer func() {
		if r := recover(); r != nil {
			ranked, err = nil, fmt.Errorf("decision model panicked: %v", r)
		}
	}()
	return i.Reranker.Rerank(ctx, query, candidates)
}
