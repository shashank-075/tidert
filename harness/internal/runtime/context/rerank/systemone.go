// Package rerank holds the decision models tool search can ask to reorder its best candidates.
package rerank

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/tidert/tidert/harness/internal/runtime/context/index"
	"github.com/tidert/tidert/harness/internal/runtime/decision"
)

// SystemOne asks a decision model which of the candidates does what the search asks. One request per search: the search
// text is the state, the candidates are the options of one choice question, and the probabilities give the order.
type SystemOne struct {
	Model decision.Asker
}

// maxDescription bounds each candidate's description in the request; the first sentences say what a tool is for.
const maxDescription = 400

var instructions = []string{
	"The request is what an AI agent wants to do in a software product, written as a short search.",
	"Pick the tool that does what the request asks.",
}

// Rerank returns the candidates the model placed, most likely first.
func (s *SystemOne) Rerank(ctx context.Context, query string, candidates []index.RerankCandidate) ([]index.Ranked, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	criteria := make(map[string]*string, len(candidates))
	keyOf := make(map[string]string, len(candidates))
	for _, c := range candidates {
		key := c.Name
		if key == "" || keyOf[key] != "" {
			key = c.FQN
		}
		desc := clip(c.Description)
		criteria[key] = &desc
		keyOf[key] = c.FQN
	}
	answers, err := s.Model.Ask(ctx, "", map[string]string{"request": query}, map[string]decision.Question{
		"tool": {Type: decision.Choice, Instructions: instructions, Criteria: criteria},
	})
	if err != nil {
		return nil, fmt.Errorf("rerank: %w", err)
	}
	probs := answers["tool"].Probabilities
	if len(probs) == 0 {
		return nil, errors.New("rerank: the answer has no probabilities")
	}
	ranked := make([]index.Ranked, 0, len(probs))
	for key, p := range probs {
		if fqn, ok := keyOf[key]; ok {
			ranked = append(ranked, index.Ranked{FQN: fqn, Score: p})
		}
	}
	sort.SliceStable(ranked, func(a, b int) bool {
		if ranked[a].Score != ranked[b].Score {
			return ranked[a].Score > ranked[b].Score
		}
		return ranked[a].FQN < ranked[b].FQN
	})
	return ranked, nil
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > maxDescription {
		return string(r[:maxDescription-3]) + "..."
	}
	return s
}
