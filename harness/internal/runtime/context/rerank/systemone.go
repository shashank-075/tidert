// Package rerank holds the decision models tool search can ask to reorder its best candidates.
package rerank

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/tidert/tidert/harness/internal/runtime/context/index"
)

// SystemOne asks a decision model that speaks the System One protocol (TypeSafe's Jev, Cloudflare's Clef, or any
// compatible service) which of the candidates does what the search asks. One request per search: the search text is
// the state, the candidates are the options of one choice question, and the answer's probabilities give the order.
type SystemOne struct {
	// URL is the endpoint, for example https://api.typesafe.ai/v1/systemone.
	URL string
	// APIKey is sent as a bearer token. It is never logged nor returned in an error.
	APIKey string
	// Model names the decision model, for example jev-1.13.0.
	Model string
	// HTTP is the client used; nil uses http.DefaultClient. The caller's context bounds every request.
	HTTP *http.Client
}

// maxDescription bounds each candidate's description in the request; the first sentences say what a tool is for.
const maxDescription = 400

var instructions = []string{
	"The request is what an AI agent wants to do in a software product, written as a short search.",
	"Pick the tool that does what the request asks.",
}

type question struct {
	Type         string             `json:"type"`
	Instructions []string           `json:"instructions"`
	Criteria     map[string]*string `json:"criteria"`
}

type request struct {
	Model     string              `json:"model,omitempty"`
	State     map[string]string   `json:"state"`
	Questions map[string]question `json:"questions"`
}

type response struct {
	Answers map[string]struct {
		Probabilities map[string]float64 `json:"probabilities"`
	} `json:"answers"`
}

// Rerank returns the candidates the model placed, most likely first.
func (s *SystemOne) Rerank(ctx context.Context, query string, candidates []index.RerankCandidate) ([]index.Ranked, error) {
	if s == nil || s.URL == "" {
		return nil, errors.New("rerank: no decision model configured")
	}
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
	body, err := json.Marshal(request{
		Model:     s.Model,
		State:     map[string]string{"request": query},
		Questions: map[string]question{"tool": {Type: "choice", Instructions: instructions, Criteria: criteria}},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("content-type", "application/json")
	if s.APIKey != "" {
		req.Header.Set("authorization", "Bearer "+s.APIKey)
	}
	client := s.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rerank: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("rerank: read answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("rerank: the decision model answered HTTP %d", resp.StatusCode)
	}
	var out response
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("rerank: the answer is not JSON: %w", err)
	}
	probs := out.Answers["tool"].Probabilities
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
