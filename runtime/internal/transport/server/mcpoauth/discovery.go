package mcpoauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"github.com/tidert/tidert/runtime/internal/platform/safehttp"
)

type authServerMetadata struct {
	Issuer                        string   `json:"issuer"`
	AuthorizationEndpoint         string   `json:"authorization_endpoint"`
	TokenEndpoint                 string   `json:"token_endpoint"`
	RegistrationEndpoint          string   `json:"registration_endpoint"`
	RevocationEndpoint            string   `json:"revocation_endpoint"`
	CodeChallengeMethodsSupported []string `json:"code_challenge_methods_supported"`
	ScopesSupported               []string `json:"scopes_supported"`
	TokenEndpointAuthMethods      []string `json:"token_endpoint_auth_methods_supported"`
}

func (m authServerMetadata) supportsS256() bool {
	for _, x := range m.CodeChallengeMethodsSupported {
		if strings.EqualFold(x, "S256") {
			return true
		}
	}
	return false
}

type protectedResourceMetadata struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

type discoveredAuth struct {
	meta           authServerMetadata
	resourceScopes []string
	resource       string
}

var wwwAuthResourceRe = regexp.MustCompile(`(?i)resource_metadata\s*=\s*"([^"]+)"`)

func oauthEndpointSecure(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	host := strings.Trim(u.Hostname(), "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func parseWWWAuthenticate(header string) string {
	if m := wwwAuthResourceRe.FindStringSubmatch(header); m != nil {
		return m[1]
	}
	return ""
}

type discoverer struct {
	client *http.Client
	ttl    time.Duration
	mu     sync.Mutex
	cache  map[string]discoCacheEntry
	asking singleflight.Group
}

type discoCacheEntry struct {
	auth discoveredAuth
	at   time.Time
}

// guardedClient reaches the addresses an MCP server gives, which on a shared daemon must not lead to its private network.
func guardedClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: safehttp.DialContext(), TLSHandshakeTimeout: 10 * time.Second}}
}

func newDiscoverer() *discoverer {
	return &discoverer{
		client: guardedClient(15 * time.Second),
		ttl:    time.Hour,
		cache:  map[string]discoCacheEntry{},
	}
}

// discover asks a server once how its users sign in. Past the ttl it asks again without making the call wait, and what
// was known stands if the server does not answer.
func (d *discoverer) discover(ctx context.Context, serverURL string) (discoveredAuth, error) {
	d.mu.Lock()
	e, known := d.cache[serverURL]
	d.mu.Unlock()
	if known && time.Since(e.at) < d.ttl {
		return e.auth, nil
	}
	answer := d.asking.DoChan(serverURL, func() (auth any, err error) {
		defer safego.RecoverErr("mcpoauth.discover", &err)
		return d.ask(context.WithoutCancel(ctx), serverURL)
	})
	if known {
		return e.auth, nil
	}
	select {
	case r := <-answer:
		auth, _ := r.Val.(discoveredAuth)
		return auth, r.Err
	case <-ctx.Done():
		return discoveredAuth{}, ctx.Err()
	}
}

func (d *discoverer) ask(ctx context.Context, serverURL string) (discoveredAuth, error) {
	prm, prmURL := d.protectedResource(ctx, serverURL)
	issuer := ""
	var resourceScopes []string
	resource := ""
	if prm != nil {
		resourceScopes = prm.ScopesSupported
		resource = strings.TrimSpace(prm.Resource)
		if len(prm.AuthorizationServers) > 0 {
			issuer = strings.TrimSpace(prm.AuthorizationServers[0])
		}
	}
	if resource == "" {
		resource = serverURL
	}
	if issuer == "" {
		issuer = originOf(serverURL)
	}
	if issuer == "" {
		return discoveredAuth{}, fmt.Errorf("mcpoauth: no authorization server discoverable for %q (prm=%q)", serverURL, prmURL)
	}

	meta, err := d.authServer(ctx, issuer)
	if err != nil {
		return discoveredAuth{}, err
	}
	if meta.Issuer == "" {
		meta.Issuer = issuer
	} else if strings.TrimRight(meta.Issuer, "/") != strings.TrimRight(issuer, "/") {
		return discoveredAuth{}, fmt.Errorf("mcpoauth: issuer mismatch: expected %q, got %q", issuer, meta.Issuer)
	}
	for _, ep := range []string{meta.AuthorizationEndpoint, meta.TokenEndpoint, meta.RegistrationEndpoint, meta.RevocationEndpoint} {
		if ep != "" && !oauthEndpointSecure(ep) {
			return discoveredAuth{}, fmt.Errorf("mcpoauth: insecure OAuth endpoint %q", ep)
		}
	}
	out := discoveredAuth{meta: meta, resourceScopes: resourceScopes, resource: resource}

	d.mu.Lock()
	d.cache[serverURL] = discoCacheEntry{auth: out, at: time.Now()}
	d.mu.Unlock()
	return out, nil
}

func (d *discoverer) protectedResource(ctx context.Context, serverURL string) (*protectedResourceMetadata, string) {
	if rmURL := d.probeResourceMetadataURL(ctx, serverURL); rmURL != "" {
		if prm := d.fetchPRM(ctx, rmURL); prm != nil {
			return prm, rmURL
		}
	}
	for _, u := range wellKnownURLs(serverURL, "oauth-protected-resource") {
		if prm := d.fetchPRM(ctx, u); prm != nil {
			return prm, u
		}
	}
	return nil, ""
}

func (d *discoverer) probeResourceMetadataURL(ctx context.Context, serverURL string) string {
	body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL, body)
	if err != nil {
		return ""
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := d.client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusUnauthorized {
		return parseWWWAuthenticate(resp.Header.Get("WWW-Authenticate"))
	}
	return ""
}

func (d *discoverer) fetchPRM(ctx context.Context, u string) *protectedResourceMetadata {
	var prm protectedResourceMetadata
	if err := d.getJSON(ctx, u, &prm); err != nil {
		return nil
	}
	if len(prm.AuthorizationServers) == 0 && prm.Resource == "" {
		return nil
	}
	return &prm
}

func (d *discoverer) authServer(ctx context.Context, issuer string) (authServerMetadata, error) {
	var firstErr error
	for _, suffix := range []string{"oauth-authorization-server", "openid-configuration"} {
		for _, u := range wellKnownURLs(issuer, suffix) {
			var meta authServerMetadata
			if err := d.getJSON(ctx, u, &meta); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if meta.AuthorizationEndpoint != "" && meta.TokenEndpoint != "" {
				return meta, nil
			}
		}
	}
	if firstErr == nil {
		firstErr = fmt.Errorf("mcpoauth: authorization server %q exposes no usable metadata", issuer)
	}
	return authServerMetadata{}, firstErr
}

func (d *discoverer) getJSON(ctx context.Context, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("mcpoauth: GET %s: status %d", u, resp.StatusCode)
	}
	return json.Unmarshal(raw, out)
}

func wellKnownURLs(raw, suffix string) []string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil
	}
	var out []string
	if p := strings.TrimSuffix(u.Path, "/"); p != "" {
		out = append(out, fmt.Sprintf("%s://%s/.well-known/%s%s", u.Scheme, u.Host, suffix, p))
	}
	out = append(out, fmt.Sprintf("%s://%s/.well-known/%s", u.Scheme, u.Host, suffix))
	return out
}

func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
