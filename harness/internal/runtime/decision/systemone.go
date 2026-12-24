// Package decision asks decision models: small models that answer typed questions with probabilities instead of prose.
package decision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/tidert/tidert/runtime/pkg/harness/llm"
)

// Question is one typed question of a request.
type Question struct {
	Type         string             `json:"type"`
	Instructions []string           `json:"instructions"`
	Criteria     map[string]*string `json:"criteria,omitempty"`
}

// The question types the runtime uses.
const (
	// YesNo is answered by the probability of a yes.
	YesNo = "noul"
	// Choice is answered by a probability for each of its criteria.
	Choice = "choice"
)

// Answer is the model's answer to one question. Yes is nil unless the question was a YesNo.
type Answer struct {
	Yes           *float64           `json:"noul"`
	Probabilities map[string]float64 `json:"probabilities"`
}

// Asker answers questions about a state.
type Asker interface {
	Ask(ctx context.Context, model string, state any, questions map[string]Question) (map[string]Answer, error)
}

// SystemOne is a service that speaks the System One protocol: TypeSafe's Jev, Cloudflare's Clef, a TideRT gateway's
// /v1/decisions, or any compatible one.
type SystemOne struct {
	// URL is the endpoint, for example https://api.typesafe.ai/v1/systemone.
	URL string
	// APIKey is sent as a bearer token. It is never logged nor returned in an error.
	APIKey string
	// UserToken sends the token of the user the turn runs for, when the context has one, instead of APIKey.
	UserToken bool
	// AppNamespace goes in front of the app's name, as on the model calls sent through the gateway.
	AppNamespace string
	// Role says what the runtime asks the model for, for example tool_search.
	Role string
	// Model names the decision model used when a request names none, for example jev-1.13.0.
	Model string
	// HTTP is the client used; nil uses http.DefaultClient. The caller's context bounds every request.
	HTTP *http.Client
}

// bearer is what the request is authorized with. The user's token is renewed first: a long turn can outlive it.
func (s *SystemOne) bearer(ctx context.Context) string {
	if s.UserToken {
		if token := llm.FreshJWT(llm.UserJWTFromContext(ctx)); token != "" {
			return token
		}
	}
	return s.APIKey
}

// maxAnswerBytes bounds what is read of an answer; a real one is a few hundred bytes.
const maxAnswerBytes = 1 << 20

// Ask sends every question in one request. An error never carries the key nor the service's own text.
func (s *SystemOne) Ask(ctx context.Context, model string, state any, questions map[string]Question) (map[string]Answer, error) {
	if s == nil || s.URL == "" {
		return nil, errors.New("no decision model is configured")
	}
	if model == "" {
		model = s.Model
	}
	body, err := json.Marshal(struct {
		Model     string              `json:"model,omitempty"`
		State     any                 `json:"state"`
		Questions map[string]Question `json:"questions"`
	}{model, state, questions})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("content-type", "application/json")
	if key := s.bearer(ctx); key != "" {
		req.Header.Set("authorization", "Bearer "+key)
	}
	s.nameCaller(ctx, req.Header)
	client := s.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the decision model did not answer: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes))
	if err != nil {
		return nil, fmt.Errorf("the decision model's answer was cut: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the decision model answered HTTP %d", resp.StatusCode)
	}
	var out struct {
		Answers map[string]Answer `json:"answers"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("the decision model's answer is not JSON: %w", err)
	}
	return out.Answers, nil
}
