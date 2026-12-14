//go:build live

package server_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

type compactionScenario struct {
	name          string
	window        int
	strategy      string
	keepRecent    int
	threshold     float64
	turns         int
	expectCompact bool
}

func ctx8Matrix() []compactionScenario {
	const driveTurns = 8
	var out []compactionScenario
	for _, w := range []int{2000, 2500, 3000, 3500, 4000, 5000, 6000, 8000} {
		for _, s := range []string{"truncate", "summarize"} {
			out = append(out, compactionScenario{
				name: fmt.Sprintf("w%d_%s", w, s), window: w, strategy: s,
				keepRecent: 2, turns: driveTurns, expectCompact: true,
			})
		}
	}
	for _, kr := range []int{1, 3, 5} {
		out = append(out, compactionScenario{
			name: fmt.Sprintf("keep%d", kr), window: 3000, strategy: "summarize",
			keepRecent: kr, turns: driveTurns, expectCompact: true,
		})
	}
	for _, th := range []float64{0.4, 0.6, 0.8} {
		out = append(out, compactionScenario{
			name: fmt.Sprintf("thr%02.0f", th*100), window: 4000, strategy: "truncate",
			keepRecent: 2, threshold: th, turns: driveTurns, expectCompact: true,
		})
	}
	out = append(out,
		compactionScenario{name: "cumulative_12t", window: 2000, strategy: "summarize", keepRecent: 2, turns: 12, expectCompact: true},
		compactionScenario{name: "cumulative_16t", window: 3000, strategy: "summarize", keepRecent: 2, turns: 16, expectCompact: true},
	)
	out = append(out, compactionScenario{name: "bigwindow_noac", window: 200000, strategy: "truncate", keepRecent: 2, turns: 3, expectCompact: false})
	return out
}

func scenarioYAML(appID string, sc compactionScenario, model string) string {
	trigger := ""
	if sc.threshold > 0 {
		trigger = fmt.Sprintf("    compression_trigger: %g\n", sc.threshold)
	}
	return fmt.Sprintf(`schema_version: 1

app:
  app_id: %s
  name: %s
  version: "0.1.0"

runtime:
  context:
    max_tokens: %d
    strategy: %s
    keep_recent: %d
%s
agents:
  - id: assistant
    role: assistant
    brain:
      provider: openai
      model: %q
      temperature: 0.0
      max_tokens: 512
      config:
        api_key: "{{env.OPENAI_API_KEY}}"
      context:
        max_tokens: %d
    system_prompt: "You are a benchmark assistant with NO tools and NO files. Never call a function. Reply with the fewest words possible."

tools:
  capabilities:
    default_policy: auto
`, appID, appID, sc.window, sc.strategy, sc.keepRecent, trigger, model, sc.window)
}

func scenarioPrompts(turns int) []string {
	block := strings.Repeat("The weather over the northern plains stayed calm and clear through the long quiet afternoon. ", 16)
	prompts := make([]string, 0, turns)
	for i := 0; i < turns; i++ {
		prompts = append(prompts, fmt.Sprintf("Background paragraph %d, no action needed. %sReply with the single word: OK.", i+1, block))
	}
	return prompts
}

func sessionLastSeq(t *testing.T, bus *sessionstore.Bus, sid string) uint64 {
	t.Helper()
	st, err := bus.State(sid)
	if err != nil || st == nil {
		return 0
	}
	return st.Snapshot().LastSeq
}

func waitForNewAssistant(t *testing.T, bus *sessionstore.Bus, sid string, afterSeq uint64, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if st, err := bus.State(sid); err == nil && st != nil {
			snap := st.Snapshot()
			for i := range snap.Messages {
				if snap.Messages[i].Role == "assistant" && snap.Messages[i].Seq > afterSeq {
					return true
				}
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}

func assertCoherentAfterCompaction(t *testing.T, p *persistDaemon, appID, sid string) {
	t.Helper()
	const q = "Ignore the paragraphs above. In one word, what is the capital of France?"
	for attempt := 1; attempt <= 2; attempt++ {
		before := sessionLastSeq(t, p.d.SessionStore(), sid)
		postMessageFor(t, p, appID, sid, q)
		if !waitForNewAssistant(t, p.d.SessionStore(), sid, before, 120*time.Second) {
			t.Fatal("post-compaction turn: no assistant reply")
		}
		text, reasoning := latestAssistantReply(t, p.d.SessionStore(), sid, before)
		if strings.Contains(strings.ToLower(text+" "+reasoning), "paris") {
			return
		}
		t.Logf("coherence attempt %d miss: text=%q reasoning=%q", attempt, text, reasoning)
	}
	t.Errorf("agent never answered Paris after compaction (2 attempts) — session %s", sid)
}

func latestAssistantReply(t *testing.T, bus *sessionstore.Bus, sid string, afterSeq uint64) (text, reasoning string) {
	t.Helper()
	st, err := bus.State(sid)
	if err != nil || st == nil {
		return "", ""
	}
	snap := st.Snapshot()
	for i := range snap.Messages {
		m := snap.Messages[i]
		if m.Role != "assistant" || m.Seq <= afterSeq {
			continue
		}
		var b strings.Builder
		b.WriteString(m.Content)
		for _, part := range m.Parts {
			if part.Type == sessionstore.PartTypeText {
				b.WriteString(" ")
				b.WriteString(part.Text)
			}
		}
		text, reasoning = b.String(), m.Reasoning
	}
	return text, reasoning
}

func runCTX8Matrix(t *testing.T, bgSummary bool) {
	if os.Getenv("TIDE_LIVE_LLM") != "1" {
		t.Skip("TIDE_LIVE_LLM not set — skipping CTX-8 live matrix")
	}
	t.Setenv("TIDE_CONTEXT_BG_SUMMARY", map[bool]string{true: "1", false: "0"}[bgSummary])

	jwt := httpE2EReadJWT(t)
	binDir := buildHTTPE2EBinaries(t)
	ws := t.TempDir()
	srcRoot := t.TempDir()
	model := httpE2EModel()

	p := startStreamDaemon(t, jwt, binDir, ws)
	defer p.stop(t)

	for _, sc := range ctx8Matrix() {
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			appID := "ctx8-" + sc.name
			writeHookApp(t, srcRoot, appID, scenarioYAML(appID, sc, model))
			installHookApp(t, p, filepath.Join(srcRoot, appID))
			sid := createSessionFor(t, p, appID, sc.name)

			prompts := scenarioPrompts(sc.turns)
			for _, msg := range prompts {
				driveTurn(t, p, appID, sid, msg)
			}

			st, err := p.d.SessionStore().State(sid)
			if err != nil {
				t.Fatalf("State: %v", err)
			}
			snap := st.Snapshot()

			if !sc.expectCompact {
				if snap.ContextCompaction != nil && snap.ContextCompaction.CutoffSeq != 0 {
					t.Errorf("a huge window must NOT compact in %d turns, but did (cutoff=%d)", sc.turns, snap.ContextCompaction.CutoffSeq)
				}
				return
			}

			if snap.ContextCompaction == nil || snap.ContextCompaction.CutoffSeq == 0 {
				dumpSessionEvents(t, p.d.SessionStore(), sid)
				t.Fatalf("expected compaction after %d turns (window %d) but none happened", sc.turns, sc.window)
			}
			full, err := p.d.SessionStore().Transcript(sid)
			if err != nil {
				t.Fatalf("Transcript: %v", err)
			}
			if len(full) < sc.turns {
				t.Errorf("durable transcript shrank to %d (< %d turns) — history must be preserved", len(full), sc.turns)
			}
			assertCoherentAfterCompaction(t, p, appID, sid)
			t.Logf("OK %s: compacted (strategy=%s cutoff=%d), history kept (%d on disk), coherent after",
				sc.name, snap.ContextCompaction.Strategy, snap.ContextCompaction.CutoffSeq, len(full))
		})
	}
}

func TestLive_CTX8_Matrix_Legacy(t *testing.T) { runCTX8Matrix(t, false) }

func TestLive_CTX8_Matrix_BackgroundSummary(t *testing.T) { runCTX8Matrix(t, true) }
