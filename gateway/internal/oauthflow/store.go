package oauthflow

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/gateway/internal/safeurl"
)

const (
	CopilotClientID      = "Iv1.b507a08c87ecfe98"
	CopilotDeviceCodeURL = "https://github.com/login/device/code"
	CopilotTokenURL      = "https://github.com/login/oauth/access_token"
)

var copilotHeaders = map[string]string{
	"Accept":                "application/json",
	"Content-Type":          "application/json",
	"Editor-Version":        "vscode/1.99.3",
	"Editor-Plugin-Version": "copilot-chat/0.27.0",
	"User-Agent":            "GithubCopilot/1.270.0",
}

type Flow struct {
	State              string  `json:"state"`
	ProviderKind       string  `json:"provider_kind"`
	DeviceCode         string  `json:"-"`
	UserCode           string  `json:"user_code"`
	VerificationURI    string  `json:"verification_uri"`
	Interval           int     `json:"interval"`
	ExpiresAt          float64 `json:"-"`
	TargetProviderSlug string  `json:"-"`
	TargetLabel        string  `json:"-"`
	Status             string  `json:"status"`
	ErrorMsg           string  `json:"error,omitempty"`
	CredentialID       string  `json:"credential_id,omitempty"`
	TokenEndpoint      string  `json:"-"`
	ClientID           string  `json:"-"`
	CreatedAt          float64 `json:"-"`
}

func (f *Flow) Expired() bool {
	return float64(time.Now().Unix()) >= f.ExpiresAt
}

func (f *Flow) Public() map[string]any {
	expires := int64(f.ExpiresAt) - time.Now().Unix()
	if expires < 0 {
		expires = 0
	}
	var errVal any = nil
	if f.ErrorMsg != "" {
		errVal = f.ErrorMsg
	}
	var credVal any = nil
	if f.CredentialID != "" {
		credVal = f.CredentialID
	}
	return map[string]any{
		"state":            f.State,
		"user_code":        f.UserCode,
		"verification_uri": f.VerificationURI,
		"expires_in":       expires,
		"interval":         f.Interval,
		"status":           f.Status,
		"error":            errVal,
		"credential_id":    credVal,
	}
}

type PersistCallback func(ctx context.Context, flow *Flow, secret map[string]string) (string, error)

type Store struct {
	mu     sync.Mutex
	flows  map[string]*Flow
	client *http.Client
}

func NewStore() *Store {
	return &Store{
		flows:  make(map[string]*Flow),
		client: safeurl.NewClient(20*time.Second, true),
	}
}

func (s *Store) newState() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *Store) sweepExpired() {
	now := float64(time.Now().Unix())
	for k, f := range s.flows {
		if now > f.ExpiresAt+3600 {
			delete(s.flows, k)
		}
	}
}

func (s *Store) StartCopilot(ctx context.Context, providerSlug, label string) (*Flow, error) {
	body, _ := json.Marshal(map[string]string{"client_id": CopilotClientID, "scope": "read:user"})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, CopilotDeviceCodeURL, bytes.NewReader(body))
	for k, v := range copilotHeaders {
		req.Header.Set(k, v)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach %s: %w", CopilotDeviceCodeURL, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("github device-flow refused (HTTP %d): %s", resp.StatusCode, truncStr(string(raw), 200))
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("github device-flow: bad json: %w", err)
	}
	device := strOr(data["device_code"], "")
	user := strOr(data["user_code"], "")
	verify := strOr(data["verification_uri"], "https://github.com/login/device")
	interval := intOr(data["interval"], 5)
	expiresIn := intOr(data["expires_in"], 900)
	if device == "" || user == "" {
		return nil, fmt.Errorf("github device-flow returned empty codes: %v", data)
	}
	flow := &Flow{
		State:              s.newState(),
		ProviderKind:       "copilot",
		DeviceCode:         device,
		UserCode:           user,
		VerificationURI:    verify,
		Interval:           interval,
		ExpiresAt:          float64(time.Now().Unix() + int64(expiresIn)),
		TargetProviderSlug: providerSlug,
		TargetLabel:        label,
		Status:             "pending",
		TokenEndpoint:      CopilotTokenURL,
		ClientID:           CopilotClientID,
		CreatedAt:          float64(time.Now().Unix()),
	}
	s.mu.Lock()
	s.sweepExpired()
	s.flows[flow.State] = flow
	s.mu.Unlock()
	return flow, nil
}

type OAuth2StartParams struct {
	DeviceCodeURL string
	TokenEndpoint string
	ClientID      string
	Scope         string
	ProviderSlug  string
	Label         string
}

func (s *Store) StartOAuth2(ctx context.Context, p OAuth2StartParams) (*Flow, error) {
	if err := safeurl.ValidateEndpoint(p.DeviceCodeURL, true); err != nil {
		return nil, fmt.Errorf("invalid device_code_url: %w", err)
	}
	if err := safeurl.ValidateEndpoint(p.TokenEndpoint, true); err != nil {
		return nil, fmt.Errorf("invalid token_endpoint: %w", err)
	}
	form := url.Values{}
	form.Set("client_id", p.ClientID)
	form.Set("scope", p.Scope)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, p.DeviceCodeURL, strings.NewReader(form.Encode()))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach %s: %w", p.DeviceCodeURL, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("device-code endpoint refused (HTTP %d): %s", resp.StatusCode, truncStr(string(raw), 200))
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	verify := strOr(data["verification_uri"], strOr(data["verification_url"], ""))
	device := strOr(data["device_code"], "")
	user := strOr(data["user_code"], "")
	interval := intOr(data["interval"], 5)
	expiresIn := intOr(data["expires_in"], 900)
	if device == "" || user == "" {
		return nil, fmt.Errorf("device-code returned empty codes: %v", data)
	}
	flow := &Flow{
		State:              s.newState(),
		ProviderKind:       "oauth2",
		DeviceCode:         device,
		UserCode:           user,
		VerificationURI:    verify,
		Interval:           interval,
		ExpiresAt:          float64(time.Now().Unix() + int64(expiresIn)),
		TargetProviderSlug: p.ProviderSlug,
		TargetLabel:        p.Label,
		Status:             "pending",
		TokenEndpoint:      p.TokenEndpoint,
		ClientID:           p.ClientID,
		CreatedAt:          float64(time.Now().Unix()),
	}
	s.mu.Lock()
	s.sweepExpired()
	s.flows[flow.State] = flow
	s.mu.Unlock()
	return flow, nil
}

func (s *Store) Get(state string) *Flow {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.flows[state]
	if !ok {
		return nil
	}
	if f.Expired() && f.Status == "pending" {
		f.Status = "expired"
		f.ErrorMsg = "Device code expired before user authorized"
	}
	return f
}

func (s *Store) Poll(ctx context.Context, state string, onSuccess PersistCallback) (*Flow, error) {
	flow := s.Get(state)
	if flow == nil {
		return nil, fmt.Errorf("flow_not_found: %s", state)
	}
	if flow.Status != "pending" {
		return flow, nil
	}
	body, _ := json.Marshal(map[string]string{
		"client_id":   flow.ClientID,
		"device_code": flow.DeviceCode,
		"grant_type":  "urn:ietf:params:oauth:grant-type:device_code",
	})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, flow.TokenEndpoint, bytes.NewReader(body))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	if flow.ProviderKind == "copilot" {
		for k, v := range copilotHeaders {
			req.Header.Set(k, v)
		}
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return flow, nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return flow, nil
	}
	if at, ok := data["access_token"]; ok {
		accessToken := strOr(at, "")
		flow.Status = "connected"
		var secret map[string]string
		if flow.ProviderKind == "copilot" {
			secret = map[string]string{
				"oauth_token":        accessToken,
				"api_key":            "",
				"api_key_expires_at": "0",
			}
		} else {
			expiresIn := intOr(data["expires_in"], 0)
			secret = map[string]string{
				"access_token":   accessToken,
				"refresh_token":  strOr(data["refresh_token"], ""),
				"expires_at":     fmt.Sprintf("%d", time.Now().Unix()+int64(expiresIn)),
				"token_endpoint": flow.TokenEndpoint,
				"client_id":      flow.ClientID,
			}
		}
		if onSuccess != nil {
			credID, perr := onSuccess(ctx, flow, secret)
			if perr != nil {
				flow.Status = "error"
				flow.ErrorMsg = "Auth succeeded but persisting credential failed: " + perr.Error()
			} else {
				flow.CredentialID = credID
			}
		}
		return flow, nil
	}
	errStr := strOr(data["error"], "")
	switch errStr {
	case "authorization_pending":
		return flow, nil
	case "slow_down":
		if flow.Interval < 10 {
			flow.Interval = 10
		}
		return flow, nil
	case "expired_token", "expired_token_request":
		flow.Status = "expired"
		flow.ErrorMsg = "Device code expired before user authorized"
		return flow, nil
	case "access_denied", "incorrect_device_code", "incorrect_client_credentials":
		flow.Status = "error"
		flow.ErrorMsg = errStr + ": " + strOr(data["error_description"], "")
		return flow, nil
	}
	return flow, nil
}

func (s *Store) Forget(state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.flows, state)
}

func strOr(v any, def string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return def
}

func intOr(v any, def int) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case string:
		var i int
		_, err := fmt.Sscanf(n, "%d", &i)
		if err == nil {
			return i
		}
	}
	return def
}

func truncStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}
