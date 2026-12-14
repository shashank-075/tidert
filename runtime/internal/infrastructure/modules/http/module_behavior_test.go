package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/workdir"
	"github.com/tidert/tidert/runtime/internal/platform/safehttp"
)

func mustInit(t *testing.T, allowPrivate bool) *Module {
	t.Helper()
	m := New()
	cfg := map[string]any{}
	if allowPrivate {
		cfg["allow_private_hosts"] = true
	}
	if err := m.Init(context.Background(), cfg); err != nil {
		t.Fatalf("init: %v", err)
	}
	return m
}

func asInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return -1
	}
}

func invoke(t *testing.T, m *Module, toolName string, raw map[string]any) (success bool, data map[string]any, errMsg string, callErr error) {
	t.Helper()
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	switch toolName {
	case "get":
		r, e := m.doRequest(context.Background(), "GET", b)
		data, _ = r.Data.(map[string]any)
		return r.Success, data, r.Error, e
	case "post":
		r, e := m.doRequest(context.Background(), "POST", b)
		data, _ = r.Data.(map[string]any)
		return r.Success, data, r.Error, e
	case "download":
		r, e := m.download(context.Background(), b)
		data, _ = r.Data.(map[string]any)
		return r.Success, data, r.Error, e
	case "upload":
		r, e := m.upload(context.Background(), b)
		data, _ = r.Data.(map[string]any)
		return r.Success, data, r.Error, e
	case "request":
		r, e := m.request(context.Background(), b)
		data, _ = r.Data.(map[string]any)
		return r.Success, data, r.Error, e
	default:
		t.Fatalf("unknown tool %q", toolName)
	}
	return
}

func TestGetJSONRoundTrip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method=%s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hello":"world","n":42}`))
	}))
	defer srv.Close()

	m := mustInit(t, true)
	ok, data, errMsg, callErr := invoke(t, m, "get", map[string]any{"url": srv.URL})
	if callErr != nil || !ok {
		t.Fatalf("get failed: ok=%v err=%v msg=%q", ok, callErr, errMsg)
	}
	if asInt(data["status"]) != 200 {
		t.Fatalf("status=%v", data["status"])
	}
	if data["ok"] != true {
		t.Fatalf("ok field=%v", data["ok"])
	}
	j, _ := data["json"].(map[string]any)
	if j["hello"] != "world" {
		t.Fatalf("json parse missing: %#v", data["json"])
	}
}

func TestCallsReuseTheirConnection(t *testing.T) {
	var opened atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			opened.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	m := mustInit(t, true)
	for i := 0; i < 20; i++ {
		if ok, _, errMsg, err := invoke(t, m, "get", map[string]any{"url": srv.URL}); err != nil || !ok {
			t.Fatalf("call %d failed: %v %q", i, err, errMsg)
		}
	}
	if n := opened.Load(); n != 1 {
		t.Fatalf("20 calls to one server opened %d connections, want 1", n)
	}
}

func TestPostBodyAndAuthBearer(t *testing.T) {
	var gotAuth, gotBody, gotCT string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotCT = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":1}`))
	}))
	defer srv.Close()

	m := New()
	if err := m.Init(context.Background(), map[string]any{
		"allow_private_hosts": true,
		"credentials": map[string]any{
			"api": map[string]any{"type": "bearer", "token": "sekrit"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	ok, data, errMsg, callErr := invoke(t, m, "post", map[string]any{
		"url":  srv.URL,
		"body": `{"x":1}`,
		"auth": "api",
	})
	if callErr != nil || !ok {
		t.Fatalf("post failed: %v %q", callErr, errMsg)
	}
	if gotAuth != "Bearer sekrit" {
		t.Fatalf("auth=%q", gotAuth)
	}
	if gotBody != `{"x":1}` {
		t.Fatalf("body=%q", gotBody)
	}
	if !strings.Contains(gotCT, "application/json") {
		t.Fatalf("content-type=%q", gotCT)
	}
	if asInt(data["status"]) != 201 {
		t.Fatalf("status=%v", data["status"])
	}
}

func TestDownloadWritesFile(t *testing.T) {
	payload := []byte("\x89PNG\r\nfake-image-bytes-0123456789")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	out := filepath.Join(dir, "assets", "hero.png")
	m := mustInit(t, true)

	ok, data, errMsg, callErr := invoke(t, m, "download", map[string]any{
		"url":  srv.URL + "/hero.png",
		"path": out,
	})
	if callErr != nil || !ok {
		t.Fatalf("download failed: %v %q", callErr, errMsg)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read downloaded: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf("payload mismatch: got %q want %q", got, payload)
	}
	if asInt(data["bytes"]) != len(payload) {
		t.Fatalf("bytes=%v want %d", data["bytes"], len(payload))
	}
	if asInt(data["status"]) != 200 {
		t.Fatalf("status=%v", data["status"])
	}
}

// TestDownloadSurvivesSlowSteadyTransfer reproduces the live bug reported
// against this session's work: a slow (~0.45 MB/s observed) but healthy
// connection was killed with "context deadline exceeded" because download()
// used to share clientFor's http.Client{Timeout}, which bounds the ENTIRE
// request including reading the response body - so any transfer slower than
// that fixed timeout always died, no matter how small each individual delay
// was. Here the cumulative transfer time comfortably exceeds the (shrunk)
// idle timeout, while every individual gap between chunks stays under it -
// proving the download is no longer bounded by total wall-clock time.
func TestDownloadSurvivesSlowSteadyTransfer(t *testing.T) {
	oldIdle := downloadIdleTimeout
	downloadIdleTimeout = 150 * time.Millisecond
	defer func() { downloadIdleTimeout = oldIdle }()

	const chunks = 5
	const gap = 80 * time.Millisecond // < idle timeout, so no single gap trips it
	var want strings.Builder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl := w.(http.Flusher)
		for i := 0; i < chunks; i++ {
			fmt.Fprintf(w, "chunk-%d-", i)
			fl.Flush()
			time.Sleep(gap)
		}
	}))
	defer srv.Close()
	for i := 0; i < chunks; i++ {
		fmt.Fprintf(&want, "chunk-%d-", i)
	}

	dir := t.TempDir()
	out := filepath.Join(dir, "slow.bin")
	m := mustInit(t, true)

	start := time.Now()
	ok, _, errMsg, callErr := invoke(t, m, "download", map[string]any{"url": srv.URL, "path": out})
	elapsed := time.Since(start)
	if callErr != nil || !ok {
		t.Fatalf("download failed after %s: %v %q", elapsed, callErr, errMsg)
	}
	// chunks*gap is comfortably past the shrunk idle timeout - if the old
	// whole-request-timeout bug were still present (bounded near the idle
	// timeout instead of per-gap), this transfer would never have completed.
	if elapsed < chunks*gap {
		t.Fatalf("test invalid: finished in %s, faster than the server's own %s of sleeps", elapsed, chunks*gap)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read downloaded: %v", err)
	}
	if string(got) != want.String() {
		t.Fatalf("payload mismatch: got %q want %q", got, want.String())
	}
}

// TestDownloadAbortsOnRealStall proves a stall (no bytes, ever, on every
// attempt) is not retried forever: it's transient, so it gets retried up to
// maxDownloadRetries like any other connection error, but a connection that
// NEVER recovers must still eventually fail rather than hang or retry
// indefinitely.
func TestDownloadAbortsOnRealStall(t *testing.T) {
	oldIdle, oldRetries, oldBackoff := downloadIdleTimeout, maxDownloadRetries, downloadRetryBackoff
	downloadIdleTimeout = 50 * time.Millisecond
	maxDownloadRetries = 3
	downloadRetryBackoff = func(int) time.Duration { return 10 * time.Millisecond }
	defer func() {
		downloadIdleTimeout, maxDownloadRetries, downloadRetryBackoff = oldIdle, oldRetries, oldBackoff
	}()

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte("x"))
		w.(http.Flusher).Flush()
		// Wait for the client to disconnect (our idle timeout closing the
		// body) instead of blocking forever - otherwise httptest.Server.Close
		// would itself hang waiting for this handler to return.
		<-r.Context().Done()
	}))
	defer srv.Close()

	dir := t.TempDir()
	out := filepath.Join(dir, "stall.bin")
	m := mustInit(t, true)

	start := time.Now()
	ok, _, errMsg, callErr := invoke(t, m, "download", map[string]any{"url": srv.URL, "path": out})
	elapsed := time.Since(start)
	if ok || callErr == nil {
		t.Fatalf("expected a stalled download to eventually fail, ok=%v (after %s)", ok, elapsed)
	}
	if !strings.Contains(errMsg, "stalled") {
		t.Fatalf("errMsg=%q, want it to mention the stall", errMsg)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("took %s to give up, want near maxDownloadRetries * idle timeout", elapsed)
	}
	if got := requests.Load(); got != int32(maxDownloadRetries) {
		t.Fatalf("server saw %d requests, want exactly maxDownloadRetries=%d (proves it actually retried)", got, maxDownloadRetries)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("must not leave a partial file after retries are exhausted, err=%v", err)
	}
}

// TestDownloadResumesAfterConnectionDrop is the actual "unstable connection"
// scenario: the server accepts the request, starts sending a 200 response,
// then the TCP connection is yanked mid-body (not a clean EOF - a real
// network drop). Without resume, that discards everything and restarts from
// scratch on retry; with it, the retry sends Range: bytes=<written>- and the
// server's 206 response is appended to what's already on disk.
func TestDownloadResumesAfterConnectionDrop(t *testing.T) {
	oldBackoff := downloadRetryBackoff
	downloadRetryBackoff = func(int) time.Duration { return 5 * time.Millisecond }
	defer func() { downloadRetryBackoff = oldBackoff }()

	payload := []byte(strings.Repeat("tide-resume-payload-", 400)) // ~9.6KB
	var requests atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		if n == 1 {
			// Simulate a real drop: write part of the body, then sever the raw
			// TCP connection instead of returning cleanly - the client must see
			// a genuine read error, not io.EOF.
			half := len(payload) / 2
			w.WriteHeader(http.StatusOK)
			w.Write(payload[:half])
			w.(http.Flusher).Flush()
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Fatal("test server's ResponseWriter doesn't support hijacking")
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Fatalf("hijack: %v", err)
			}
			conn.Close()
			return
		}
		rangeHeader := r.Header.Get("Range")
		if rangeHeader == "" {
			t.Fatalf("retry request %d arrived without a Range header - resume didn't happen", n)
		}
		var from int
		if _, err := fmt.Sscanf(rangeHeader, "bytes=%d-", &from); err != nil {
			t.Fatalf("unparseable Range header %q: %v", rangeHeader, err)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(payload)-1, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[from:])
	}))
	defer srv.Close()

	dir := t.TempDir()
	out := filepath.Join(dir, "resumed.bin")
	m := mustInit(t, true)

	ok, data, errMsg, callErr := invoke(t, m, "download", map[string]any{"url": srv.URL, "path": out})
	if callErr != nil || !ok {
		t.Fatalf("download failed despite resume support: %v %q", callErr, errMsg)
	}
	if requests.Load() < 2 {
		t.Fatalf("server saw %d requests, want at least 2 (initial + resumed retry)", requests.Load())
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read resumed download: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf("resumed content mismatch: got %d bytes, want %d", len(got), len(payload))
	}
	if asInt(data["bytes"]) != len(payload) {
		t.Fatalf("bytes=%v want %d", data["bytes"], len(payload))
	}
}

func TestDownloadRejectsOversizedBody(t *testing.T) {
	old := maxDownloadBody
	maxDownloadBody = 100
	defer func() { maxDownloadBody = old }()

	payload := strings.Repeat("x", 500) // well past the 100-byte test cap
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()

	dir := t.TempDir()
	out := filepath.Join(dir, "toolarge.bin")
	m := mustInit(t, true)

	ok, _, errMsg, callErr := invoke(t, m, "download", map[string]any{
		"url":  srv.URL,
		"path": out,
	})
	if ok || callErr == nil {
		t.Fatalf("expected download to fail past the size limit, ok=%v", ok)
	}
	if !strings.Contains(errMsg, "exceeds") {
		t.Fatalf("msg=%q, want it to mention the limit", errMsg)
	}
	// A truncated file silently reporting success is worse than an error -
	// it must not exist at all once rejected, not a partial write.
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("must not leave a partial file on oversize rejection, err=%v", err)
	}
}

func TestDownloadDefaultsToDownloadsInWorkdir(t *testing.T) {
	payload := []byte("logo-bytes")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	wd := t.TempDir()
	pp := workdir.NewPolicy(workdir.Options{Root: wd, Home: t.TempDir()})
	ctx := workdir.WithPathPolicy(context.Background(), pp)
	m := mustInit(t, true)

	b, _ := json.Marshal(map[string]any{"url": srv.URL + "/brand/logo.png"})
	r, err := m.download(ctx, b)
	if err != nil || !r.Success {
		t.Fatalf("download: %v %v", err, r.Error)
	}
	data, _ := r.Data.(map[string]any)
	rel, _ := data["path"].(string)
	if rel != "downloads/logo.png" {
		t.Fatalf("path=%q want downloads/logo.png", rel)
	}
	if note, _ := data["note"].(string); !strings.Contains(note, "downloads/logo.png") {
		t.Fatalf("note must tell agent the path: %q", note)
	}
	got, err := os.ReadFile(filepath.Join(wd, "downloads", "logo.png"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Fatalf("got %q", got)
	}
}

func TestUploadMultipart(t *testing.T) {
	var gotName, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse: %v", err)
			w.WriteHeader(400)
			return
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			t.Errorf("formfile: %v", err)
			w.WriteHeader(400)
			return
		}
		defer f.Close()
		gotName = hdr.Filename
		b, _ := io.ReadAll(f)
		gotBody = string(b)
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"stored":true}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	src := filepath.Join(dir, "logo.svg")
	if err := os.WriteFile(src, []byte("<svg/>"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := mustInit(t, true)
	ok, data, errMsg, callErr := invoke(t, m, "upload", map[string]any{
		"url":  srv.URL + "/upload",
		"path": src,
	})
	if callErr != nil || !ok {
		t.Fatalf("upload failed: %v %q", callErr, errMsg)
	}
	if gotName != "logo.svg" || gotBody != "<svg/>" {
		t.Fatalf("upload shape name=%q body=%q", gotName, gotBody)
	}
	if data["ok"] != true {
		t.Fatalf("ok=%v", data["ok"])
	}
}

func TestAllowedHostsBlocksOthers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	m := New()
	if err := m.Init(context.Background(), map[string]any{
		"allow_private_hosts": true,
		"allowed_hosts":       []any{"only.example"},
	}); err != nil {
		t.Fatal(err)
	}

	ok, _, errMsg, callErr := invoke(t, m, "get", map[string]any{"url": srv.URL})
	if ok || callErr == nil {
		t.Fatalf("expected allowlist reject, ok=%v err=%v msg=%q", ok, callErr, errMsg)
	}
	if !strings.Contains(errMsg, "not in the allowed list") {
		t.Fatalf("msg=%q", errMsg)
	}
}

func TestBlockedHosts(t *testing.T) {
	m := New()
	if err := m.Init(context.Background(), map[string]any{
		"allow_private_hosts": true,
		"blocked_hosts":       []any{"evil.test"},
	}); err != nil {
		t.Fatal(err)
	}
	ok, _, errMsg, callErr := invoke(t, m, "get", map[string]any{"url": "https://evil.test/x"})
	if ok || callErr == nil {
		t.Fatalf("expected block, ok=%v err=%v", ok, callErr)
	}
	if !strings.Contains(errMsg, "blocked") {
		t.Fatalf("msg=%q", errMsg)
	}
}

func TestSSRFBlocksLocalhostByDefault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("secret"))
	}))
	defer srv.Close()

	m := mustInit(t, false)
	ok, _, errMsg, callErr := invoke(t, m, "get", map[string]any{"url": srv.URL})
	if ok {
		t.Fatalf("localhost must be blocked by SSRF guard, data leaked")
	}
	if callErr == nil {
		t.Fatal("expected dial/ssrf error")
	}
	joined := callErr.Error() + " " + errMsg
	if !errors.Is(callErr, safehttp.ErrBlockedHost) &&
		!strings.Contains(joined, "blocked") &&
		!strings.Contains(joined, "forbidden address") {
		t.Fatalf("expected SSRF error, got err=%v msg=%q", callErr, errMsg)
	}
}

func TestDownloadFailsOnHTTP404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		_, _ = w.Write([]byte("not found"))
	}))
	defer srv.Close()

	dir := t.TempDir()
	out := filepath.Join(dir, "missing.bin")
	m := mustInit(t, true)
	ok, _, errMsg, callErr := invoke(t, m, "download", map[string]any{
		"url":  srv.URL,
		"path": out,
	})
	if ok || callErr == nil {
		t.Fatalf("expected download to fail on 404, ok=%v err=%v", ok, callErr)
	}
	if !strings.Contains(errMsg, "HTTP 404") {
		t.Fatalf("msg=%q", errMsg)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("must not leave a file on failed download, err=%v", err)
	}
}

func TestRedirectRespectsBlockedHosts(t *testing.T) {
	bounce := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.test/leak", http.StatusFound)
	}))
	defer bounce.Close()

	m := New()
	if err := m.Init(context.Background(), map[string]any{
		"allow_private_hosts": true,
		"blocked_hosts":       []any{"evil.test"},
	}); err != nil {
		t.Fatal(err)
	}

	ok, _, errMsg, callErr := invoke(t, m, "get", map[string]any{"url": bounce.URL})
	if ok || callErr == nil {
		t.Fatalf("redirect onto blocked host must fail, ok=%v err=%v msg=%q", ok, callErr, errMsg)
	}
	joined := errMsg
	if callErr != nil {
		joined += " " + callErr.Error()
	}
	if !strings.Contains(joined, "blocked") {
		t.Fatalf("expected blocked-host error, got %q", joined)
	}
}

func TestHTTPErrorStillToolSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		_, _ = w.Write([]byte("boom"))
	}))
	defer srv.Close()

	m := mustInit(t, true)
	ok, data, _, callErr := invoke(t, m, "get", map[string]any{"url": srv.URL})
	if callErr != nil || !ok {
		t.Fatalf("tool-level failure unexpected: %v", callErr)
	}
	if data["ok"] != false {
		t.Fatalf("ok should be false for 500, got %v", data["ok"])
	}
	if asInt(data["status"]) != 500 {
		t.Fatalf("status=%v", data["status"])
	}
}

func TestInlineBearerAuth(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		w.WriteHeader(204)
	}))
	defer srv.Close()

	m := mustInit(t, true)
	ok, _, _, callErr := invoke(t, m, "get", map[string]any{
		"url":  srv.URL,
		"auth": "Bearer tok-123",
	})
	if callErr != nil || !ok {
		t.Fatalf("failed: %v", callErr)
	}
	if got != "Bearer tok-123" {
		t.Fatalf("auth=%q", got)
	}
}

func TestLiveDownloadPublicPNG(t *testing.T) {
	if os.Getenv("TIDE_LIVE_HTTP") != "1" {
		t.Skip("set TIDE_LIVE_HTTP=1 for real-network download probe")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "live.png")
	m := mustInit(t, false) // public internet — private hosts stay blocked
	ok, data, errMsg, callErr := invoke(t, m, "download", map[string]any{
		"url":  "https://httpbin.org/image/png",
		"path": out,
	})
	if callErr != nil || !ok {
		t.Fatalf("live download failed: %v %q", callErr, errMsg)
	}
	if asInt(data["status"]) != 200 {
		t.Fatalf("status=%v", data["status"])
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) < 100 || got[0] != 0x89 {
		t.Fatalf("not a PNG (%d bytes, first=%v)", len(got), got[:min(4, len(got))])
	}
	t.Logf("downloaded %d bytes to %s", len(got), out)
}

func TestRequestGenericMethod(t *testing.T) {
	var method string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		w.WriteHeader(200)
	}))
	defer srv.Close()

	m := mustInit(t, true)
	ok, _, _, callErr := invoke(t, m, "request", map[string]any{
		"method": "PATCH",
		"url":    srv.URL,
		"body":   `{}`,
	})
	if callErr != nil || !ok {
		t.Fatalf("failed: %v", callErr)
	}
	if method != http.MethodPatch {
		t.Fatalf("method=%q", method)
	}
}
