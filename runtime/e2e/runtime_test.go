//go:build e2e

// Package e2e runs the built runtime the way a product uses it: tided and the
// tide CLI from runtime/bin, a scripted model, and every call through the
// public API.
package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type runtime struct {
	t      *testing.T
	bin    string
	home   string
	url    string
	llm    *model
	cmd    *exec.Cmd
	exited chan struct{}
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// startRuntime starts tided in a fresh home with the public API on, and
// stops it when the test ends.
func startRuntime(t *testing.T) *runtime {
	t.Helper()
	return startRuntimeWith(t, "")
}

// startRuntimeWith starts a runtime whose config gets extra YAML appended.
func startRuntimeWith(t *testing.T, extra string) *runtime {
	t.Helper()
	bin, err := filepath.Abs(os.Getenv("TIDE_E2E_BIN"))
	if os.Getenv("TIDE_E2E_BIN") == "" || err != nil {
		t.Skip("TIDE_E2E_BIN is not set: build with make build and point it at runtime/bin")
	}
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".tide"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(home, ".tide", "config.yaml")
	if err := os.WriteFile(cfg, []byte("public_api:\n  enabled: true\n"+extra), 0o644); err != nil {
		t.Fatal(err)
	}
	llm := newModel()
	rt := &runtime{t: t, bin: bin, home: home, url: fmt.Sprintf("http://127.0.0.1:%d", freePort(t)), llm: llm}
	t.Cleanup(rt.llm.srv.Close)
	t.Cleanup(func() {
		rt.stop()
		if t.Failed() {
			b, _ := os.ReadFile(filepath.Join(home, "tided.log"))
			t.Logf("tided log:\n%s", lastLines(string(b), 400))
		}
	})
	rt.launch()
	return rt
}

// launch starts tided on the runtime's home and waits until it answers.
func (rt *runtime) launch() {
	rt.t.Helper()
	for attempt := 1; ; attempt++ {
		ok, portTaken := rt.start()
		if ok {
			return
		}
		if !portTaken || attempt == 5 {
			rt.t.Fatal("tided did not answer /health within 30s")
		}
		rt.url = fmt.Sprintf("http://127.0.0.1:%d", freePort(rt.t))
	}
}

func (rt *runtime) start() (ok, portTaken bool) {
	rt.t.Helper()
	logPath := filepath.Join(rt.home, "tided.log")
	var before int64
	if info, err := os.Stat(logPath); err == nil {
		before = info.Size()
	}
	logFile, _ := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	cmd := exec.Command(filepath.Join(rt.bin, "tided"), "-config", filepath.Join(rt.home, ".tide", "config.yaml"), "run")
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = rt.home, rt.env(), logFile, logFile
	if err := cmd.Start(); err != nil {
		rt.t.Fatal(err)
	}
	rt.cmd = cmd
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	rt.exited = exited
	probe := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := probe.Get(rt.url + "/health"); err == nil {
			resp.Body.Close()
			return true, false
		}
		select {
		case <-exited:
			rt.cmd, rt.exited = nil, nil
			b, _ := os.ReadFile(logPath)
			return false, int64(len(b)) > before && strings.Contains(string(b[before:]), "is already in use")
		case <-time.After(100 * time.Millisecond):
		}
	}
	return false, false
}

// stop ends tided gracefully, as an operator does.
func (rt *runtime) stop() {
	if rt.cmd == nil || rt.cmd.Process == nil {
		return
	}
	_ = rt.cmd.Process.Signal(os.Interrupt)
	select {
	case <-rt.exited:
	case <-time.After(15 * time.Second):
		_ = rt.cmd.Process.Kill()
		<-rt.exited
	}
	rt.cmd, rt.exited = nil, nil
}

// crash kills tided at once, as a power cut or an OOM kill does.
func (rt *runtime) crash() {
	if rt.cmd == nil || rt.cmd.Process == nil {
		return
	}
	_ = rt.cmd.Process.Kill()
	<-rt.exited
	rt.cmd, rt.exited = nil, nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func (rt *runtime) env() []string {
	return append(os.Environ(), "HOME="+rt.home, "TIDE_URL="+rt.url, "TIDE_SERVER__PORT="+rt.url[strings.LastIndex(rt.url, ":")+1:], "NO_COLOR=1")
}

func (rt *runtime) run(name string, args ...string) string {
	rt.t.Helper()
	cmd := exec.Command(filepath.Join(rt.bin, name), args...)
	cmd.Dir, cmd.Env = rt.home, rt.env()
	out, err := cmd.CombinedOutput()
	if err != nil {
		rt.t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return string(out)
}

// install writes an app whose agents use the scripted model, and installs it
// with the CLI. body is appended after the agents.
func (rt *runtime) install(appID, agents, body string) {
	rt.t.Helper()
	if agents == "" {
		agents = rt.agent("main", "worker", "")
	}
	dir := filepath.Join(rt.home, appID)
	manifest := fmt.Sprintf("schema_version: 1\napp: {app_id: %s, name: %s, version: \"0.1.0\"}\nruntime: {mode: conversation}\nagents:\n%s%s", appID, appID, agents, body)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		rt.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(manifest), 0o644); err != nil {
		rt.t.Fatal(err)
	}
	if out := rt.run("tide", "install", "./"+appID); !strings.Contains(out, "installed") {
		rt.t.Fatalf("install %s: %s", appID, out)
	}
}

func (rt *runtime) agent(id, role, extra string) string {
	return fmt.Sprintf("  - id: %s\n    role: %s\n%s    brain: {provider: openai, backend: openai_compat, model: mock, config: {api_key: k, base_url: %q}}\n    system_prompt: You are %s.\n", id, role, extra, rt.llm.url(), id)
}

func (rt *runtime) key(agents ...string) string {
	rt.t.Helper()
	args := []string{"-config", filepath.Join(rt.home, ".tide", "config.yaml"), "key", "create"}
	for _, a := range agents {
		args = append(args, "--agent", a)
	}
	return strings.Fields(rt.run("tided", args...))[0]
}

type call struct {
	key, user string
	headers   map[string]string
}

// do calls the API and decodes the JSON answer; user "" sends no Runtime-User.
func (rt *runtime) do(c call, method, path string, body any) (int, map[string]any) {
	rt.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, rt.url+path, r)
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	if c.user != "" {
		req.Header.Set("Runtime-User", c.user)
	}
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		rt.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	raw, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func (rt *runtime) messages(c call, conversation string) []map[string]any {
	rt.t.Helper()
	_, out := rt.do(c, "GET", "/v1/conversations/"+conversation+"/messages", nil)
	var msgs []map[string]any
	for _, m := range asList(out["data"]) {
		msgs = append(msgs, m)
	}
	return msgs
}

// waitFor polls cond until it holds or 20s pass.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func asList(v any) []map[string]any {
	items, _ := v.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func str(v any) string { s, _ := v.(string); return s }

func lastContent(msgs []map[string]any) string {
	if len(msgs) == 0 {
		return ""
	}
	return str(msgs[len(msgs)-1]["content"])
}
