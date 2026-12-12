package runtime_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime"
	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

func TestPromptRecall_AToolResultBringsBackWhatWasSaidAboutItWithoutAsking(t *testing.T) {
	tmp := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmp, "order.txt"), []byte("Order 4471 for Halden Paper, 12 pallets."), 0o644); err != nil {
		t.Fatal(err)
	}
	sid := "sess-recall-tools"
	sess := newProjectingSessions(sid)
	addUser(t, sess, sid, "Halden Paper asked to deliver only on Tuesdays, gate B.")
	if _, err := sess.AppendDurable(context.Background(), sessionstore.Event{SessionID: sid, Type: sessionstore.EventContextCompacted,
		CtxCompact: &sessionstore.ContextCompactPayload{CutoffSeq: 1, Strategy: "summarize", Summary: "earlier: delivery preferences were discussed"}}); err != nil {
		t.Fatal(err)
	}
	addUser(t, sess, sid, "please process the new order file")

	lc := &stubLLM{responses: []*llm.ChatResponse{
		{ToolCalls: []llm.ChatToolCall{{ID: "call-1", Name: "filesystem.read", Arguments: map[string]any{"path": "order.txt"}}}},
		{Content: "Done."},
	}}
	cb, disp := buildRealBus(t, tmp)
	e := newEngine(t, &stubApps{app: realDispatchApp()}, sess, lc)
	e.Context, e.Dispatcher = cb, disp
	e.ModelWindowLookup = func(string) int { return 200_000 }
	e.RecallMaxHits, e.RecallShare, e.RecallMaxBytes = 8, 0.1, 16000
	e.RecallOnTools, e.RecallToolMaxBytes, e.RecallQueryBytes = true, 4000, 2000
	var queries []string
	e.Recall = func(_, query string, _ int) ([]runtime.RecallHit, bool) {
		queries = append(queries, query)
		if strings.Contains(query, "Halden") {
			return []runtime.RecallHit{{Seq: 1, Role: "user", Text: "Halden Paper asked to deliver only on Tuesdays, gate B."}}, true
		}
		return nil, true
	}
	if _, err := e.Run(context.Background(), runtime.TurnInput{AppID: "rt3-app", SessionID: sid, UserID: "u"}); err != nil {
		t.Fatal(err)
	}
	if lc.calls != 2 {
		t.Fatalf("%d model calls, want 2", lc.calls)
	}
	var tool *llm.ChatMessage
	for i, m := range lc.allGots[1].Messages {
		if m.Role == "tool" {
			tool = &lc.allGots[1].Messages[i]
		}
	}
	if tool == nil {
		t.Fatal("no tool result in the second call")
	}
	text := tool.Content
	for _, p := range tool.Parts {
		text += p.Text
	}
	if !strings.Contains(text, "Order 4471") || !strings.Contains(text, "only on Tuesdays, gate B") || !strings.Contains(text, "<recalled>") {
		t.Fatalf("the tool result must carry, after its own text, what was said earlier about Halden:\n%s", text)
	}
	if strings.Index(text, "Order 4471") > strings.Index(text, "<recalled>") {
		t.Fatal("the result itself comes first, the memory after it")
	}
	if len(queries) < 2 || !strings.Contains(queries[len(queries)-1], "filesystem.read") {
		t.Fatalf("the query for a tool result names the tool and its arguments: %q", queries)
	}
	if n := sess.count(sessionstore.EventContextRecalled); n != 1 {
		t.Fatalf("%d recalled blocks recorded, want 1 (attached to the tool result)", n)
	}
	first, second := lc.allGots[0].Messages, lc.allGots[1].Messages
	for i := range first {
		if first[i].Role != second[i].Role || first[i].Content != second[i].Content {
			t.Fatalf("the second call changed message %d of the first, which breaks the prompt cache", i)
		}
	}
}
