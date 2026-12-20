package tokencount

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type GatewayCounter struct {
	HTTP *http.Client
}

func NewGatewayCounter(hc *http.Client) *GatewayCounter {
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	return &GatewayCounter{HTTP: hc}
}

type gatewayCountRequest struct {
	Alias    string `json:"alias"`
	Provider string `json:"provider"`
	Text     string `json:"text"`
}

type gatewayCountResponse struct {
	Tokens int `json:"tokens"`
}

func (g *GatewayCounter) CountEach(ctx context.Context, texts []string, provider, model, gatewayURL, userJWT string) ([]int, error) {
	out := make([]int, len(texts))
	for i, t := range texts {
		if t == "" {
			continue
		}
		n, err := g.countOne(ctx, t, provider, model, gatewayURL, userJWT)
		if err != nil {
			return nil, err
		}
		out[i] = n
	}
	return out, nil
}

func (g *GatewayCounter) countOne(ctx context.Context, text, provider, model, gatewayURL, userJWT string) (int, error) {
	if gatewayURL == "" {
		return 0, fmt.Errorf("tokencount: gateway count_tokens needs a gateway url")
	}
	if userJWT == "" {
		return 0, fmt.Errorf("tokencount: gateway count_tokens needs a user jwt")
	}
	body, err := json.Marshal(gatewayCountRequest{Alias: model, Provider: provider, Text: text})
	if err != nil {
		return 0, err
	}
	// The configured address may already end with /v1, as an OpenAI-compatible base URL does.
	endpoint := strings.TrimSuffix(strings.TrimRight(gatewayURL, "/"), "/v1") + "/v1/count_tokens"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("authorization", "Bearer "+userJWT)
	resp, err := g.HTTP.Do(req)
	if err != nil {
		return 0, fmt.Errorf("tokencount: gateway count_tokens: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return 0, fmt.Errorf("tokencount: gateway count_tokens: HTTP %d: %s", resp.StatusCode, string(b))
	}
	var out gatewayCountResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return 0, err
	}
	return out.Tokens, nil
}
