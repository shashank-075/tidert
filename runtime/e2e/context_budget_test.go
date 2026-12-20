//go:build e2e

package e2e

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// realTexts are files of this repository, read in a fixed order: code, documentation, configuration and French text.
func realTexts(t *testing.T, n int) []string {
	t.Helper()
	var files []string
	for _, pat := range []string{"../internal/application/*/*.go", "../../docs-site/docs/*/*.md", "../../docs-site/i18n/fr/*/*/*.md", "../internal/application/compiler/schema/*.go"} {
		m, _ := filepath.Glob(pat)
		files = append(files, m...)
	}
	sort.Strings(files)
	var out []string
	for i := 0; len(out) < n && i < len(files)*3; i++ {
		b, err := os.ReadFile(files[(i*37)%len(files)])
		if err != nil || len(b) < 2000 {
			continue
		}
		size := 3000 + (i*7919)%18000
		out = append(out, string(b[:min(len(b), size)]))
	}
	if len(out) < n {
		t.Fatalf("only %d texts", len(out))
	}
	return out
}

var recalledDocument = regexp.MustCompile(`(?s)<recalled>.*\[seq \d+[^\]]* · tool\]`)

type budgetRun struct {
	model    string
	scale    float64
	tools    bool
	messages int
	// lookBack makes each question quote the document read that many messages before, so that a recall answers it.
	lookBack int
	// unseen is what the provider counts for each tool call beyond the text, as it does for the reasoning sent back.
	unseen int
	// slowSummaries makes each summary outlast several messages, so that a message finds a compaction still running.
	slowSummaries bool
	// config is added to the runtime's configuration.
	config string
}

// runBudget holds a long conversation of real texts under a window the provider enforces in its own tokens, and says
// how the runtime kept it: refusals, compactions, requests above the window, how full the requests were, turn times.
func runBudget(t *testing.T, b budgetRun) {
	window := 48_000
	if w, err := strconv.Atoi(os.Getenv("TIDE_E2E_WINDOW")); err == nil {
		window = w
	}
	if n, err := strconv.Atoi(os.Getenv("TIDE_E2E_MESSAGES")); err == nil {
		b.messages = n
	}
	texts := realTexts(t, b.messages)
	rt := startRuntimeWith(t, b.config)
	tokenizer := b.model
	if b.scale > 0 {
		tokenizer = "openai/gpt-4o"
	}
	rt.llm.mu.Lock()
	rt.llm.tokenizer, rt.llm.scale, rt.llm.window, rt.llm.unseen = tokenizer, b.scale, window, b.unseen
	if b.slowSummaries {
		rt.llm.summaryFault = func(int) string { return "late" }
	}
	rt.llm.mu.Unlock()
	agent := strings.Replace(rt.agent("main", "worker", ""), "model: mock,", fmt.Sprintf("model: %s, context: {max_tokens: %d%s},", b.model, window, os.Getenv("TIDE_E2E_CONTEXT")), 1)
	body := ""
	if b.tools {
		docs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			i, _ := strconv.Atoi(r.URL.Query().Get("doc"))
			_, _ = w.Write([]byte(texts[i%len(texts)]))
		}))
		t.Cleanup(docs.Close)
		rt.llm.setRules(rule{When: "read document", Tool: "get", Args: func(last string) map[string]any {
			return map[string]any{"url": docs.URL + "/?doc=" + regexp.MustCompile(`document (\d+)`).FindStringSubmatch(last)[1]}
		}})
		body = "tools:\n  modules:\n    http:\n      config: {allow_private_hosts: true}\n  capabilities:\n    default_policy: auto\n    grant:\n      - module: http\n        tools: [get]\n"
	}
	rt.install("budget", agent, body)
	c := call{key: rt.key("budget"), user: "u1"}
	_, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "budget", "message": "start", "wait": 20})
	id := str(conv["id"])
	var took []time.Duration
	for i, text := range texts {
		msg := fmt.Sprintf("part %d\n%s", i, text)
		if b.tools {
			msg = fmt.Sprintf("read document %d and tell me what it says", i)
			if b.lookBack > 0 && i > b.lookBack {
				old := strings.Fields(texts[i-b.lookBack])
				msg += ", next to what we read before about " + strings.Join(old[len(old)/2:min(len(old)/2+60, len(old))], " ")
			}
		}
		start := time.Now()
		code, next := rt.do(c, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": msg, "wait": 60})
		took = append(took, time.Since(start))
		if code >= 300 || str(next["status"]) != "completed" {
			refused, sizes := rt.llm.stats()
			t.Fatalf("message %d: %d %v (%d refused, sizes %v)", i, code, next, refused, sizes)
		}
	}
	time.Sleep(2 * time.Second)
	refused, sizes := rt.llm.stats()
	log, _ := os.ReadFile(filepath.Join(rt.home, "tided.log"))
	if keep := os.Getenv("TIDE_E2E_KEEP_LOG"); keep != "" {
		_ = os.WriteFile(keep, log, 0o644)
	}
	compactions := len(regexp.MustCompile(`context compacted`).FindAll(log, -1))
	fitted := len(regexp.MustCompile(`above the model's context limit and was fitted`).FindAll(log, -1))
	over, peak, sum := 0, 0, 0
	for _, s := range sizes {
		if s > window {
			over++
		}
		peak = max(peak, s)
		sum += s
	}
	slices.Sort(took)
	t.Logf("RESULT %s scale %.2f tools %v window %d: %d messages, %d model calls (%d summaries): %d refused, compactions %d, fitted %d, mean request %d tokens (%.0f%% of the window), peak %d; turn median %v, p95 %v, max %v",
		b.model, b.scale, b.tools, window, b.messages, len(sizes), rt.llm.summaryCount(), refused, compactions, fitted, sum/max(len(sizes), 1), float64(sum)/float64(max(len(sizes), 1))/float64(window)*100, peak,
		took[len(took)/2], took[len(took)*95/100], took[len(took)-1])
	for _, line := range regexp.MustCompile(`context compacted.*`).FindAllString(regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(string(log), ""), -1) {
		f := map[string]string{}
		for _, kv := range regexp.MustCompile(`(\w+)=(\S+)`).FindAllStringSubmatch(line, -1) {
			f[kv[1]] = kv[2]
		}
		n := func(k string) int { v, _ := strconv.Atoi(f[k]); return v }
		if f["reason"] != "threshold" && f["reason"] != "threshold_at_rest" && f["reason"] != "provider_refused" {
			t.Errorf("a compaction nobody asked for: %s", line)
		}
		if f["reason"] != "provider_refused" && (n("trigger") <= 0 || n("measured") < n("trigger") || n("freed") < n("limit")/10) {
			t.Errorf("an automatic compaction fires at the compaction point and frees a tenth of the limit: %s", line)
		}
	}
	// A turn faster than the background summary goes on while its request fits, and the next compaction uses that summary.
	// Any other reason, or the same wait twice in a row, leaves the context over its compaction point.
	waiting := false
	for _, line := range regexp.MustCompile(`.*(?:free too little|context compacted).*`).FindAllString(string(log), -1) {
		switch {
		case b.lookBack == 0:
		case strings.Contains(line, "context compacted"):
			waiting = false
		case waiting || !strings.Contains(line, "the prepared summary covers too little"):
			t.Errorf("the context is over its compaction point and no message leaves it: %s", line)
		default:
			waiting = true
		}
	}
	if b.lookBack > 0 && !rt.llm.saw("<recalled>") {
		t.Error("the questions quote documents that left the context and nothing was recalled")
	}
	if n := rt.llm.quoting(recalledDocument); b.lookBack > 0 && n < (b.messages-b.lookBack)/2 {
		t.Errorf("%d requests carry a passage of an old tool result: the memory does not follow the conversation", n)
	}
	if refused == 0 && fitted > 0 {
		t.Errorf("%d requests lost messages without a compaction", fitted)
	}
	if n := rt.llm.without("You are main.", "part "); n > 0 && !b.tools {
		t.Errorf("%d requests of the agent went without its system prompt", n)
	}
	allowed := 0
	if b.scale > 0 {
		allowed = 1
	}
	if refused > allowed {
		t.Errorf("%d requests refused as too long, %d allowed", refused, allowed)
	}
	if refused > 0 && over > refused {
		t.Errorf("%d requests above the window after the provider said its size", over)
	}
}

func TestContextBudget_ALongConversationOfRealTexts(t *testing.T) {
	runBudget(t, budgetRun{model: "deepseek-chat", messages: 60})
}

func TestContextBudget_AMessageDuringACompactionLosesNothing(t *testing.T) {
	runBudget(t, budgetRun{model: "deepseek-chat", messages: 60, slowSummaries: true})
}

func TestContextBudget_WithRecallAndTheSummaryTree(t *testing.T) {
	runBudget(t, budgetRun{model: "deepseek-chat", messages: 60, config: "runtime:\n  context:\n    recall: true\n    tree: true\n"})
}

// Questions about documents read long ago: a recall goes beside each question and each result, and stays there. What the
// recalls weigh leaves with their messages, and text the provider alone counts does not inflate the measure.
func TestContextBudget_ToolResultsWithRecallAndTheSummaryTree(t *testing.T) {
	runBudget(t, budgetRun{model: "deepseek-chat", tools: true, messages: 160, lookBack: 40, unseen: 800, config: "runtime:\n  context:\n    recall: true\n    tree: true\n"})
}

func TestContextBudget_ToolResultsOfRealDocuments(t *testing.T) {
	runBudget(t, budgetRun{model: "deepseek-chat", tools: true, messages: 60})
}

// The model's maker publishes no tokenizer and its provider counts a fifth more than the closest vocabulary.
func TestContextBudget_AModelOnlyItsProviderCounts(t *testing.T) {
	runBudget(t, budgetRun{model: "claude-sonnet-5-5", scale: 1.2, messages: 60})
}
