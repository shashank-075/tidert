package background

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/tidert/tidert/gateway/internal/categories"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/routehealth"
	"github.com/tidert/tidert/gateway/internal/safego"
)

// probeInterval mirrors Python route_prober: every ~60 s walk every active
// credential, send a cheap `GET /models` probe, and feed the result into
// the route-health store. The dispatcher then routes around any credential
// the probe flagged as broken (401 invalid key, 402 out of credit, 5xx).
const probeInterval = 60 * time.Second

// blockedReprobeInterval is the FAST-LANE cadence: any credential that's
// currently blocked (after a 429 / 5xx / auth failure) is reprobed every
// 5 s instead of waiting up to 60 s. This shortens recovery time on free
// tiers where the rate-limit window often opens in 10-30 s. Auto-clear
// of expired blocks (BlockedUntil < now) also happens on this ticker so
// the picker re-eligible them at exactly the wall-clock cutoff.
const blockedReprobeInterval = 5 * time.Second

// RunRouteProber kicks off a background goroutine that probes the upstream
// reachability + auth of every active credential at probeInterval cadence.
// Returns immediately; the goroutine exits when ctx is cancelled.
//
// The probe is intentionally lightweight (HTTP GET /models on the
// provider's API) so the loop doesn't burn quota; for providers without
// a /models surface (Bedrock SigV4, Vertex SA JSON) we skip and rely on
// dispatch-path feedback to populate health.
func RunRouteProber(
	ctx context.Context,
	pool *db.Pool,
	cipher *credentials.Cipher,
	health *routehealth.Store,
	policyFor func(category string) categories.Policy,
) {
	if policyFor == nil {
		policyFor = func(string) categories.Policy { return categories.DefaultPolicy }
	}
	if pool == nil || cipher == nil || health == nil {
		return
	}
	safego.GoForever(ctx, "route_prober", func() {
		fullTicker := time.NewTicker(probeInterval)
		defer fullTicker.Stop()
		blockedTicker := time.NewTicker(blockedReprobeInterval)
		defer blockedTicker.Stop()
		// First pass immediately so freshly-booted gateways have signal.
		probeAll(ctx, pool, cipher, health, policyFor)
		for {
			select {
			case <-ctx.Done():
				return
			case <-fullTicker.C:
				probeAll(ctx, pool, cipher, health, policyFor)
			case <-blockedTicker.C:
				probeBlocked(ctx, pool, cipher, health, policyFor)
			}
		}
	})
}

// probeBlocked is the fast-lane sweep. Walks only credentials currently
// in the routehealth Store with Blocked=true. For each:
//   - If BlockedUntil <= now, call Store.Reset() so the picker
//     re-eligibles it immediately (no need to wait for the next
//     full probe pass).
//   - Otherwise, send a cheap probe to verify recovery; if the upstream
//     answers 200, the next dispatch will succeed and lift the block
//     naturally.
//
// Cheap: typically 0-5 credentials are blocked at any given time, so
// this runs in <100 ms even at 5 s cadence. Worst-case all 50 free
// creds are 429-blocked simultaneously — still ~2-3 s total.
func probeBlocked(ctx context.Context, pool *db.Pool, cipher *credentials.Cipher, health *routehealth.Store, policyFor func(string) categories.Policy) {
	now := time.Now()
	all := health.All()
	if len(all) == 0 {
		return
	}
	blockedIDs := make([]string, 0, 8)
	for credID, h := range all {
		if !h.Blocked {
			continue
		}
		// Block expired? Clear immediately so picker re-eligibles.
		if !h.BlockedUntil.IsZero() && now.After(h.BlockedUntil) {
			health.Reset(credID)
			continue
		}
		blockedIDs = append(blockedIDs, credID)
	}
	if len(blockedIDs) == 0 {
		return
	}
	// Re-probe only the blocked ones. Use the same probeAll path but
	// constrained by WHERE c.id = ANY(...) to keep DB load minimal.
	timeoutCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	rows, err := pool.Query(timeoutCtx, `
		SELECT c.id::text, c.provider_slug, c.encrypted_value,
		       COALESCE(p.base_url, ''), COALESCE(p.compat, ''), COALESCE(p.auth_type, 'api_key'), COALESCE(c.category, '')
		FROM gateway_credentials c
		JOIN gateway_providers   p ON p.slug = c.provider_slug AND p.archived_at IS NULL
		WHERE c.status = 'active' AND c.id::text = ANY($1::text[])
	`, blockedIDs)
	if err != nil {
		return
	}
	defer rows.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	for rows.Next() {
		var t probeTarget
		var category string
		if err := rows.Scan(&t.credID, &t.providerSlug, &t.encrypted, &t.baseURL, &t.compat, &t.authType, &category); err != nil {
			continue
		}
		t.policy = policyFor(category)
		probeOne(timeoutCtx, client, cipher, &t, health)
	}
}

type probeTarget struct {
	credID       string
	providerSlug string
	encrypted    []byte
	baseURL      string
	compat       string
	authType     string
	policy       categories.Policy
}

func probeAll(ctx context.Context, pool *db.Pool, cipher *credentials.Cipher, health *routehealth.Store, policyFor func(string) categories.Policy) {
	timeoutCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	rows, err := pool.Query(timeoutCtx, `
		SELECT c.id::text, c.provider_slug, c.encrypted_value,
		       COALESCE(p.base_url, ''), COALESCE(p.compat, ''), COALESCE(p.auth_type, 'api_key'), COALESCE(c.category, '')
		FROM gateway_credentials c
		JOIN gateway_providers   p ON p.slug = c.provider_slug AND p.archived_at IS NULL
		WHERE c.status = 'active'
	`)
	if err != nil {
		log.Warn().Err(err).Msg("route prober: list credentials failed")
		return
	}
	var targets []probeTarget
	for rows.Next() {
		var t probeTarget
		var category string
		if err := rows.Scan(&t.credID, &t.providerSlug, &t.encrypted, &t.baseURL, &t.compat, &t.authType, &category); err != nil {
			continue
		}
		t.policy = policyFor(category)
		targets = append(targets, t)
	}
	rows.Close()

	client := &http.Client{Timeout: 10 * time.Second}
	for _, t := range targets {
		probeOne(timeoutCtx, client, cipher, &t, health)
	}
}

// probeOne issues a single GET /models (or equivalent) against the provider
// and reports the outcome to the routehealth store. Skips providers that
// don't expose a simple model-list endpoint.
func probeOne(
	ctx context.Context,
	client *http.Client,
	cipher *credentials.Cipher,
	t *probeTarget,
	health *routehealth.Store,
) {
	// Skip dialects that have no cheap /models surface.
	switch t.compat {
	case "bedrock", "vertex_ai", "azure":
		return
	}
	// Cloudflare Workers AI: its OpenAI-compat surface has no reliable GET
	// /models listing (it answers 4xx there even though /chat/completions
	// works fine), and each model here has this as its SOLE route. Probing it
	// therefore false-blocks a perfectly good credential for 15 min on an
	// endpoint mismatch — with no failover to gain, since there is no alternate
	// route. Skip it entirely; real chat failures are still caught on the
	// dispatch path (markUpstreamFailure, which is sole-route aware).
	if strings.Contains(t.baseURL, "api.cloudflare.com") && strings.Contains(t.baseURL, "/ai") {
		return
	}
	// Build URL + auth header.
	baseURL := strings.TrimRight(t.baseURL, "/")
	var url string
	headers := http.Header{}

	plaintext, derr := cipher.Decrypt(t.encrypted)
	if derr != nil {
		health.MarkBlocked(t.credID, time.Now().Add(t.policy.AuthBlockFor()), "credential_unreadable")
		return
	}
	secret := parseSecretJSON(plaintext)
	apiKey := pickAPIKey(secret)
	if apiKey == "" {
		health.MarkBlocked(t.credID, time.Now().Add(t.policy.AuthBlockFor()), "credential_empty")
		return
	}

	switch t.compat {
	case "anthropic":
		if baseURL == "" {
			baseURL = "https://api.anthropic.com"
		}
		url = baseURL + "/v1/models"
		if t.authType == "claude_code" {
			headers.Set("Authorization", "Bearer "+apiKey)
			headers.Set("anthropic-beta", "oauth-2025-04-20,claude-code-20250219")
		} else {
			headers.Set("x-api-key", apiKey)
		}
		headers.Set("anthropic-version", "2023-06-01")
	default:
		// openai or openai_compat: <base_url>/models or /v1/models depending
		// on whether the URL already has /v1.
		canon := baseURL
		if canon == "" {
			canon = canonicalBaseURL(t.providerSlug)
			if canon == "" {
				return
			}
		}
		if strings.HasSuffix(canon, "/v1") {
			url = canon + "/models"
		} else {
			url = canon + "/v1/models"
		}
		if apiKey != "" {
			headers.Set("Authorization", "Bearer "+apiKey)
		}
	}

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	for k, vs := range headers {
		for _, v := range vs {
			req.Header.Set(k, v)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		health.MarkFailure(t.credID, "network", err.Error(), 0)
		return
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		health.MarkSuccess(t.credID)
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		health.MarkBlocked(t.credID, time.Now().Add(t.policy.AuthBlockFor()), "auth")
	case resp.StatusCode == 402:
		health.MarkBlocked(t.credID, time.Now().Add(t.policy.CreditBlockFor()), "billing")
	case resp.StatusCode == 429:
		health.MarkBlocked(t.credID, time.Now().Add(time.Duration(max(t.policy.DefaultCooldownS, 1))*time.Second), "rate_limit")
	default:
		health.MarkFailure(t.credID, "upstream_5xx", resp.Status, resp.StatusCode)
	}
}

func parseSecretJSON(plaintext string) map[string]string {
	out := map[string]string{}
	trimmed := strings.TrimSpace(plaintext)
	if !strings.HasPrefix(trimmed, "{") {
		out["value"] = trimmed
		return out
	}
	var asMap map[string]any
	if err := json.Unmarshal([]byte(trimmed), &asMap); err != nil {
		return out
	}
	for k, v := range asMap {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

func pickAPIKey(secret map[string]string) string {
	for _, k := range []string{"api_key", "apiKey", "key", "value", "access_token", "token"} {
		if v, ok := secret[k]; ok && v != "" {
			return v
		}
	}
	for _, v := range secret {
		if v != "" {
			return v
		}
	}
	return ""
}

// canonicalBaseURL provides the well-known default base_url for known slugs
// when the DB doesn't set one (mirrors Python's bootstrap_seed defaults).
func canonicalBaseURL(slug string) string {
	switch slug {
	case "openai":
		return "https://api.openai.com/v1"
	case "deepseek":
		return "https://api.deepseek.com/v1"
	case "xai":
		return "https://api.x.ai/v1"
	case "mistral":
		return "https://api.mistral.ai/v1"
	case "groq":
		return "https://api.groq.com/openai/v1"
	case "perplexity":
		return "https://api.perplexity.ai"
	}
	return ""
}
