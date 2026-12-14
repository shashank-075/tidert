//go:build live

package server_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func waitForAssistantCount(t *testing.T, bus *sessionstore.Bus, sid string, want int, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st, err := bus.State(sid)
		if err == nil && st != nil {
			n := 0
			snap := st.Snapshot()
			for _, m := range snap.Messages {
				if m.Role == "assistant" {
					n++
				}
			}
			if n >= want {
				return true
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}

func compactionAppYAML(model string) string {
	return fmt.Sprintf(`schema_version: 1

app:
  app_id: compaction-app
  name: Compaction App
  version: "0.1.0"

runtime:
  context:
    max_tokens: 8000
    strategy: truncate
    keep_recent: 2
  hooks:
    - id: compact_on_growth
      "on": turn_end
      condition: { type: message_count, threshold: 3 }
      action: { type: compact_context, strategy: truncate, keep_last: 2 }

agents:
  - id: assistant
    role: assistant
    brain:
      provider: openai
      model: %q
      temperature: 0.1
      max_tokens: 150
      config:
        api_key: "{{env.OPENAI_API_KEY}}"
    system_prompt: "You are a terse assistant. Reply in one short sentence."

tools:
  capabilities:
    default_policy: auto
`, model)
}

func TestLive_HTTPe2e_ContextCompactionViaYAML(t *testing.T) {
	if os.Getenv("TIDE_LIVE_LLM") != "1" {
		t.Skip("TIDE_LIVE_LLM not set — skipping live compaction e2e")
	}
	jwt := httpE2EReadJWT(t)
	binDir := buildHTTPE2EBinaries(t)
	ws := t.TempDir()

	srcRoot := t.TempDir()
	writeHookApp(t, srcRoot, "compaction-app", compactionAppYAML(httpE2EModel()))

	p := startStreamDaemon(t, jwt, binDir, ws)
	defer p.stop(t)

	installHookApp(t, p, filepath.Join(srcRoot, "compaction-app"))

	sid := createSessionFor(t, p, "compaction-app", "compaction")

	prompts := []string{
		"My name is Alex. Remember it.",
		"What is 2 + 2?",
		"Name a primary colour.",
		"What city is the Eiffel Tower in?",
	}
	for i, msg := range prompts {
		postMessageFor(t, p, "compaction-app", sid, msg)
		if !waitForAssistantCount(t, p.d.SessionStore(), sid, i+1, 90*time.Second) {
			dumpSessionEvents(t, p.d.SessionStore(), sid)
			t.Fatalf("turn %d: assistant reply #%d never arrived", i+1, i+1)
		}
		time.Sleep(200 * time.Millisecond)
	}

	st, err := p.d.SessionStore().State(sid)
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	snap := st.Snapshot()
	if snap.ContextCompaction == nil || snap.ContextCompaction.CutoffSeq == 0 {
		dumpSessionEvents(t, p.d.SessionStore(), sid)
		t.Fatalf("no context-compaction marker after %d real turns — compact_context did not fire", len(prompts))
	}
	t.Logf("live compaction OK: strategy=%s cutoff_seq=%d keep_recent=%d",
		snap.ContextCompaction.Strategy, snap.ContextCompaction.CutoffSeq, snap.ContextCompaction.KeepRecent)

	postMessageFor(t, p, "compaction-app", sid, "What is the capital of France?")
	if !waitForAssistant(t, p.d.SessionStore(), sid, 90*time.Second) {
		t.Fatal("post-compaction turn: no assistant reply")
	}
	assertSessionText(t, p.d.SessionStore(), sid, "Paris")
}
