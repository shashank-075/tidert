package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	gohttp "net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/diskguard"
	"github.com/tidert/tidert/runtime/internal/application/workdir"
	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/modules/eventemitter"
	"github.com/tidert/tidert/runtime/internal/platform/flexjson"
	"github.com/tidert/tidert/runtime/internal/platform/safehttp"
	"github.com/tidert/tidert/runtime/pkg/module"
)

const (
	defaultTimeout = 30 * time.Second
	// maxBody bounds request/response bodies that get read into the LLM's
	// context (request/get/post/... and the discarded body of a failed
	// download) - kept small since those tokens count against the model.
	maxBody = 10 << 20
)

// maxDownloadBody bounds only the `download` tool's write to the workdir,
// which never touches the model's context, so it can hold real files -
// installers, videos, datasets - well past what an API response should be.
// Still finite: an unbounded LimitReader would let one runaway/malicious
// stream fill the disk. A var (not const) so tests can shrink it instead of
// writing a multi-GB payload to prove the oversize path.
var maxDownloadBody int64 = 10 << 30

// maxDownloadOverride, when >0, lowers the per-download ceiling below the 10 GiB
// default. Set once at bootstrap from the daemon's limits.max_download_mb (0 =
// keep the default → desktop/self-host unchanged).
var maxDownloadOverride int64

// SetMaxDownloadBytes lowers the download ceiling from daemon config. A value
// >= the built-in default is ignored (the default already applies).
func SetMaxDownloadBytes(n int64) {
	if n > 0 {
		maxDownloadOverride = n
	}
}

// effectiveMaxDownload is the active per-download byte ceiling.
func effectiveMaxDownload() int64 {
	if maxDownloadOverride > 0 && maxDownloadOverride < maxDownloadBody {
		return maxDownloadOverride
	}
	return maxDownloadBody
}

// The `download` tool deliberately does NOT bound total transfer time the
// way clientFor's http.Client{Timeout} does for get/post/etc. - that Timeout
// covers connect+redirects+*reading the whole body*, so a large file on a
// slow-but-healthy connection (e.g. 5MB/s on a multi-GB file) would always
// die with "context deadline exceeded" long before finishing, background
// mode or not. Instead: fail fast if the server never answers at all
// (downloadHeaderTimeout), abort only if the transfer truly stalls with no
// bytes for a while (downloadIdleTimeout, reset on every Read), and keep a
// generous absolute backstop (downloadHardCeiling) so nothing can hang
// forever even if it dribbles one byte at a time forever.
var (
	downloadHeaderTimeout = 30 * time.Second
	downloadIdleTimeout   = 30 * time.Second
	downloadHardCeiling   = 6 * time.Hour
)

// An unstable connection (mobile networks, flaky wifi, an overloaded server
// dropping keep-alives) shows up as a connect/read error mid-transfer, not
// as a clean stall - the idle timeout above doesn't catch it because it IS
// an error, immediately. Without retrying, one blip anywhere in a multi-GB
// transfer meant starting completely over. maxDownloadRetries bounds how
// many times download() re-attempts after such an error (vars, not consts,
// so tests can shrink them instead of waiting through real backoff delays).
var (
	maxDownloadRetries   = 5
	downloadRetryBackoff = func(attempt int) time.Duration {
		d := 500 * time.Millisecond * time.Duration(int64(1)<<uint(attempt))
		if d > 8*time.Second {
			d = 8 * time.Second
		}
		return d
	}
)

// idleTimeoutBody closes its underlying body - unblocking any in-flight Read
// - if no Read makes progress within idle. Reading Close()'s doc: closing an
// in-flight http response body makes the blocked Read return promptly with
// an error, which is what lets a stalled (not just slow) download actually
// terminate instead of hanging until downloadHardCeiling.
type idleTimeoutBody struct {
	io.ReadCloser
	idle     time.Duration
	timer    *time.Timer
	timedOut atomic.Bool
}

func newIdleTimeoutBody(rc io.ReadCloser, idle time.Duration) *idleTimeoutBody {
	b := &idleTimeoutBody{ReadCloser: rc, idle: idle}
	b.timer = time.AfterFunc(idle, func() {
		b.timedOut.Store(true)
		_ = rc.Close()
	})
	return b
}

func (b *idleTimeoutBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.timer.Reset(b.idle)
	}
	if err != nil && b.timedOut.Load() {
		err = fmt.Errorf("download stalled: no data received for %s", b.idle)
	}
	return n, err
}

func (b *idleTimeoutBody) Close() error {
	b.timer.Stop()
	return b.ReadCloser.Close()
}

type Config struct {
	AllowPrivateHosts bool               `json:"allow_private_hosts" yaml:"allow_private_hosts"`
	AllowedHosts      []string           `json:"allowed_hosts"       yaml:"allowed_hosts"`
	BlockedHosts      []string           `json:"blocked_hosts"       yaml:"blocked_hosts"`
	TimeoutSecs       float64            `json:"timeout"             yaml:"timeout"`
	DefaultHeaders    map[string]string  `json:"default_headers"     yaml:"default_headers"`
	Credentials       map[string]credDef `json:"credentials"         yaml:"credentials"`
}

type credDef struct {
	Type     string `json:"type"     yaml:"type"`
	Token    string `json:"token"    yaml:"token"`
	Username string `json:"username" yaml:"username"`
	Password string `json:"password" yaml:"password"`
	Header   string `json:"header"   yaml:"header"`
}

type Module struct {
	module.Base
	cfg    Config
	client *gohttp.Client
}

func New() *Module {
	m := &Module{}
	m.Base = module.Base{
		ID:          "http",
		Version:     "1.0.0",
		Description: "Make HTTP requests to external APIs — SSRF-guarded, with auth and file upload/download.",
		SupportedPlatforms: []domainmodule.Platform{
			domainmodule.PlatformLinux, domainmodule.PlatformMacOS, domainmodule.PlatformWindows,
		},
		ConfigSchema: module.SchemaFromType(&Config{}),
	}
	m.client = safehttp.Client(defaultTimeout, false, m.redirectChecker(Config{}))

	baseParams := []tool.ParamSpec{
		{Name: "url", Type: "string", Description: "Target URL.", Required: true},
		{Name: "headers", Type: "object", Description: "Additional HTTP headers."},
		{Name: "body", Type: "string", Description: "Request body."},
		{Name: "auth", Type: "string", Description: "Credential name from config or inline 'Bearer <token>'."},
		{Name: "timeout", Type: "integer", Description: "Timeout in seconds (default 30)."},
	}
	shortParams := []tool.ParamSpec{baseParams[0], baseParams[1], baseParams[3], baseParams[4]}

	for _, entry := range []struct {
		name  string
		short bool
	}{
		{"get", true}, {"post", false}, {"put", false},
		{"patch", false}, {"delete", true}, {"head", true},
	} {
		meth := strings.ToUpper(entry.name)
		p := baseParams
		if entry.short {
			p = shortParams
		}
		m.RegisterTool(module.Tool{
			Name:        entry.name,
			Description: "HTTP " + meth + " request.",
			Params:      p,
			RiskLevel:   tool.RiskLow,
			Tags:        []string{"http", entry.name},
			CLILabel:    meth,
			CLIParam:    "url",
			Handler: func(meth string) func(context.Context, json.RawMessage) (tool.Result, error) {
				return func(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
					return m.doRequest(ctx, meth, raw)
				}
			}(meth),
		})
	}

	m.RegisterTool(module.Tool{
		Name:        "request",
		Description: "Generic HTTP request with explicit method.",
		Params: append([]tool.ParamSpec{
			{Name: "method", Type: "string", Description: "HTTP method.", Required: true},
		}, baseParams...),
		RiskLevel: tool.RiskLow,
		Tags:      []string{"http"},
		CLILabel:  "Request", CLIParam: "url",
		Handler: m.request,
		Output:  module.SchemaFromType(&requestOutput{}),
	})

	m.RegisterTool(module.Tool{
		Name: "download",
		Description: "Download a URL into the session workdir. " +
			"Omit path to save under downloads/<filename> by default. " +
			"Returns the workdir-relative path to use in code. " +
			"Set background=true for a large/slow download so it doesn't block this turn: " +
			"it detaches immediately with a task_id, and you're automatically notified " +
			"(even in a later turn) when it finishes — check progress anytime with " +
			"background_run(task_id=...). Left false, a slow download still auto-detaches " +
			"the same way after a couple of minutes, so the turn is never stuck waiting on it.",
		Params: []tool.ParamSpec{
			{Name: "url", Type: "string", Required: true},
			{Name: "path", Type: "string", Description: "Destination path relative to the workdir (default: downloads/<name from URL>).", Path: true},
			{Name: "auth", Type: "string"},
			{Name: "background", Type: "boolean", Description: "Detach immediately and download in the background instead of waiting for it to finish."},
		},
		RiskLevel: tool.RiskMedium,
		Tags:      []string{"http", "file"},
		CLILabel:  "Download", CLIParam: "url",
		Handler: m.download,
		Output:  module.SchemaFromType(&downloadOutput{}),
	})

	m.RegisterTool(module.Tool{
		Name:        "upload",
		Description: "Upload a local file to a URL via multipart/form-data.",
		Params: []tool.ParamSpec{
			{Name: "url", Type: "string", Required: true},
			{Name: "path", Type: "string", Description: "File to upload.", Required: true, Path: true},
			{Name: "field", Type: "string", Description: "Form field name (default 'file')."},
			{Name: "headers", Type: "object"},
			{Name: "auth", Type: "string"},
		},
		RiskLevel: tool.RiskMedium,
		Tags:      []string{"http", "file"},
		CLILabel:  "Upload", CLIParam: "url",
		Handler: m.upload,
		Output:  module.SchemaFromType(&uploadOutput{}),
	})

	return m
}

func (m *Module) DeclaredEvents() []map[string]string {
	return []map[string]string{
		{"topic": "http.request.success", "type": "request.success"},
		{"topic": "http.request.error", "type": "request.error"},
		{"topic": "http.request.timeout", "type": "request.timeout"},
	}
}

func (m *Module) Init(_ context.Context, cfg map[string]any) error {
	var c Config
	if err := m.BindConfig(cfg, &c); err != nil {
		return err
	}
	m.cfg = c
	timeout := defaultTimeout
	if c.TimeoutSecs > 0 {
		timeout = time.Duration(c.TimeoutSecs * float64(time.Second))
	}
	m.client = safehttp.Client(timeout, c.AllowPrivateHosts, m.redirectChecker(c))
	return nil
}

func (m *Module) callConfig(ctx context.Context) Config {
	eff := m.cfg
	raw := module.ModuleConfigFrom(ctx)
	if len(raw) == 0 {
		return eff
	}
	var app Config
	if err := m.BindConfig(raw, &app); err != nil {
		return eff
	}
	eff.AllowPrivateHosts = (eff.AllowPrivateHosts || app.AllowPrivateHosts) && !safehttp.EgressGuarded()
	if app.TimeoutSecs > 0 {
		eff.TimeoutSecs = app.TimeoutSecs
	}
	if len(app.AllowedHosts) > 0 {
		eff.AllowedHosts = app.AllowedHosts
	}
	if len(app.BlockedHosts) > 0 {
		eff.BlockedHosts = append(append([]string{}, eff.BlockedHosts...), app.BlockedHosts...)
	}
	if len(app.DefaultHeaders) > 0 {
		merged := make(map[string]string, len(eff.DefaultHeaders)+len(app.DefaultHeaders))
		for k, v := range eff.DefaultHeaders {
			merged[k] = v
		}
		for k, v := range app.DefaultHeaders {
			merged[k] = v
		}
		eff.DefaultHeaders = merged
	}
	if len(app.Credentials) > 0 {
		merged := make(map[string]credDef, len(eff.Credentials)+len(app.Credentials))
		for k, v := range eff.Credentials {
			merged[k] = v
		}
		for k, v := range app.Credentials {
			merged[k] = v
		}
		eff.Credentials = merged
	}
	return eff
}

func (m *Module) clientFor(cfg Config, perCallTimeoutSecs int) *gohttp.Client {
	timeout := defaultTimeout
	if cfg.TimeoutSecs > 0 {
		timeout = time.Duration(cfg.TimeoutSecs * float64(time.Second))
	}
	if perCallTimeoutSecs > 0 {
		timeout = time.Duration(perCallTimeoutSecs) * time.Second
	}
	// Always attach CheckRedirect so allow/block lists apply to every hop
	// (default Go client would otherwise follow redirects blindly).
	return safehttp.Client(timeout, cfg.AllowPrivateHosts, m.redirectChecker(cfg))
}

// downloadClient is deliberately NOT built via clientFor/safehttp.Client:
// http.Client.Timeout bounds the ENTIRE request including reading the
// response body, which would kill any download slower than the timeout
// regardless of file size or background mode. ResponseHeaderTimeout instead
// bounds only "does the server answer at all" - actual transfer time is
// governed by the idleTimeoutBody wrapper and the caller's context deadline.
func (m *Module) downloadClient(cfg Config) *gohttp.Client {
	return &gohttp.Client{Transport: downloadTransport(cfg.AllowPrivateHosts), CheckRedirect: m.redirectChecker(cfg)}
}

var (
	downloadOnce       [2]sync.Once
	downloadTransports [2]*gohttp.Transport
)

// downloadTransport is shared by every download with the same private-host
// setting, so downloads reuse their connections.
func downloadTransport(allowPrivate bool) *gohttp.Transport {
	i := 0
	if allowPrivate {
		i = 1
	}
	downloadOnce[i].Do(func() {
		tr := safehttp.Transport(allowPrivate)
		tr.ResponseHeaderTimeout = downloadHeaderTimeout
		downloadTransports[i] = tr
	})
	return downloadTransports[i]
}

// redirectChecker re-runs host policy on each redirect target. Dial-time
// SSRF (safehttp) still blocks private IPs; this covers AllowedHosts /
// BlockedHosts that only checkHost enforces.
func (m *Module) redirectChecker(cfg Config) func(req *gohttp.Request, via []*gohttp.Request) error {
	return func(req *gohttp.Request, via []*gohttp.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		if err := m.checkHost(cfg, req.URL.String()); err != nil {
			return err
		}
		return nil
	}
}

type reqParams struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    flexjson.Content  `json:"body"`
	Auth    string            `json:"auth"`
	Timeout flexjson.Int      `json:"timeout"`
}

func (m *Module) request(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p reqParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return errResult(err), err
	}
	if p.Method == "" {
		p.Method = "GET"
	}
	return m.doRequest(ctx, strings.ToUpper(p.Method), raw)
}

func (m *Module) doRequest(ctx context.Context, method string, raw json.RawMessage) (tool.Result, error) {
	var p reqParams
	_ = json.Unmarshal(raw, &p)

	cfg := m.callConfig(ctx)
	if err := m.checkHost(cfg, p.URL); err != nil {
		return errResult(err), err
	}

	body := string(p.Body)
	var bodyR io.Reader
	if body != "" {
		bodyR = strings.NewReader(body)
	}

	client := m.clientFor(cfg, int(p.Timeout))

	req, err := gohttp.NewRequestWithContext(ctx, method, p.URL, bodyR)
	if err != nil {
		return errResult(err), err
	}
	for k, v := range cfg.DefaultHeaders {
		req.Header.Set(k, v)
	}
	for k, v := range p.Headers {
		req.Header.Set(k, v)
	}
	m.applyAuth(req, p.Auth, cfg)
	if body != "" && req.Header.Get("Content-Type") == "" {
		if json.Valid([]byte(body)) {
			req.Header.Set("Content-Type", "application/json")
		} else {
			req.Header.Set("Content-Type", "text/plain")
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			eventemitter.EmitWithModule(ctx, "http", "http.request.timeout", map[string]any{
				"url":     p.URL,
				"method":  method,
				"timeout": p.Timeout,
			})
		} else {
			eventemitter.EmitWithModule(ctx, "http", "http.request.error", map[string]any{
				"url":    p.URL,
				"method": method,
				"error":  err.Error(),
			})
		}
		return errResult(err), err
	}
	defer resp.Body.Close()

	eventemitter.EmitWithModule(ctx, "http", "http.request.success", map[string]any{
		"url":          p.URL,
		"method":       method,
		"status_code":  resp.StatusCode,
		"content_type": resp.Header.Get("Content-Type"),
	})

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	ct := resp.Header.Get("Content-Type")

	data := map[string]any{
		"status":       resp.StatusCode,
		"ok":           resp.StatusCode >= 200 && resp.StatusCode < 300,
		"body":         string(respBody),
		"content_type": ct,
		"headers":      flatHeaders(resp.Header),
		"url":          resp.Request.URL.String(),
	}
	if strings.Contains(ct, "application/json") {
		var j any
		if json.Unmarshal(respBody, &j) == nil {
			data["json"] = j
		}
	}
	return tool.Result{Success: true, Data: data}, nil
}

func (m *Module) download(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		URL  string `json:"url"`
		Path string `json:"path"`
		Auth string `json:"auth"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return errResult(err), err
	}
	if p.URL == "" {
		err := fmt.Errorf("url is required")
		return errResult(err), err
	}
	abs, rel, err := resolveWorkdirSavePath(ctx, p.Path, defaultDownloadRel(p.URL))
	if err != nil {
		return errResult(err), err
	}
	// Refuse to start a download when the data volume is already below the
	// configured free-disk floor — a heavy write here could fill it and take the
	// whole daemon down. One atomic read (background-refreshed); no-op when the
	// guard is disabled (desktop/self-host). HasSpace(0) = "are we above floor?".
	if !diskguard.Default.HasSpace(0) {
		err := fmt.Errorf("the server is low on disk space right now — try again shortly")
		return errResult(err), err
	}
	cfg := m.callConfig(ctx)
	if err := m.checkHost(cfg, p.URL); err != nil {
		return errResult(err), err
	}
	dlCtx, cancel := context.WithTimeout(ctx, downloadHardCeiling)
	defer cancel()
	if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
		return errResult(err), err
	}
	tmp, err := os.CreateTemp(filepath.Dir(abs), ".http-download-*")
	if err != nil {
		return errResult(err), err
	}
	tmpName := tmp.Name()
	cleanup := func() { tmp.Close(); _ = os.Remove(tmpName) }

	// An unstable connection surfaces as an error mid-copy, not a clean EOF -
	// retry with a Range request picking up from `written` instead of
	// discarding however much already landed on disk. Falls back to a full
	// restart (truncate + written=0) if the server doesn't honor Range.
	var written int64
	var status int
	var contentType, finalURL string
	var lastErr error
retryLoop:
	for attempt := 0; attempt < maxDownloadRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(downloadRetryBackoff(attempt - 1)):
			case <-dlCtx.Done():
				lastErr = dlCtx.Err()
				break retryLoop
			}
		}
		// downloadAttempt returns the file's new absolute size, not a delta -
		// it already folds in the bytes from a prior successful attempt when
		// resumed, or reflects a truncated-and-restarted file when not.
		written, _, status, contentType, finalURL, lastErr = m.downloadAttempt(dlCtx, cfg, tmp, p.URL, p.Auth, written)
		if lastErr == nil {
			break
		}
		// A definitive HTTP error (4xx/5xx) or a context deadline is not
		// transient - retrying it wastes the backoff for an identical result.
		if (status != 0 && (status < 200 || status >= 300)) || dlCtx.Err() != nil {
			break
		}
	}
	if lastErr != nil {
		cleanup()
		return errResult(lastErr), lastErr
	}
	closeErr := tmp.Close()
	if closeErr != nil {
		_ = os.Remove(tmpName)
		return errResult(closeErr), closeErr
	}
	if written > effectiveMaxDownload() {
		_ = os.Remove(tmpName)
		err := fmt.Errorf("download exceeds the %d MiB limit for %s", effectiveMaxDownload()>>20, p.URL)
		return errResult(err), err
	}
	if err := os.Rename(tmpName, abs); err != nil {
		_ = os.Remove(tmpName)
		return errResult(err), err
	}
	workdir.NotifyFileChangePath(ctx, abs)
	note := fmt.Sprintf("Saved to workdir path %q (%d bytes). Use this relative path in the project.", rel, written)
	return tool.Result{
		Success: true,
		Data: map[string]any{
			"path":         rel,
			"path_abs":     abs,
			"saved_to":     rel,
			"bytes":        written,
			"status":       status,
			"ok":           true,
			"content_type": contentType,
			"url":          finalURL,
			"note":         note,
		},
		Display: &tool.DisplayHint{Type: "markdown", Title: "Saved " + rel},
	}, nil
}

// downloadAttempt issues one GET (with a Range header when from > 0) and
// copies as much of the response body as it can into tmp. resumed reports
// whether the server actually honored the Range (206) - if it didn't (a
// plain 200, restarting from byte 0), tmp is truncated back to empty before
// copying, and the returned n is the new total rather than an increment.
func (m *Module) downloadAttempt(ctx context.Context, cfg Config, tmp *os.File, url, auth string, from int64) (n int64, resumed bool, status int, contentType, finalURL string, err error) {
	req, err := gohttp.NewRequestWithContext(ctx, gohttp.MethodGet, url, nil)
	if err != nil {
		return 0, false, 0, "", "", err
	}
	m.applyAuth(req, auth, cfg)
	if from > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", from))
	}
	resp, err := m.downloadClient(cfg).Do(req)
	if err != nil {
		return 0, false, 0, "", "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		return 0, false, resp.StatusCode, "", "", fmt.Errorf("download failed: HTTP %d from %s", resp.StatusCode, url)
	}

	resumed = from > 0 && resp.StatusCode == gohttp.StatusPartialContent
	priorBytes := int64(0)
	if resumed {
		priorBytes = from
	} else if from > 0 {
		// We asked to resume but the server sent the whole thing again from
		// byte 0 - what's already on disk is now the wrong prefix.
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return 0, false, resp.StatusCode, "", "", err
		}
		if err := tmp.Truncate(0); err != nil {
			return 0, false, resp.StatusCode, "", "", err
		}
	}

	// Wraps (not closes-then-rewraps) resp.Body - Close on the wrapper closes
	// the underlying body exactly once, so there's no separate resp.Body.Close.
	body := newIdleTimeoutBody(resp.Body, downloadIdleTimeout)
	defer body.Close()
	// Copy one byte past the cap: io.Copy stops silently (no error) the
	// instant a LimitReader is exhausted, so capping at exactly the limit
	// would report success on a file quietly truncated mid-content. Reading
	// one extra byte turns "hit the cap" into a detectable total exceeding
	// maxDownloadBody instead of an indistinguishable-from-complete download.
	remaining := effectiveMaxDownload() + 1 - priorBytes
	copied, copyErr := io.Copy(tmp, io.LimitReader(body, remaining))
	total := priorBytes + copied
	if !resumed {
		total = copied
	}
	return total, resumed, resp.StatusCode, resp.Header.Get("Content-Type"), resp.Request.URL.String(), copyErr
}

// resolveWorkdirSavePath picks abs+rel for a file written into the session workdir.
// preferred is used when path is empty (e.g. downloads/foo.png).
func resolveWorkdirSavePath(ctx context.Context, path, preferred string) (abs, rel string, err error) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = preferred
	}
	if path == "" {
		return "", "", fmt.Errorf("path is required")
	}
	if pp, ok := workdir.PathPolicyFromContext(ctx); ok && pp.HasWorkdir() {
		abs, err = pp.Enforce(path)
		if err != nil {
			return "", "", err
		}
		return abs, pp.Rel(abs), nil
	}
	if filepath.IsAbs(path) {
		return path, filepath.ToSlash(filepath.Base(path)), nil
	}
	if ws := module.Workspace(ctx); ws != "" {
		abs = filepath.Clean(filepath.Join(ws, path))
		return abs, filepath.ToSlash(path), nil
	}
	return "", "", fmt.Errorf("no session workdir — pass an absolute path or open a session with a workdir")
}

func defaultDownloadRel(rawURL string) string {
	name := "download.bin"
	if u, err := url.Parse(rawURL); err == nil {
		base := filepath.Base(u.Path)
		if base != "" && base != "." && base != "/" {
			name = base
		}
	}
	name = sanitizeFilename(name)
	if name == "" {
		name = "download.bin"
	}
	return filepath.ToSlash(filepath.Join("downloads", name))
}

func sanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._")
	if out == "" {
		return "download.bin"
	}
	if len(out) > 120 {
		out = out[:120]
	}
	return out
}

func (m *Module) upload(ctx context.Context, raw json.RawMessage) (tool.Result, error) {
	var p struct {
		URL     string            `json:"url"`
		Path    string            `json:"path"`
		Field   string            `json:"field"`
		Headers map[string]string `json:"headers"`
		Auth    string            `json:"auth"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return errResult(err), err
	}
	cfg := m.callConfig(ctx)
	if err := m.checkHost(cfg, p.URL); err != nil {
		return errResult(err), err
	}
	if p.Field == "" {
		p.Field = "file"
	}
	resolvedPath := p.Path
	if pp, ok := workdir.PathPolicyFromContext(ctx); ok {
		var perr error
		resolvedPath, perr = pp.Enforce(p.Path)
		if perr != nil {
			return errResult(perr), nil
		}
	} else if safehttp.EgressGuarded() {
		return errResult(errors.New("upload requires a session workdir policy")), nil
	}
	f, err := os.Open(resolvedPath)
	if err != nil {
		return errResult(err), err
	}
	defer f.Close()

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	fw, _ := w.CreateFormFile(p.Field, filepath.Base(p.Path))
	io.Copy(fw, f)
	w.Close()

	req, err := gohttp.NewRequestWithContext(ctx, gohttp.MethodPost, p.URL, &buf)
	if err != nil {
		return errResult(err), err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	for k, v := range p.Headers {
		req.Header.Set(k, v)
	}
	m.applyAuth(req, p.Auth, cfg)
	resp, err := m.clientFor(cfg, 0).Do(req)
	if err != nil {
		return errResult(err), err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	return tool.Result{Success: true, Data: map[string]any{
		"status": resp.StatusCode,
		"ok":     resp.StatusCode >= 200 && resp.StatusCode < 300,
		"body":   string(body),
	}}, nil
}

func (m *Module) applyAuth(req *gohttp.Request, auth string, cfg Config) {
	if auth == "" {
		return
	}
	if cred, ok := cfg.Credentials[auth]; ok {
		switch cred.Type {
		case "bearer":
			req.Header.Set("Authorization", "Bearer "+cred.Token)
		case "basic":
			req.SetBasicAuth(cred.Username, cred.Password)
		case "api_key":
			h := cred.Header
			if h == "" {
				h = "X-API-Key"
			}
			req.Header.Set(h, cred.Token)
		}
		return
	}
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		req.Header.Set("Authorization", auth)
	}
}

func (m *Module) checkHost(cfg Config, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid url: %w", err)
	}
	host := u.Hostname()
	for _, b := range cfg.BlockedHosts {
		if strings.EqualFold(host, b) {
			return fmt.Errorf("host %q is blocked", host)
		}
	}
	if len(cfg.AllowedHosts) > 0 {
		for _, a := range cfg.AllowedHosts {
			if strings.EqualFold(host, a) {
				return nil
			}
		}
		return fmt.Errorf("host %q is not in the allowed list", host)
	}
	return nil
}

func flatHeaders(h gohttp.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		out[k] = strings.Join(v, ", ")
	}
	return out
}

func errResult(err error) tool.Result {
	return tool.Result{Success: false, Error: err.Error()}
}
