package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/bulkhead"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/ratelimit"
	"github.com/tidert/tidert/gateway/internal/server/apiutil"
)

type CountTokensHandler struct {
	Credentials *credentials.Repo
	Models      *models.Repo
	HTTP        *http.Client
	Bulkhead    *bulkhead.Bulkhead
	RPS         *ratelimit.Limiter
}

func NewCountTokensHandler(creds *credentials.Repo, mdl *models.Repo) *CountTokensHandler {
	return &CountTokensHandler{
		Credentials: creds,
		Models:      mdl,
		HTTP:        &http.Client{Timeout: 10 * time.Second},
		Bulkhead:    bulkhead.New(4, 3*time.Second),
		RPS:         ratelimit.New(5, 10),
	}
}

type countTokensRequest struct {
	Alias    string `json:"alias"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Text     string `json:"text"`
}

type countTokensResponse struct {
	Tokens int `json:"tokens"`
}

func (h *CountTokensHandler) CountTokens(w http.ResponseWriter, r *http.Request) {
	var req countTokensRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if req.Text == "" {
		writeJSON(w, http.StatusOK, countTokensResponse{Tokens: 0})
		return
	}
	if req.Alias == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "alias is required")
		return
	}

	if h.RPS != nil && !h.RPS.Allow("count_tokens") {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "count_tokens is rate limited to protect the shared upstream key")
		return
	}
	release, err := h.Bulkhead.Acquire(r.Context(), "count_tokens")
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "overloaded", "too many concurrent count_tokens requests")
		return
	}
	defer release()

	providerFallback := req.Provider
	catalogRealModelID := ""
	if h.Models != nil {
		m, merr := h.Models.Get(r.Context(), req.Alias)
		if merr == nil {
			providerFallback = m.ProviderSlug
			catalogRealModelID = m.RealModelID
		} else if apiutil.WriteIfUnavailable(w, merr) {
			return
		}
	}
	if providerFallback == "" {
		writeError(w, http.StatusNotFound, "no_credential", "no catalog entry or provider fallback for alias "+req.Alias)
		return
	}

	var resolved credentials.Resolved
	switch providerFallback {
	case "featherless", "moonshot":
		creds, lerr := h.Credentials.ListActiveForProvider(r.Context(), providerFallback)
		if apiutil.WriteIfUnavailable(w, lerr) {
			return
		}
		if lerr != nil || len(creds) == 0 {
			writeError(w, http.StatusNotFound, "no_credential", "no active credential for provider "+providerFallback)
			return
		}
		resolved = creds[0]
	default:
		r, rerr := h.Credentials.ResolveForProvider(r.Context(), req.Alias, providerFallback)
		if apiutil.WriteIfUnavailable(w, rerr) {
			return
		}
		if rerr != nil {
			writeError(w, http.StatusNotFound, "no_credential", rerr.Error())
			return
		}
		resolved = r
	}

	model := req.Model
	if model == "" {
		model = resolved.RealModelID
	}
	if model == "" {
		model = catalogRealModelID
	}

	var n int
	switch {
	case providerFallback == "featherless":
		n, err = h.countFeatherless(r.Context(), resolved, model, req.Text)
	case providerFallback == "moonshot":
		n, err = h.countMoonshot(r.Context(), resolved, model, req.Text)
	case resolved.Compat == "anthropic":
		n, err = h.countAnthropic(r.Context(), resolved, model, req.Text)
	case resolved.Compat == "gemini" || resolved.Compat == "google" || resolved.Compat == "google_gemini":
		n, err = h.countGemini(r.Context(), resolved, model, req.Text)
	default:
		writeError(w, http.StatusNotImplemented, "unsupported_compat", "no live count_tokens for compat "+resolved.Compat)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, countTokensResponse{Tokens: n})
}

func (h *CountTokensHandler) countAnthropic(ctx context.Context, cred credentials.Resolved, model, text string) (int, error) {
	base := cred.BaseURL
	if base == "" {
		base = "https://api.anthropic.com"
	}
	body, err := json.Marshal(map[string]any{
		"model":    model,
		"messages": []map[string]string{{"role": "user", "content": text}},
	})
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(base, "/")+"/v1/messages/count_tokens", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("content-type", "application/json")
	if cred.AuthType == "claude_code" {
		req.Header.Set("Authorization", "Bearer "+cred.APIKey)
		req.Header.Set("anthropic-beta", "oauth-2025-04-20,claude-code-20250219")
	} else {
		req.Header.Set("x-api-key", cred.APIKey)
	}
	req.Header.Set("anthropic-version", "2023-06-01")
	var out struct {
		InputTokens int `json:"input_tokens"`
	}
	if err := h.doJSON(req, &out); err != nil {
		return 0, err
	}
	return out.InputTokens, nil
}

func (h *CountTokensHandler) countGemini(ctx context.Context, cred credentials.Resolved, model, text string) (int, error) {
	base := cred.BaseURL
	if base == "" {
		base = "https://generativelanguage.googleapis.com"
	}
	body, err := json.Marshal(map[string]any{
		"contents": []map[string]any{{"parts": []map[string]string{{"text": text}}}},
	})
	if err != nil {
		return 0, err
	}
	endpoint := fmt.Sprintf("%s/v1beta/models/%s:countTokens?key=%s",
		strings.TrimRight(base, "/"), model, cred.APIKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("content-type", "application/json")
	var out struct {
		TotalTokens int `json:"totalTokens"`
	}
	if err := h.doJSON(req, &out); err != nil {
		return 0, err
	}
	return out.TotalTokens, nil
}

func (h *CountTokensHandler) countFeatherless(ctx context.Context, cred credentials.Resolved, model, text string) (int, error) {
	base := cred.BaseURL
	if base == "" {
		base = "https://api.featherless.ai/v1"
	}
	body, err := json.Marshal(map[string]any{
		"model": model,
		"text":  text,
	})
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(base, "/")+"/tokenize", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cred.APIKey)
	var out struct {
		Count int `json:"count"`
	}
	if err := h.doJSON(req, &out); err != nil {
		return 0, err
	}
	return out.Count, nil
}

func (h *CountTokensHandler) countMoonshot(ctx context.Context, cred credentials.Resolved, model, text string) (int, error) {
	base := cred.BaseURL
	if base == "" {
		base = "https://api.moonshot.ai/v1"
	}
	body, err := json.Marshal(map[string]any{
		"model":    model,
		"messages": []map[string]string{{"role": "user", "content": text}},
	})
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(base, "/")+"/tokenizers/estimate-token-count", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cred.APIKey)
	var out struct {
		Data struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"data"`
	}
	if err := h.doJSON(req, &out); err != nil {
		return 0, err
	}
	return out.Data.TotalTokens, nil
}

func (h *CountTokensHandler) doJSON(req *http.Request, out any) error {
	resp, err := h.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(b))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
