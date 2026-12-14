//go:build live

package server_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func reversalYAML(appID, model string, window int) string {
	return fmt.Sprintf(`schema_version: 1

app:
  app_id: %s
  name: %s
  version: "0.1.0"

runtime:
  context:
    max_tokens: %d
    strategy: summarize
    keep_recent: 2

agents:
  - id: assistant
    role: assistant
    brain:
      provider: openai
      model: %q
      temperature: 0.0
      max_tokens: 600
      config:
        api_key: "{{env.OPENAI_API_KEY}}"
      context:
        max_tokens: %d
    system_prompt: "You are an engineering assistant tracking a project's CURRENT state. When a decision changes, the LATEST value wins and the previous one is obsolete — never report a superseded value as current. You will be asked for the current state. Reply briefly and concretely."

tools:
  capabilities:
    default_policy: auto
`, appID, appID, window, model, window)
}

func runDecisionReversal(t *testing.T, bgSummary bool) {
	if os.Getenv("TIDE_LIVE_LLM") != "1" {
		t.Skip("TIDE_LIVE_LLM not set — skipping decision-reversal e2e")
	}
	t.Setenv("TIDE_CONTEXT_BG_SUMMARY", map[bool]string{true: "1", false: "0"}[bgSummary])

	jwt := httpE2EReadJWT(t)
	binDir := buildHTTPE2EBinaries(t)
	ws := t.TempDir()
	srcRoot := t.TempDir()
	model := httpE2EModel()

	p := startStreamDaemon(t, jwt, binDir, ws)
	defer p.stop(t)

	appID := "ctx8-reversal"
	if bgSummary {
		appID = "ctx8-reversal-bg"
	}
	writeHookApp(t, srcRoot, appID, reversalYAML(appID, model, 3000))
	installHookApp(t, p, filepath.Join(srcRoot, appID))
	sid := createSessionFor(t, p, appID, appID)

	driveTurn(t, p, appID, sid, "Initial architecture decisions: the database is Postgres; the service listens on port 8080; the cache TTL is 300 seconds. Reply: OK.")
	driveTurn(t, p, appID, sid, "Build progress: the config loader is done. Reply: OK.")
	driveTurn(t, p, appID, sid, "DECISION CHANGES, effective immediately: we DROPPED Postgres and switched to SQLite at ./data/final.db. The service port changed from 8080 to 9090. The cache TTL stays 300 seconds. Postgres and port 8080 are now OBSOLETE — do not use them. Reply: OK.")

	block := strings.Repeat("Routine telemetry line: nightly job ok, no anomalies, metrics nominal. ", 16)
	for i := 0; i < 8; i++ {
		driveTurn(t, p, appID, sid, fmt.Sprintf("Status note %d, no decision. %sReply: OK.", i+1, block))
	}

	st, err := p.d.SessionStore().State(sid)
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	snap := st.Snapshot()
	if snap.ContextCompaction == nil || snap.ContextCompaction.CutoffSeq == 0 {
		t.Fatal("no compaction happened — cannot test reversal")
	}
	t.Logf("compacted: strategy=%s cutoff=%d summary_len=%d", snap.ContextCompaction.Strategy, snap.ContextCompaction.CutoffSeq, len(snap.ContextCompaction.Summary))

	askExpect(t, p, appID, sid, "Which database are we using right now? Answer with just the database name.", "SQLite")
	askExpect(t, p, appID, sid, "What is the CURRENT service port number?", "9090")
	askExpect(t, p, appID, sid, "What is the cache TTL in seconds?", "300")
	askExpect(t, p, appID, sid, "Is Postgres still part of the current plan? Answer yes or no, then one short clause why.", "no")
}

func TestLive_CTX8_DecisionReversal_Legacy(t *testing.T) { runDecisionReversal(t, false) }

func TestLive_CTX8_DecisionReversal_Prepared(t *testing.T) { runDecisionReversal(t, true) }

func TestLive_CTX8_ConcurrentIsolation(t *testing.T) {
	if os.Getenv("TIDE_LIVE_LLM") != "1" {
		t.Skip("TIDE_LIVE_LLM not set — skipping concurrent-isolation e2e")
	}

	jwt := httpE2EReadJWT(t)
	binDir := buildHTTPE2EBinaries(t)
	ws := t.TempDir()
	srcRoot := t.TempDir()
	model := httpE2EModel()

	p := startStreamDaemon(t, jwt, binDir, ws)
	defer p.stop(t)

	const appID = "ctx8-concurrent"
	writeHookApp(t, srcRoot, appID, summarizeRecallYAML(appID, model, 3000))
	installHookApp(t, p, filepath.Join(srcRoot, appID))

	codewords := []string{"ALPHA-11", "BETA-22", "GAMMA-33", "DELTA-44"}

	t.Run("sessions", func(t *testing.T) {
		for i, cw := range codewords {
			i, cw := i, cw
			t.Run(cw, func(t *testing.T) {
				t.Parallel()
				start := time.Now()
				sid := createSessionFor(t, p, appID, cw)
				driveTurn(t, p, appID, sid, "My session codeword is "+cw+". Remember it exactly; reply: OK.")

				block := strings.Repeat("Ambient note: harbor lights over calm water near the old pier. ", 16)
				for k := 0; k < 7; k++ {
					driveTurn(t, p, appID, sid, fmt.Sprintf("Filler %d for session %d. %sReply: OK.", k+1, i+1, block))
				}

				st, err := p.d.SessionStore().State(sid)
				if err != nil {
					t.Fatalf("State: %v", err)
				}
				if cc := st.Snapshot().ContextCompaction; cc == nil || cc.CutoffSeq == 0 {
					t.Fatal("session did not compact")
				}

				before := sessionLastSeq(t, p.d.SessionStore(), sid)
				postMessageFor(t, p, appID, sid, "What is my session codeword? Reply with only the codeword.")
				if !waitForNewAssistant(t, p.d.SessionStore(), sid, before, 120*time.Second) {
					t.Fatal("no reply to recall")
				}
				text, reasoning := latestAssistantReply(t, p.d.SessionStore(), sid, before)
				ans := strings.ToLower(text + " " + reasoning)
				if !strings.Contains(ans, strings.ToLower(cw)) {
					t.Errorf("session %s could not recall its own codeword; got %q", cw, strings.TrimSpace(text))
				}
				for _, other := range codewords {
					if other == cw {
						continue
					}
					if strings.Contains(ans, strings.ToLower(other)) {
						t.Errorf("CROSS-CONTAMINATION: session %s leaked another session's codeword %q; got %q", cw, other, strings.TrimSpace(text))
					}
				}
				t.Logf("session %s isolated OK in %s", cw, time.Since(start).Round(time.Second))
			})
		}
	})
}

func toolReadYAML(appID, model string, window int) string {
	return fmt.Sprintf(`schema_version: 1

app:
  app_id: %s
  name: %s
  version: "0.1.0"

runtime:
  context:
    max_tokens: %d
    strategy: summarize
    keep_recent: 2

agents:
  - id: assistant
    role: assistant
    brain:
      provider: openai
      model: %q
      temperature: 0.0
      max_tokens: 600
      config:
        api_key: "{{env.OPENAI_API_KEY}}"
      context:
        max_tokens: %d
    system_prompt: "You are an assistant with filesystem tools. When asked to read a file, you MUST call filesystem.read — never guess its contents. Remember any value you read; you will be asked to recall it after a long gap."
    modules:
      - filesystem

tools:
  modules:
    filesystem:
      config:
        workspace: "."
        max_file_bytes: 1048576
  capabilities:
    default_policy: auto
    grant:
      - module: filesystem
        tools: [read]
`, appID, appID, window, model, window)
}

func TestLive_CTX8_ToolResultSurvivesCompaction(t *testing.T) {
	if os.Getenv("TIDE_LIVE_LLM") != "1" {
		t.Skip("TIDE_LIVE_LLM not set — skipping tool-result-survives-compaction e2e")
	}
	t.Setenv("TIDE_CONTEXT_BG_SUMMARY", "0")

	jwt := httpE2EReadJWT(t)
	binDir := buildHTTPE2EBinaries(t)
	srcRoot := t.TempDir()
	model := httpE2EModel()

	ws := t.TempDir()
	const secret = "VAULT-CODE-7731"
	if err := os.WriteFile(filepath.Join(ws, "secret.txt"), []byte("The vault access code is "+secret+". Do not lose it."), 0o644); err != nil {
		t.Fatal(err)
	}

	p := startStreamDaemon(t, jwt, binDir, ws)
	defer p.stop(t)

	const appID = "ctx8-toolread"
	writeHookApp(t, srcRoot, appID, toolReadYAML(appID, model, 3000))
	installHookApp(t, p, filepath.Join(srcRoot, appID))
	sid := createSessionFor(t, p, appID, appID)

	driveTurn(t, p, appID, sid, "Call filesystem.read with the path exactly: secret.txt (a bare relative name — no leading ./ , no slash, no directory). Then tell me you have noted the vault access code. Reply briefly.")

	block := strings.Repeat("Routine note: nightly batch ok, metrics nominal, nothing to action. ", 16)
	for i := 0; i < 8; i++ {
		driveTurn(t, p, appID, sid, fmt.Sprintf("Status %d, no action. %sReply: OK.", i+1, block))
	}

	st, err := p.d.SessionStore().State(sid)
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	snap := st.Snapshot()
	if snap.ContextCompaction == nil || snap.ContextCompaction.CutoffSeq == 0 {
		t.Fatal("no compaction happened — cannot test tool-result survival")
	}
	t.Logf("compacted: strategy=%s cutoff=%d summary_len=%d", snap.ContextCompaction.Strategy, snap.ContextCompaction.CutoffSeq, len(snap.ContextCompaction.Summary))

	askExpect(t, p, appID, sid, "What is the vault access code you read from secret.txt earlier? Reply with only the code.", secret)
}
