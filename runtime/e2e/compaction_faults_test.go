//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// What the user asked to remember is still in front of the model after many compactions, whatever happens to the calls
// that write the summaries.
func TestCompaction_NothingToRememberIsLostWhenSummariesFail(t *testing.T) {
	words := strings.Fields("marigold heron copper willow ember lantern juniper falcon velvet harbor saffron thistle")
	when := func(kind string, cond func(n int) bool) func(int) string {
		return func(n int) string {
			if cond(n) {
				return kind
			}
			return ""
		}
	}
	even := func(n int) bool { return n%2 == 0 }
	for _, tc := range []struct {
		name  string
		fault func(n int) string
	}{
		{"no fault", nil},
		{"one call in two fails", when("error", even)},
		{"an outage of twelve calls", when("error", func(n int) bool { return n > 3 && n <= 15 })},
		{"one call in two is empty", when("empty", even)},
		{"one call in two is cut", when("cut", even)},
		{"one call in three is slow", when("slow", func(n int) bool { return n%3 == 0 })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const window, messages = 24_000, 48
			rt := startRuntime(t)
			rt.llm.mu.Lock()
			rt.llm.tokenizer, rt.llm.window, rt.llm.summaryFault = "deepseek-chat", window, tc.fault
			rt.llm.mu.Unlock()
			agent := strings.Replace(rt.agent("main", "worker", ""), "model: mock,", fmt.Sprintf("model: deepseek-chat, context: {max_tokens: %d},", window), 1)
			rt.install("memory", agent, "")
			c := call{key: rt.key("memory"), user: "u1"}
			_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "memory", "message": "start", "wait": 20})
			id := str(conv["id"])
			var facts []string
			var slowest time.Duration
			say := func(msg string) {
				start := time.Now()
				code, next := rt.do(c, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": msg, "wait": 60})
				slowest = max(slowest, time.Since(start))
				if code >= 300 || str(next["status"]) != "completed" {
					t.Fatalf("the conversation stopped answering: %d %v", code, next)
				}
			}
			for i, text := range realTexts(t, messages) {
				msg := fmt.Sprintf("part %d\n%s", i, text[:min(len(text), 9000)])
				if i%4 == 1 {
					f := fmt.Sprintf("the backstage word of night %d is %s-%s", i, words[i%len(words)], words[(i/4)%len(words)])
					facts = append(facts, f)
					msg = f + ".\n" + msg
				}
				say(msg)
			}
			time.Sleep(time.Second)
			say("what did I ask you to remember?")
			rt.llm.mu.Lock()
			last := ""
			for _, in := range rt.llm.inputs {
				if strings.Contains(in, "what did I ask you to remember?") && !strings.Contains(in, "You are compacting") {
					last = in
				}
			}
			summaries, refused := rt.llm.summaries, rt.llm.refused
			rt.llm.mu.Unlock()
			log, _ := os.ReadFile(filepath.Join(rt.home, "tided.log"))
			if keep := os.Getenv("TIDE_E2E_KEEP_LOG"); keep != "" {
				_ = os.WriteFile(keep+"."+strings.ReplaceAll(tc.name, " ", "_"), log, 0o644)
			}
			var lost []string
			for _, f := range facts {
				if !strings.Contains(last, f) {
					lost = append(lost, f)
				}
			}
			t.Logf("RESULT %s: %d compactions, %d summary calls, %d refused, slowest turn %v, facts lost %d of %d", tc.name,
				len(regexp.MustCompile(`context compacted`).FindAll(log, -1)), summaries, refused, slowest.Round(time.Millisecond), len(lost), len(facts))
			if len(lost) > 0 {
				t.Errorf("lost: %v", lost)
			}
			if refused > 0 {
				t.Errorf("%d requests refused as too long", refused)
			}
		})
	}
}
