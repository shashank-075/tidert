//go:build live

package integration_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/tidert/tidert/harness/hostwire"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/config"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/server"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

const loadAppYAML = `schema_version: 1

app:
  app_id: %s
  name: Load Capacity
  version: "0.1.0"
  description: "Capacity probe: an agent that writes a file, runs a command and answers."
  author: "load@tide.local"
  category: "coding"

agents:
  - id: assistant
    role: assistant
    brain:
      provider: openai
      model: load-fake
      temperature: 0.2
      max_tokens: 512
      config:
        api_key: "sk-load"
    system_prompt: "You are a helpful assistant. Use your tools."
    modules:
      - filesystem
      - bash

tools:
  modules:
    filesystem:
      config:
        workspace: "."
        max_file_bytes: 1048576
    bash:
      config: {}
  capabilities:
    default_policy: auto
    grant:
      - module: filesystem
        tools: [read, write]
      - module: bash
        tools: [run]
`

type fakeLLM struct {
	delay   time.Duration
	calls   atomic.Int64
	active  atomic.Int64
	peak    atomic.Int64
	pathsMu sync.Mutex
	paths   map[string]int
}

func (f *fakeLLM) note(p string) {
	f.pathsMu.Lock()
	f.paths[p]++
	f.pathsMu.Unlock()
}

func (f *fakeLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.note(r.Method + " " + r.URL.Path)
	if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
		return
	}
	n := f.active.Add(1)
	defer f.active.Add(-1)
	for {
		p := f.peak.Load()
		if n <= p || f.peak.CompareAndSwap(p, n) {
			break
		}
	}
	f.calls.Add(1)
	var req struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &req)
	toolTurns := 0
	for _, m := range req.Messages {
		if m.Role == "tool" {
			toolTurns++
		}
	}
	find := func(parts ...string) string {
		for _, t := range req.Tools {
			name := strings.ToLower(t.Function.Name)
			ok := true
			for _, p := range parts {
				if !strings.Contains(name, p) {
					ok = false
					break
				}
			}
			if ok {
				return t.Function.Name
			}
		}
		return ""
	}
	var toolName, toolArgs string
	switch toolTurns {
	case 0:
		if n := find("write"); n != "" {
			toolName, toolArgs = n, `{"path":"note.txt","content":"capacity probe\nline two\n"}`
		}
	case 1:
		if n := find("bash", "run"); n != "" {
			toolName, toolArgs = n, `{"command":"ls -la && wc -l note.txt && echo probe-ok"}`
		}
	}
	time.Sleep(f.delay)
	id := fmt.Sprintf("chatcmpl-%d", f.calls.Load())
	created := time.Now().Unix()
	chunk := func(delta map[string]any, finish any) []byte {
		b, _ := json.Marshal(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": req.Model,
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
		})
		return b
	}
	usage := map[string]any{"prompt_tokens": 800, "completion_tokens": 60, "total_tokens": 860}
	if !req.Stream {
		msg := map[string]any{"role": "assistant", "content": "LOAD_DONE the note is written and the command ran."}
		finish := "stop"
		if toolName != "" {
			msg = map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
				"id": "call_" + id, "type": "function", "function": map[string]any{"name": toolName, "arguments": toolArgs}}}}
			finish = "tool_calls"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "object": "chat.completion", "created": created, "model": req.Model,
			"choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}}, "usage": usage})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	fl, _ := w.(http.Flusher)
	send := func(b []byte) {
		_, _ = w.Write([]byte("data: "))
		_, _ = w.Write(b)
		_, _ = w.Write([]byte("\n\n"))
		if fl != nil {
			fl.Flush()
		}
	}
	send(chunk(map[string]any{"role": "assistant", "content": ""}, nil))
	if toolName != "" {
		send(chunk(map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "call_" + id, "type": "function",
			"function": map[string]any{"name": toolName, "arguments": toolArgs}}}}, nil))
		send(chunk(map[string]any{}, "tool_calls"))
	} else {
		for _, word := range strings.Fields("LOAD_DONE the note is written and the command ran fine.") {
			send(chunk(map[string]any{"content": word + " "}, nil))
		}
		send(chunk(map[string]any{}, "stop"))
	}
	b, _ := json.Marshal(map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": req.Model, "choices": []any{}, "usage": usage})
	send(b)
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	if fl != nil {
		fl.Flush()
	}
}

type loadIssuer struct {
	key *rsa.PrivateKey
	iss string
	aud string
}

func (li *loadIssuer) jwks(w http.ResponseWriter, _ *http.Request) {
	e := big.NewInt(int64(li.key.E)).Bytes()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{
		"kty": "RSA", "kid": "load", "alg": "RS256", "use": "sig",
		"n": base64.RawURLEncoding.EncodeToString(li.key.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(e),
	}}})
}

func (li *loadIssuer) token(sub string, roles ...string) string {
	claims := jwt.MapClaims{
		"sub": sub, "iss": li.iss, "aud": li.aud, "email": sub + "@load.test", "name": sub,
		"iat": time.Now().Unix(), "exp": time.Now().Add(6 * time.Hour).Unix(), "roles": roles,
	}
	t := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	t.Header["kid"] = "load"
	s, err := t.SignedString(li.key)
	if err != nil {
		panic(err)
	}
	return s
}

type loadClient struct {
	base string
	htc  *http.Client
}

func (c *loadClient) do(method, path, token string, body any) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.htc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, nil
}

func procRSSKB(pid int) int64 {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(l, "VmRSS:"); ok {
			f := strings.Fields(rest)
			if len(f) > 0 {
				n, _ := strconv.ParseInt(f[0], 10, 64)
				return n
			}
		}
	}
	return 0
}

func procStat(pid int) (ppid int, cpuTicks int64) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0
	}
	s := string(b)
	i := strings.LastIndex(s, ")")
	if i < 0 {
		return 0, 0
	}
	f := strings.Fields(s[i+2:])
	if len(f) < 13 {
		return 0, 0
	}
	ppid, _ = strconv.Atoi(f[1])
	ut, _ := strconv.ParseInt(f[11], 10, 64)
	st, _ := strconv.ParseInt(f[12], 10, 64)
	return ppid, ut + st
}

func children(pid int) []int {
	ents, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range ents {
		p, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if pp, _ := procStat(p); pp == pid {
			out = append(out, p)
		}
	}
	return out
}

type sample struct {
	daemonRSS, workersRSS int64
	cpuTicks              int64
	goroutines            int
}

func takeSample() sample {
	self := os.Getpid()
	s := sample{daemonRSS: procRSSKB(self), goroutines: runtime.NumGoroutine()}
	_, s.cpuTicks = procStat(self)
	for _, c := range children(self) {
		s.workersRSS += procRSSKB(c)
		_, t := procStat(c)
		s.cpuTicks += t
	}
	return s
}

func pct(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	i := int(float64(len(d)-1) * p)
	return d[i]
}

func finalText(bus *sessionstore.Bus, sid string) (string, bool) {
	state, err := bus.State(sid)
	if err != nil || state == nil {
		return "", false
	}
	state.RLock()
	defer state.RUnlock()
	var sb strings.Builder
	for _, m := range state.Messages {
		if m.Role != "assistant" {
			continue
		}
		for _, p := range m.Parts {
			if p.Type == sessionstore.PartTypeText {
				sb.WriteString(p.Text)
			}
		}
	}
	t := sb.String()
	return t, strings.Contains(t, "LOAD_DONE")
}

func TestLive_LoadCapacity(t *testing.T) {
	if os.Getenv("TIDE_LOAD") != "1" {
		t.Skip("TIDE_LOAD not set")
	}
	stages := []int{10, 50, 100, 200, 500}
	if v := os.Getenv("LOAD_STAGES"); v != "" {
		stages = nil
		for _, s := range strings.Split(v, ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n > 0 {
				stages = append(stages, n)
			}
		}
	}
	delay := 1500 * time.Millisecond
	if v := os.Getenv("LOAD_LLM_DELAY"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			delay = d
		}
	}

	llm := &fakeLLM{delay: delay, paths: map[string]int{}}
	llmSrv := httptest.NewServer(llm)
	defer llmSrv.Close()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer := &loadIssuer{key: key, aud: "tide"}
	authPaths := map[string]int{}
	var authMu sync.Mutex
	authMux := http.NewServeMux()
	authMux.HandleFunc("/.well-known/jwks.json", issuer.jwks)
	authMux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		authMu.Lock()
		authPaths[r.Method+" "+r.URL.Path]++
		authMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	authSrv := httptest.NewServer(authMux)
	defer authSrv.Close()
	issuer.iss = authSrv.URL

	binDir := buildHTTPE2EBinaries(t)
	appRoot := t.TempDir()
	writeApp := func(appID string) (string, error) {
		dir := filepath.Join(appRoot, appID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		return dir, os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(fmt.Sprintf(loadAppYAML, appID)), 0o644)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)

	port := httpE2EPort(t)
	cfg := config.Defaults()
	cfg.Server.Host = "127.0.0.1"
	cfg.Server.Port = port
	cfg.Auth.Enabled = true
	cfg.Auth.DevMode = false
	cfg.Auth.Issuer = issuer.iss
	cfg.Auth.Audience = issuer.aud
	cfg.Auth.JWKSURL = authSrv.URL + "/.well-known/jwks.json"
	cfg.Auth.UserIDClaim = "sub"
	cfg.Auth.ServiceURL = authSrv.URL
	if dsn := os.Getenv("LOAD_PG_DSN"); dsn != "" {
		cfg.Database.Driver = "postgres"
		cfg.Database.DSN = dsn
		cfg.Database.MaxOpenConns = 50
		cfg.Database.MaxIdleConns = 10
	} else {
		cfg.Database.DSN = filepath.Join(t.TempDir(), "load.db")
	}
	cfg.Sessions.Root = filepath.Join(home, "sessions")
	cfg.Sessions.NumShards = 64
	cfg.Apps.Root = filepath.Join(home, "apps")
	cfg.Logging.Level = "error"
	cfg.Limits.HTTPPerIPRPS = 0
	cfg.Limits.HTTPPerIPBurst = 0
	cfg.Limits.EmbedSessionRPS = 0
	cfg.Limits.EmbedSessionBurst = 0
	cfg.Workers.LLM.Count = 4
	cfg.Workers.LLM.BinaryPath = filepath.Join(binDir, workerBinName("tide-worker-llm"))
	cfg.Workers.LLM.GatewayURL = llmSrv.URL + "/v1"
	cfg.Workers.LLM.StartTimeout = 30 * time.Second

	d, err := server.Build(&cfg, hostwire.Build)
	if err != nil {
		t.Fatalf("server.Build: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startErr := make(chan error, 1)
	go func() { startErr <- d.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-startErr:
		case <-time.After(15 * time.Second):
		}
	})

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &loadClient{base: base, htc: &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{MaxIdleConns: 4000, MaxIdleConnsPerHost: 4000, MaxConnsPerHost: 0}}}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := http.Get(base + "/ready"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && d.Engine() != nil && d.LLM() != nil {
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if d.Engine() == nil || d.LLM() == nil {
		t.Fatal("daemon never became ready")
	}

	runtime.GC()
	idle := takeSample()
	t.Logf("idle daemon: rss=%d MB workers=%d MB goroutines=%d", idle.daemonRSS>>10, idle.workersRSS>>10, idle.goroutines)

	type row struct {
		n, ok, failed           int
		p50, p95, max, wall     time.Duration
		peakDaemon, peakWorkers int64
		retainedDaemon          int64
		cpuCores                float64
		peakGoroutines          int
		llmPeak                 int64
		firstErr                string
	}
	var rows []row
	userSeq := 0
	for _, n := range stages {
		type user struct{ tok, app string }
		users := make([]user, n)
		installStart := time.Now()
		var iwg sync.WaitGroup
		sem := make(chan struct{}, 16)
		var installFail atomic.Int64
		var installErr atomic.Value
		for i := range users {
			userSeq++
			appID := fmt.Sprintf("load-u%d", userSeq)
			users[i] = user{tok: issuer.token(fmt.Sprintf("load-user-%d", userSeq), "user"), app: appID}
			iwg.Add(1)
			go func(u user) {
				defer iwg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				dir, err := writeApp(u.app)
				if err == nil {
					var code int
					var body []byte
					code, body, err = client.do("POST", "/api/apps/install", u.tok, map[string]any{"source": dir})
					if err == nil && code != http.StatusOK {
						err = fmt.Errorf("install %d %s", code, truncate(body))
					}
				}
				if err != nil {
					installFail.Add(1)
					installErr.CompareAndSwap(nil, err.Error())
				}
			}(users[i])
		}
		iwg.Wait()
		if installFail.Load() > 0 {
			t.Fatalf("stage %d: %d installs failed: %v", n, installFail.Load(), installErr.Load())
		}
		t.Logf("stage %d: %d apps installed in %s", n, n, time.Since(installStart).Round(time.Millisecond))
		llm.peak.Store(0)
		stop := make(chan struct{})
		var peakMu sync.Mutex
		peak := takeSample()
		go func() {
			tk := time.NewTicker(500 * time.Millisecond)
			defer tk.Stop()
			for {
				select {
				case <-stop:
					return
				case <-tk.C:
					s := takeSample()
					peakMu.Lock()
					peak.daemonRSS = max(peak.daemonRSS, s.daemonRSS)
					peak.workersRSS = max(peak.workersRSS, s.workersRSS)
					peak.goroutines = max(peak.goroutines, s.goroutines)
					peakMu.Unlock()
				}
			}
		}()
		before := takeSample()
		start := time.Now()
		var wg sync.WaitGroup
		var mu sync.Mutex
		var lat []time.Duration
		failed := 0
		firstErr := ""
		fail := func(msg string) {
			mu.Lock()
			failed++
			if firstErr == "" {
				firstErr = msg
			}
			mu.Unlock()
		}
		for _, u := range users {
			tok, appPath := u.tok, "/api/apps/"+u.app
			wg.Add(1)
			go func() {
				defer wg.Done()
				t0 := time.Now()
				code, body, err := client.do("POST", appPath+"/sessions", tok, map[string]any{"title": "load"})
				if err != nil || code != http.StatusCreated {
					fail(fmt.Sprintf("create session: %d %s %v", code, truncate(body), err))
					return
				}
				var created map[string]any
				_ = json.Unmarshal(body, &created)
				sid, _ := created["session_id"].(string)
				code, body, err = client.do("POST", appPath+"/sessions/"+sid+"/messages", tok, map[string]any{
					"content": "Write a short note in note.txt, then list the folder and tell me what you did.",
				})
				if err != nil || code != http.StatusCreated {
					fail(fmt.Sprintf("post message: %d %s %v", code, truncate(body), err))
					return
				}
				until := time.Now().Add(5 * time.Minute)
				for time.Now().Before(until) {
					if _, ok := finalText(d.SessionStore(), sid); ok {
						if os.Getenv("LOAD_DUMP") == "1" {
							dumpSessionEvents(t, d.SessionStore(), sid)
						}
						mu.Lock()
						lat = append(lat, time.Since(t0))
						mu.Unlock()
						return
					}
					time.Sleep(250 * time.Millisecond)
				}
				txt, _ := finalText(d.SessionStore(), sid)
				fail("no final answer within 5 min: " + truncate([]byte(txt)))
			}()
		}
		wg.Wait()
		wall := time.Since(start)
		close(stop)
		after := takeSample()
		notes := 0
		var firstNote string
		_ = filepath.WalkDir(filepath.Join(home, ".tide", "workdirs"), func(p string, de os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if !de.IsDir() && de.Name() == "note.txt" {
				if b, rerr := os.ReadFile(p); rerr == nil && strings.Contains(string(b), "capacity probe") {
					notes++
					if firstNote == "" {
						firstNote = p
					}
				}
			}
			return nil
		})
		t.Logf("stage %d: %d note.txt files really written by the tools so far (cumulative), e.g. %s", n, notes, firstNote)
		runtime.GC()
		time.Sleep(time.Second)
		settled := takeSample()
		hz := 100.0
		r := row{
			n: n, ok: len(lat), failed: failed, wall: wall,
			p50: pct(lat, 0.5), p95: pct(lat, 0.95), max: pct(lat, 1),
			peakDaemon: peak.daemonRSS, peakWorkers: peak.workersRSS, peakGoroutines: peak.goroutines,
			retainedDaemon: settled.daemonRSS,
			cpuCores:       float64(after.cpuTicks-before.cpuTicks) / hz / wall.Seconds(),
			llmPeak:        llm.peak.Load(), firstErr: firstErr,
		}
		rows = append(rows, r)
		t.Logf("stage %d: ok=%d failed=%d wall=%s p50=%s p95=%s max=%s peakRSS=%dMB workers=%dMB retained=%dMB cpu=%.2f cores goroutines=%d llm-concurrent=%d err=%q",
			n, r.ok, r.failed, r.wall.Round(time.Millisecond), r.p50.Round(time.Millisecond), r.p95.Round(time.Millisecond), r.max.Round(time.Millisecond),
			r.peakDaemon>>10, r.peakWorkers>>10, r.retainedDaemon>>10, r.cpuCores, r.peakGoroutines, r.llmPeak, r.firstErr)
		if failed > n/2 {
			t.Logf("more than half failed at %d concurrent sessions, stopping", n)
			break
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "| sessions | ok | failed | p50 | p95 | max | peak daemon MB | peak workers MB | retained MB | CPU cores | goroutines | LLM concurrent |\n|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range rows {
		fmt.Fprintf(&sb, "| %d | %d | %d | %s | %s | %s | %d | %d | %d | %.2f | %d | %d |\n", r.n, r.ok, r.failed,
			r.p50.Round(10*time.Millisecond), r.p95.Round(10*time.Millisecond), r.max.Round(10*time.Millisecond),
			r.peakDaemon>>10, r.peakWorkers>>10, r.retainedDaemon>>10, r.cpuCores, r.peakGoroutines, r.llmPeak)
	}
	t.Logf("\n%s", sb.String())
	authMu.Lock()
	t.Logf("auth service calls: %v", authPaths)
	authMu.Unlock()
	llm.pathsMu.Lock()
	t.Logf("gateway calls: %v", llm.paths)
	llm.pathsMu.Unlock()
	if out := os.Getenv("LOAD_OUT"); out != "" {
		_ = os.WriteFile(out, []byte(sb.String()), 0o644)
	}
}

func truncate(b []byte) string {
	if len(b) > 300 {
		return string(b[:300])
	}
	return string(b)
}
