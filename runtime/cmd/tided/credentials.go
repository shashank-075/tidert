package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// credentials hands the runner a fresh runtime token for the user a replay
// runs as. An application whose tools need the user's own short-lived token
// serves its credentials at a URL: each call gives the runtime a new one and
// returns the runtime token, so the runner asks again before either expires.
type credentials struct {
	url, key, agent string
	http            *http.Client
	now             func() time.Time

	mu    sync.Mutex
	token string
	until time.Time
	every time.Duration
}

func newCredentials(url, key, agent string) *credentials {
	return &credentials{url: url, key: key, agent: agent, http: &http.Client{Timeout: 30 * time.Second}, now: time.Now}
}

// Token returns the current token, renewed when it is near its end.
func (c *credentials) Token() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && c.now().Before(c.until) {
		return c.token, nil
	}
	return c.renewLocked()
}

func (c *credentials) renewLocked() (string, error) {
	body, _ := json.Marshal(map[string]string{"agent": c.agent})
	req, err := http.NewRequest(http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("credentials: %w", err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		return "", fmt.Errorf("credentials: %d %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Token     string `json:"token"`
		ExpiresIn int    `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Token == "" {
		return "", errors.New("credentials: the answer holds no token")
	}
	life := time.Duration(out.ExpiresIn) * time.Second
	if life <= 0 {
		life = time.Minute
	}
	c.token = out.Token
	c.every = life * 3 / 4
	c.until = c.now().Add(c.every)
	return c.token, nil
}

// Keep renews the credentials on their own clock until ctx ends, so they stay
// valid through a long turn whose events stream holds one request open.
func (c *credentials) Keep(ctx context.Context, errs func(error)) {
	for {
		c.mu.Lock()
		wait := c.every
		c.mu.Unlock()
		if wait <= 0 {
			wait = time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		c.mu.Lock()
		_, err := c.renewLocked()
		c.mu.Unlock()
		if err != nil && errs != nil {
			errs(err)
		}
	}
}
