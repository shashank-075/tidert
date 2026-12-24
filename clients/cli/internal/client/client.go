package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const DefaultTimeout = 30 * time.Second

type Options struct {
	BaseURL string

	BearerToken string

	UserID string

	HTTPClient *http.Client
}

type Client struct {
	baseURL    *url.URL
	userID     string
	httpClient *http.Client

	mu     sync.Mutex
	bearer string
}

func isLoopbackEndpointHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.Unmap().IsLoopback()
	}
	return false
}

func ValidateTransportURL(u *url.URL) error {
	if u == nil || u.Scheme == "" || u.Host == "" {
		return errors.New("client: BaseURL must be absolute")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("client: unsupported BaseURL scheme %q", u.Scheme)
	}
	if scheme == "http" && !isLoopbackEndpointHost(u.Hostname()) && os.Getenv("TIDE_INSECURE_HTTP") != "1" {
		return fmt.Errorf("client: refusing cleartext http:// for remote host %q (use https:// or set TIDE_INSECURE_HTTP=1)", u.Hostname())
	}
	return nil
}

func New(opts Options) (*Client, error) {
	if opts.BaseURL == "" {
		return nil, errors.New("client: BaseURL required (try client.Discover())")
	}
	u, err := url.Parse(opts.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("client: invalid BaseURL %q: %w", opts.BaseURL, err)
	}
	if u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("client: BaseURL must be absolute, got %q", opts.BaseURL)
	}
	if err := ValidateTransportURL(u); err != nil {
		return nil, err
	}
	httpC := opts.HTTPClient
	if httpC == nil {
		httpC = &http.Client{Timeout: DefaultTimeout}
	}
	return &Client{
		baseURL:    u,
		bearer:     opts.BearerToken,
		userID:     opts.UserID,
		httpClient: httpC,
	}, nil
}

func (c *Client) BaseURL() string {
	return c.baseURL.String()
}

func (c *Client) BearerToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bearer
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	u := *c.baseURL
	u.Path = strings.TrimRight(u.Path, "/") + path
	if query != nil {
		u.RawQuery = query.Encode()
	}

	var reqBody io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("client: marshal body: %w", err)
		}
		reqBody = bytes.NewReader(buf)
	}

	req, err := http.NewRequestWithContext(ctx, method, u.String(), reqBody)
	if err != nil {
		return fmt.Errorf("client: new request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok := c.BearerToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if c.userID != "" {
		req.Header.Set("X-User-ID", c.userID)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("client: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return fmt.Errorf("client: read body: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		apiErr := &APIError{StatusCode: resp.StatusCode}
		if jerr := json.Unmarshal(respBody, apiErr); jerr != nil {
			apiErr.Message = strings.TrimSpace(string(respBody))
		}
		if apiErr.Code == "" && apiErr.Message == "" {
			apiErr.Message = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return apiErr
	}

	if out != nil && len(respBody) > 0 {
		if err := json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("client: decode response: %w", err)
		}
	}
	return nil
}

func (c *Client) Ping(ctx context.Context) error {
	u := *c.baseURL
	u.Path = strings.TrimRight(u.Path, "/") + "/health"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("client: health %d", resp.StatusCode)
	}
	var health struct {
		Service string `json:"service"`
	}
	if json.Unmarshal(raw, &health) != nil || health.Service != "tided" {
		return fmt.Errorf("client: %s answers, but it is not a TideRT daemon", c.baseURL.Host)
	}
	return nil
}
