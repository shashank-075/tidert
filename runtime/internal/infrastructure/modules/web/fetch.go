package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/platform/flexjson"

	"github.com/tidert/tidert/runtime/internal/infrastructure/pageview"

	"github.com/tidert/tidert/runtime/internal/infrastructure/browserdrv"
)

type fetchCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	maxSize int
	store   map[string]cacheEntry
}

type cacheEntry struct {
	at   time.Time
	html string
}

func newFetchCache(ttl time.Duration, maxSize int) *fetchCache {
	if maxSize <= 0 {
		maxSize = defaultCacheSize
	}
	return &fetchCache{ttl: ttl, maxSize: maxSize, store: make(map[string]cacheEntry, maxSize)}
}

func (c *fetchCache) get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.store[key]
	if !ok {
		return "", false
	}
	if time.Since(e.at) > c.ttl {
		delete(c.store, key)
		return "", false
	}
	return e.html, true
}

func (c *fetchCache) set(key, html string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.store) >= c.maxSize {

		var oldestKey string
		var oldestAt time.Time
		first := true
		for k, e := range c.store {
			if first || e.at.Before(oldestAt) {
				oldestKey, oldestAt, first = k, e.at, false
			}
		}
		delete(c.store, oldestKey)
	}
	c.store[key] = cacheEntry{at: time.Now(), html: html}
}

func (c *fetchCache) clear() {
	c.mu.Lock()
	c.store = make(map[string]cacheEntry, c.maxSize)
	c.mu.Unlock()
}

type fetchParams struct {
	URL        string           `json:"url"`
	Format     string           `json:"format"`
	Extract    flexjson.Bool    `json:"extract"`
	Prompt     string           `json:"prompt"`
	Actions    pageview.Actions `json:"actions"`
	Screenshot flexjson.Bool    `json:"screenshot"`
	Live       flexjson.Bool    `json:"live"`
	Crawl      *crawlSpec       `json:"crawl"`
	Profile    flexjson.Bool    `json:"profile"`
}

func (m *Module) fetch(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p fetchParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return errResult(err), err
	}

	var urlStr string
	if strings.TrimSpace(p.URL) != "" {
		target, err := normalizeURL(p.URL)
		if err != nil {
			return errResult(err), err
		}
		if err := m.checkDomain(target.Hostname()); err != nil {
			return errResult(err), err
		}
		urlStr = target.String()
	}

	format := p.Format
	switch format {
	case "text", "markdown", "html":
	default:
		format = "text"
	}

	cfg, client, _, cache := m.snapshot()

	sessionKey := "default"
	if id, ok := tool.IdentityFromContext(ctx); ok && id.SessionID != "" {
		sessionKey = id.SessionID
	}
	rt := defaultTimeout
	if cfg.FetchTimeoutSecs > 0 {
		rt = time.Duration(cfg.FetchTimeoutSecs * float64(time.Second))
	}
	wantShot := bool(p.Screenshot)
	wantLive := bool(p.Live)
	wantProfile := bool(p.Profile)

	if p.Crawl != nil {
		if urlStr == "" {
			return errResult(fmt.Errorf("crawl requires a url to start from")), nil
		}
		return m.crawlSite(ctx, sessionKey, urlStr, *p.Crawl, cfg, client, rt), nil
	}

	var htmlDoc, screenshot, note string
	finalURL := urlStr
	cached := false

	switch {
	case len(p.Actions) > 0:

		if m.browser == nil {
			return errResult(fmt.Errorf("browser engine unavailable for actions")), nil
		}
		if strings.TrimSpace(p.URL) != "" {
			if _, rerr := m.browser.Navigate(ctx, sessionKey, urlStr, cfg.AllowPrivateHosts, rt, m.checkDomain, false, wantLive, wantProfile); rerr != nil {
				return errResult(rerr), nil
			}
		} else if !m.browser.HasTab(ctx, sessionKey, wantProfile) {

			last, _ := m.lastURL.Load(sessionKey)
			lastU, _ := last.(string)
			if lastU == "" {
				return errResult(fmt.Errorf("no page is open in the live browser yet — fetch the url first, then act")), nil
			}
			if _, nerr := m.browser.Navigate(ctx, sessionKey, lastU, cfg.AllowPrivateHosts, rt, m.checkDomain, wantShot, wantLive, wantProfile); nerr != nil {
				return errResult(nerr), nil
			}
			rr, _ := m.browser.Act(ctx, sessionKey, nil, cfg.AllowPrivateHosts, rt, m.checkDomain, wantShot, wantLive, false, wantProfile)
			htmlDoc, finalURL, screenshot = rr.HTML, firstNonEmpty(rr.FinalURL, lastU), rr.Shot
			note = "Opened the page in the live browser. Your earlier refs came from a quick read and don't apply here — use the refs in this page model and resend your action."
			break
		}
		rr, rerr := m.browser.Act(ctx, sessionKey, p.Actions, cfg.AllowPrivateHosts, rt, m.checkDomain, wantShot, wantLive, cfg.Submit, wantProfile)
		if rerr != nil {

			if isStaleRef(rerr) {
				if rr2, perr := m.browser.Act(ctx, sessionKey, nil, cfg.AllowPrivateHosts, rt, m.checkDomain, wantShot, wantLive, false, wantProfile); perr == nil {
					htmlDoc, finalURL, screenshot = rr2.HTML, firstNonEmpty(rr2.FinalURL, urlStr), rr2.Shot
					note = "That ref didn't resolve (the page changed since you read it). Here is the current page with fresh refs — resend your action using these."
					break
				}
			}
			return errResult(rerr), nil
		}
		htmlDoc, finalURL, screenshot = rr.HTML, firstNonEmpty(rr.FinalURL, urlStr), rr.Shot

	case urlStr == "":

		if m.browser == nil {
			return errResult(fmt.Errorf("url is required (no page is open in this session yet)")), nil
		}
		rr, rerr := m.browser.Act(ctx, sessionKey, nil, cfg.AllowPrivateHosts, rt, m.checkDomain, wantShot, wantLive, false, wantProfile)
		if rerr != nil {
			return errResult(rerr), nil
		}
		htmlDoc, finalURL, screenshot = rr.HTML, rr.FinalURL, rr.Shot

	default:

		cacheKey := urlStr
		if id, ok := tool.IdentityFromContext(ctx); ok && id.UserID != "" {
			cacheKey = id.UserID + "\x00" + urlStr
		}
		if !wantShot && !wantLive {
			htmlDoc, cached = cache.get(cacheKey)
		}
		if !cached {
			doc, ferr := m.loadDoc(ctx, client, urlStr, cfg)
			if ferr != nil {
				return errResult(ferr), ferr
			}
			if doc.binaryNote != "" {
				return tool.Result{Success: true, Data: map[string]any{
					"url":          urlStr,
					"content":      doc.binaryNote,
					"is_binary":    true,
					"content_type": doc.contentType,
				}}, nil
			}
			htmlDoc, finalURL = doc.body, doc.finalURL

			needBrowser := wantShot || wantLive
			if !needBrowser && m.browser != nil {
				visible := ""
				if probe := parseHTML(htmlDoc); probe != nil {
					visible = render(probe, false)
				}
				needBrowser = browserdrv.LooksLikeJSShell(htmlDoc, visible)
			}
			if needBrowser && m.browser != nil {
				if rr, rerr := m.browser.Navigate(ctx, sessionKey, finalURL, cfg.AllowPrivateHosts, rt, m.checkDomain, wantShot, wantLive, wantProfile); rerr == nil && strings.TrimSpace(rr.HTML) != "" {
					htmlDoc = rr.HTML
					finalURL = firstNonEmpty(rr.FinalURL, finalURL)
					screenshot = rr.Shot
				}
			}
			if !wantShot && !wantLive {
				cache.set(cacheKey, htmlDoc)
			}
		}
	}

	maxLen := cfg.MaxContentLength
	var content string
	root := parseHTML(htmlDoc)
	switch {
	case format == "html":
		content = truncateRunes(htmlDoc, maxLen)
	case root == nil:
		content = truncateRunes(htmlDoc, maxLen)
	default:
		base := root
		if p.Extract {
			base = mainContent(root)
		}
		content = truncateRunes(render(base, format == "markdown"), maxLen)
	}
	if p.Prompt != "" && format != "html" {
		content = applyPromptFilter(content, p.Prompt, maxLen)
	}

	effectiveURL := firstNonEmpty(finalURL, urlStr)
	data := map[string]any{
		"url":     effectiveURL,
		"content": content,
		"length":  len(content),
		"format":  format,
		"cached":  cached,
	}
	if root != nil {
		if t := extractTitle(root); t != "" {
			data["title"] = t
		}
		if d := extractMetaDescription(root); d != "" {
			data["description"] = d
		}

		// The page model, as a compact listing rather than a JSON object.
		// Serialised as objects, "role" "name" "url" "ref" were repeated on
		// every element — several hundred tokens of punctuation per page, paid
		// again on every call. One line per node says the same thing, and the
		// semantics now come from ARIA instead of from label guesses.
		pv := pageview.FromHTML(root, firstNonEmpty(finalURL, urlStr)).Fit(pageview.DefaultBudget)
		if len(pv.Nodes) > 0 {
			data["page"] = pv.Compact()
			if h := paginationHints(pv); len(h) > 0 {
				data["nav_hints"] = h
			}
		}
	}
	if finalURL != "" && urlStr != "" && finalURL != urlStr {
		data["final_url"] = finalURL
	}
	if screenshot != "" {
		data["screenshot"] = screenshot
	}
	if note != "" {
		data["note"] = note
	}
	if effectiveURL != "" {
		m.lastURL.Store(sessionKey, effectiveURL)
	}
	if m.detectInjection() {
		if w := scanForInjection(content); w != "" {
			data["security_warning"] = w
		}
	}

	return tool.Result{
		Success: true,
		Data:    data,
		Display: &tool.DisplayHint{Type: "markdown", Title: effectiveURL},
	}, nil
}

type fetchedDoc struct {
	body        string
	finalURL    string
	contentType string
	binaryNote  string
}

// loadDoc fetches a page's HTML for the plain (non-action, non-live) fetch path.
// It routes through the configured remote renderer when one is set
// (fetch_backend: browser) — a real headless browser off the provider's IPs, so
// the page renders (JS run) and is far less likely to be blocked than a raw
// server-side GET. On ANY renderer failure it falls back to the direct GET
// (unless the app set fetch_fallback: none), and a circuit breaker skips the
// renderer entirely after repeated failures so a provider outage never slows
// every fetch. With no renderer configured it is exactly the old behaviour: a
// direct download().
func (m *Module) loadDoc(ctx context.Context, client *http.Client, urlStr string, cfg Config) (fetchedDoc, error) {
	r := m.getRenderer()
	if r == nil {
		return m.download(ctx, client, urlStr)
	}

	fallbackOK := func() bool {
		fb := strings.ToLower(strings.TrimSpace(cfg.FetchFallback))
		return fb != "none" && fb != "off" && fb != "false"
	}

	// Circuit open (provider is failing) → don't even try the renderer; go direct.
	if !m.rbreaker.allow() {
		if fallbackOK() {
			return m.download(ctx, client, urlStr)
		}
		return fetchedDoc{}, fmt.Errorf("renderer %s temporarily disabled after repeated failures", r.name())
	}

	doc, err := r.render(ctx, urlStr)
	if err == nil && strings.TrimSpace(doc.body) != "" {
		m.rbreaker.onSuccess()
		return doc, nil
	}

	// Renderer failed or returned nothing. Record it (may open the circuit) and
	// fall back to the direct GET so the fetch still succeeds. Log the fallback
	// so a provider problem is visible rather than silent — once when the circuit
	// opens, and at debug for each individual failure.
	if err == nil {
		err = fmt.Errorf("renderer %s returned empty content", r.name())
	}
	if justOpened := m.rbreaker.onFailure(); justOpened {
		slog.Warn("web: browser renderer failing repeatedly — bypassing it (direct fetch) for a cooldown",
			slog.String("renderer", r.name()), slog.String("last_error", err.Error()))
	} else {
		slog.Debug("web: browser renderer failed, falling back to direct fetch",
			slog.String("renderer", r.name()), slog.String("error", err.Error()))
	}

	if fallbackOK() {
		return m.download(ctx, client, urlStr)
	}
	return fetchedDoc{}, err
}

func (m *Module) download(ctx context.Context, client *http.Client, urlStr string) (fetchedDoc, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return fetchedDoc{}, err
	}
	cfg, _, _, _ := m.snapshot()
	req.Header.Set("User-Agent", cfg.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")

	resp, err := client.Do(req)
	if err != nil {
		return fetchedDoc{}, fmt.Errorf("fetch %s: %w", urlStr, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return fetchedDoc{}, fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, urlStr)
	}

	finalURL := resp.Request.URL.String()
	ctype := resp.Header.Get("Content-Type")
	mediaType, _, _ := mime.ParseMediaType(ctype)
	if !isTextLike(mediaType) {

		return fetchedDoc{
			finalURL:    finalURL,
			contentType: ctype,
			binaryNote:  fmt.Sprintf("[non-text content: %s — cannot render as text]", firstNonEmpty(mediaType, ctype, "unknown")),
		}, nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBytes))
	if err != nil {
		return fetchedDoc{}, fmt.Errorf("read body %s: %w", urlStr, err)
	}
	return fetchedDoc{body: string(body), finalURL: finalURL, contentType: ctype}, nil
}

func isTextLike(mediaType string) bool {
	if mediaType == "" {
		return true
	}
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "application/xhtml+xml", "application/xml", "application/json",
		"application/rss+xml", "application/atom+xml", "application/ld+json":
		return true
	}
	return false
}

func normalizeURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("url must not be empty")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported url scheme %q (only http/https)", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("url has no host")
	}
	return u, nil
}

func isStaleRef(err error) bool {
	return err != nil && strings.Contains(err.Error(), "not found on current page")
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}
