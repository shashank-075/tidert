// Package systemone forwards decisions to any service that speaks the System One protocol (TypeSafe's Jev, or
// another compatible endpoint): the request carries a model, a state and questions, the answer carries answers and
// token usage. A provider row with compat "systemone" and its base_url (for example https://api.typesafe.ai) routes
// /v1/decisions for its models here.
package systemone

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/modal"
)

type Provider struct {
	HTTP *http.Client
}

func New() *Provider {
	return &Provider{HTTP: &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}, Timeout: 60 * time.Second}}
}

// endpoint is the provider's base URL with the System One path added when the row gives only the host. A base URL
// that has a path is the endpoint itself: Cloudflare Workers AI serves a System One model at
// /client/v4/accounts/<account>/ai/run/@cf/cloudflare/clef.
func endpoint(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if u, err := url.Parse(base); err == nil && u.Path != "" {
		return base
	}
	return base + "/v1/systemone"
}

// decision is the System One answer: at the top level, or inside Cloudflare's envelope ({"success": true, "result": {...}}).
type decision struct {
	Model   string          `json:"model"`
	Answers json.RawMessage `json:"answers"`
	Usage   struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

func (p *Provider) Decide(ctx context.Context, model, apiKey string, req modal.DecideRequest) (*modal.DecideResponse, error) {
	if len(req.State) == 0 || len(req.Questions) == 0 {
		return nil, fmt.Errorf("systemone: a decision needs a state and questions")
	}
	if strings.TrimSpace(req.BaseURL) == "" {
		return nil, fmt.Errorf("systemone: the provider has no base_url")
	}
	body := map[string]any{"model": model, "state": req.State, "questions": req.Questions}
	if len(req.Images) > 0 {
		body["images"] = req.Images
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint(req.BaseURL), bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("content-type", "application/json")
	if apiKey != "" {
		hreq.Header.Set("authorization", "Bearer "+apiKey)
	}
	resp, err := p.HTTP.Do(hreq)
	if err != nil {
		return nil, fmt.Errorf("systemone: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("systemone: read answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &upstreamError{status: resp.StatusCode, body: strings.TrimSpace(string(raw))}
	}
	var res struct {
		decision
		Result *decision `json:"result"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("systemone: the answer is not JSON: %w", err)
	}
	if (len(res.Answers) == 0 || string(res.Answers) == "null") && res.Result != nil {
		res.decision = *res.Result
	}
	if len(res.Answers) == 0 || string(res.Answers) == "null" {
		return nil, fmt.Errorf("systemone: the answer has no answers")
	}
	return &modal.DecideResponse{Model: res.Model, Answers: res.Answers, InputTokens: res.Usage.InputTokens, OutputTokens: res.Usage.OutputTokens}, nil
}

// upstreamError is a non-2xx answer: the gateway forwards a 4xx as it came and masks a 5xx behind a 502.
type upstreamError struct {
	status int
	body   string
}

func (e *upstreamError) Error() string {
	return fmt.Sprintf("systemone upstream %s: %s", http.StatusText(e.status), e.body)
}

func (e *upstreamError) UpstreamStatus() int  { return e.status }
func (e *upstreamError) UpstreamBody() string { return e.body }

var _ modal.UpstreamError = (*upstreamError)(nil)
var _ modal.DecisionProvider = (*Provider)(nil)
