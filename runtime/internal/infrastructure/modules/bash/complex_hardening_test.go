package bash

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	domainmodule "github.com/tidert/tidert/runtime/internal/domain/module"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"gopkg.in/yaml.v3"
)

func TestModule_HeadTailTruncationAndSpilloverFile(t *testing.T) {
	m := New()
	workdir := t.TempDir()
	if err := m.Init(context.Background(), map[string]any{
		"workdir":    workdir,
		"shell":      "bash",
		"max_output": 2048,
	}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if m.path == "" || m.kind != "bash" {
		t.Skip("no bash available")
	}
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = m.Stop(context.Background()) })

	// 1. Short command must NOT create a spillover file.
	shortRes := invoke(t, m, "spill", "echo quick_ok")
	if shortRes.OutputFile != "" {
		t.Fatalf("short output should not allocate spillover file, got %q", shortRes.OutputFile)
	}

	// 2. Verbose build output (>2KB) must keep BOTH head and tail AND spill full log to disk.
	cmd := `echo "BUILD_HEADER_START_MARKER"; i=0; while [ $i -lt 400 ]; do printf "middle_log_line_%04d_padding_abcdef0123456789\n" "$i"; i=$((i+1)); done; echo "FINAL_COMPILER_FAILURE_SUMMARY: undefined reference to symbol_xyz"`
	rr := invoke(t, m, "spill", cmd)
	if rr.OutputFile == "" {
		t.Fatalf("expected output_file on truncated output, got empty (stdout len=%d)", len(rr.Stdout))
	}
	t.Cleanup(func() { _ = os.Remove(rr.OutputFile) })

	if !strings.Contains(rr.Stdout, "BUILD_HEADER_START_MARKER") {
		t.Fatalf("head of output lost during truncation:\n%s", rr.Stdout)
	}
	if !strings.Contains(rr.Stdout, "[truncated ") {
		t.Fatalf("truncation marker missing:\n%s", rr.Stdout)
	}
	if !strings.Contains(rr.Stdout, "FINAL_COMPILER_FAILURE_SUMMARY: undefined reference to symbol_xyz") {
		t.Fatalf("tail of output (where compiler errors live) lost during truncation:\n%s", rr.Stdout)
	}

	fullBytes, err := os.ReadFile(rr.OutputFile)
	if err != nil {
		t.Fatalf("read spillover output_file %q: %v", rr.OutputFile, err)
	}
	full := string(fullBytes)
	for _, want := range []string{
		"BUILD_HEADER_START_MARKER",
		"middle_log_line_0000_padding",
		"middle_log_line_0200_padding",
		"middle_log_line_0399_padding",
		"FINAL_COMPILER_FAILURE_SUMMARY: undefined reference to symbol_xyz",
	} {
		if !strings.Contains(full, want) {
			t.Fatalf("spillover file missing %q (len=%d)", want, len(full))
		}
	}

	// Spillover lives outside workdir so workspace stays clean.
	entries, _ := os.ReadDir(workdir)
	if len(entries) != 0 {
		t.Fatalf("spillover polluted workspace directory: %v", entries)
	}
}

func TestModule_SetErrexitFailureNeverReportsFalseSuccessAndDoesNotPoisonSession(t *testing.T) {
	m := testModule(t)
	ctx := tool.WithIdentity(context.Background(), tool.Identity{AppID: "app", SessionID: "errexit"})

	// Case A: `set -e` that fails mid-script after printing stdout MUST fail (never ExitCode 0 / Success true).
	rawFail, _ := json.Marshal(runParams{Command: "set -e\necho step_one_done\nfalse\necho must_not_run"})
	resFail, err := m.run(ctx, rawFail)
	if err != nil {
		t.Fatalf("run transport err: %v", err)
	}
	rrFail := resFail.Data.(runResult)
	if resFail.Success || rrFail.ExitCode == 0 {
		t.Fatalf("set -e failure falsely reported success! success=%v exit=%d stdout=%q err=%q",
			resFail.Success, rrFail.ExitCode, rrFail.Stdout, resFail.Error)
	}
	if !strings.Contains(rrFail.Stdout, "step_one_done") || strings.Contains(rrFail.Stdout, "must_not_run") {
		t.Fatalf("unexpected stdout under set -e: %q", rrFail.Stdout)
	}

	// Session recovers cleanly on next call, and a succeeding `set -e` script does NOT poison future non-zero checks.
	rr1 := invoke(t, m, "errexit", "export PERSISTED_VAR=kept_alive\nset -e\necho build_green")
	if rr1.ExitCode != 0 || !strings.Contains(rr1.Stdout, "build_green") {
		t.Fatalf("succeeding set -e call failed: %+v", rr1)
	}
	rr2 := invoke(t, m, "errexit", "false; echo \"still_alive:$PERSISTED_VAR\"")
	if rr2.ExitCode != 0 || strings.TrimSpace(rr2.Stdout) != "still_alive:kept_alive" {
		t.Fatalf("set -e leaked into subsequent turn and killed session: exit=%d stdout=%q stderr=%q",
			rr2.ExitCode, rr2.Stdout, rr2.Stderr)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestModule_PTYSupportsInputAndMultiTurnStdinPipe(t *testing.T) {
	m := testModule(t)
	ctx := tool.WithIdentity(context.Background(), tool.Identity{AppID: "app", SessionID: "pty_in"})

	// 1. One-shot PTY + Input parameter + $TIDE_WORKDIR + relative Cwd.
	raw, _ := json.Marshal(runParams{
		Command:        `if [ -t 0 ]; then tty_flag=tty; else tty_flag=notty; fi; read ans; echo "$tty_flag:$ans:$(test -n "$TIDE_WORKDIR" && echo wd_ok)"`,
		Input:          "hello_pty\n",
		PTY:            true,
		TimeoutSeconds: 10,
	})
	res, err := m.run(ctx, raw)
	if err != nil {
		t.Fatalf("pty+input run err: %v", err)
	}
	rr := res.Data.(runResult)
	if strings.Contains(rr.Stdout, "[pty unavailable") {
		t.Skip("host environment has no PTY devices")
	}
	if !strings.Contains(rr.Stdout, "tty:hello_pty:wd_ok") {
		t.Fatalf("expected tty:hello_pty:wd_ok, got exit=%d stdout=%q stderr=%q", rr.ExitCode, rr.Stdout, rr.Stderr)
	}
	if rr.Cwd != "." {
		t.Fatalf("expected relative cwd '.', got %q", rr.Cwd)
	}

	// 2. Multi-turn interactive background PTY via StdinPipe + LiveSink.
	stdinR, stdinW := io.Pipe()
	defer stdinW.Close()
	live := &syncBuf{}
	bgCtx := tool.WithStdinPipe(tool.WithLiveSink(tool.WithBackground(ctx), live), stdinR)

	done := make(chan tool.Result, 1)
	rawLoop, _ := json.Marshal(runParams{
		Command:        `echo "REPL_READY"; while IFS= read -r line; do echo "ACK:$line"; [ "$line" = "quit" ] && break; done`,
		PTY:            true,
		TimeoutSeconds: 10,
	})
	go func() {
		r, _ := m.run(bgCtx, rawLoop)
		done <- r
	}()

	waitLive := func(sub string) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Contains(live.String(), sub) {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %q in live PTY output; got %q", sub, live.String())
	}

	waitLive("REPL_READY")
	_, _ = io.WriteString(stdinW, "step_alpha\n")
	waitLive("ACK:step_alpha")
	_, _ = io.WriteString(stdinW, "quit\n")

	select {
	case out := <-done:
		lrr := out.Data.(runResult)
		if lrr.ExitCode != 0 || !strings.Contains(lrr.Stdout, "ACK:step_alpha") || !strings.Contains(lrr.Stdout, "ACK:quit") {
			t.Fatalf("interactive PTY session failed: exit=%d stdout=%q", lrr.ExitCode, lrr.Stdout)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("interactive PTY session did not exit after 'quit'")
	}
}

func TestGuard_EscapedQuotesAndModernWatchers(t *testing.T) {
	// Escaped quotes inside -c / commit messages must NEVER false-positive on server or DOS hints.
	cleanComplex := []string{
		`python3 -c "import json; print(\"npm run dev && dir /B /S\")"`,
		`git commit -m "docs: explain \"vite\" and \"docker compose up\" workflow"`,
		`jq -r ".scripts | \"npm start\"" package.json`,
		`docker compose up -d`,
		`docker compose -f docker-compose.prod.yml up --build -d`,
		`docker-compose up --abort-on-container-exit`,
		`docker compose up --wait`,
		`tsc -p tsconfig.app.json --noEmit`,
		`vitest run`,
	}
	for _, cmd := range cleanComplex {
		if h := foregroundServerHint(cmd); h != "" {
			t.Errorf("false-positive foregroundServerHint on %q:\n%s", cmd, h)
		}
		if h := dosHint(cmd); h != "" {
			t.Errorf("false-positive dosHint on %q:\n%s", cmd, h)
		}
	}

	// Modern never-exiting watchers / foreground compose up must be caught fast.
	watchers := []string{
		`tsc --watch`,
		`tsc -p tsconfig.json -w`,
		`cargo watch -x check`,
		`vitest --watch`,
		`vitest watch`,
		`jest --watch`,
		`kubectl port-forward svc/postgres 5432:5432`,
		`docker compose up`,
		`docker compose -f docker-compose.yml up --build`,
		`docker-compose up`,
	}
	for _, cmd := range watchers {
		if foregroundServerHint(cmd) == "" {
			t.Errorf("expected foregroundServerHint to catch %q", cmd)
		}
	}

	// PowerShell translator must preserve && inside escaped double quotes.
	got := psChain(`git commit -m "say \"a && b\"" && git status`)
	want := `git commit -m "say \"a && b\""; if ($?) { git status }`
	if got != want {
		t.Fatalf("psChain broke on escaped quotes:\n got: %s\nwant: %s", got, want)
	}
}

func TestPromptSections_UnixTruthfullyDescribesPersistentState(t *testing.T) {
	m := testModule(t)
	secs := m.PromptSections(domainmodule.PromptScope{})
	if len(secs) == 0 {
		t.Fatal("expected prompt section")
	}
	body := secs[0].Content
	if strings.Contains(body, "NO STATE PERSISTS") {
		t.Fatalf("Unix bash prompt section falsely claims NO STATE PERSISTS:\n%s", body)
	}
	if strings.Contains(body, "if ($?)") {
		t.Fatalf("Unix bash prompt section leaked PowerShell `if ($?)` syntax:\n%s", body)
	}
	if !strings.Contains(body, "SESSION STATE PERSISTS") || !strings.Contains(body, "output_file") {
		t.Fatalf("Unix bash prompt section missing persistence or output_file guidance:\n%s", body)
	}
}

func TestModule_UltraComplexBashConstructs(t *testing.T) {
	m := testModule(t)
	script := `set -euo pipefail
declare -A scores=([alpha]=10 [beta]=25 [gamma]=7)
total=0
for k in "${!scores[@]}"; do
  total=$(( total + scores[$k] ))
done
diff_lines=$(diff -u <(printf "a\nb\nc\n") <(printf "a\nB\nc\n") | grep -c '^[+-][bB]' || true)
printf "total=%d diff=%s\n" "$total" "$diff_lines"`
	rr := invoke(t, m, "ultracomplex", script)
	if rr.ExitCode != 0 || strings.TrimSpace(rr.Stdout) != "total=42 diff=2" {
		t.Fatalf("ultra-complex bash script failed: exit=%d stdout=%q stderr=%q", rr.ExitCode, rr.Stdout, rr.Stderr)
	}
}

func TestManifestCoversBashConfig(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "manifests", "bash.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		ConfigSchema map[string]any `yaml:"config_schema"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	rt := reflect.TypeOf(Config{})
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := strings.Split(f.Tag.Get("yaml"), ",")[0]
		if tag == "" || tag == "-" {
			continue
		}
		if _, ok := doc.ConfigSchema[tag]; !ok {
			t.Errorf("bash.Config reads %q but manifests/bash.yaml omits it", tag)
		}
	}
}
