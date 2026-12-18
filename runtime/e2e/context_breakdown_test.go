//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

// After a turn, a client reads what the conversation's context is made of: parts that add up to the measure, and the
// tools by name for the conversation's own user. A provider that counts fewer tokens than the pieces hold leaves no
// framing, and the parts still add up to their own total.
func TestContextBreakdown_AClientReadsWhatTheContextIsMadeOf(t *testing.T) {
	for _, tc := range []struct {
		name      string
		tokenizer string
	}{{"a provider that counts the request", "gpt-4o-mini"}, {"a provider that counts less than the pieces hold", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			rt := startRuntime(t)
			rt.llm.mu.Lock()
			rt.llm.tokenizer = tc.tokenizer
			rt.llm.mu.Unlock()
			rt.install("chat", strings.Replace(rt.agent("main", "worker", ""), "model: mock,", "model: gpt-4o-mini, context: {max_tokens: 128000},", 1), "")
			c := call{key: rt.key("chat"), user: "ana"}
			code, conv := rt.do(c, "POST", "/v1/conversations", map[string]any{"agent": "chat", "message": "Where is my order 4417?", "wait": 20})
			if code >= 300 {
				t.Fatalf("create: %d %v", code, conv)
			}
			id := str(conv["id"])
			code, _ = rt.do(c, "POST", "/v1/conversations/"+id+"/messages", map[string]any{"content": "And the invoice for it?", "wait": 20})
			if code >= 300 {
				t.Fatalf("second message: %d", code)
			}
			var ctx map[string]any
			waitFor(t, "the context to be measured", func() bool {
				code, ctx = rt.do(c, "GET", "/v1/conversations/"+id+"/context", nil)
				b, _ := ctx["breakdown"].(map[string]any)
				return code == 200 && b != nil && b["assistant"].(float64) > 0 && b["exact"] == true
			})
			b := ctx["breakdown"].(map[string]any)
			num := func(k string) int { f, _ := b[k].(float64); return int(f) }
			sum := 0
			for _, k := range []string{"instructions", "tools", "summary", "recalls", "user", "assistant", "tool_calls", "tool_results", "media", "framing"} {
				if _, ok := b[k]; !ok {
					t.Fatalf("the breakdown has no %s: %v", k, b)
				}
				sum += num(k)
			}
			tokens, _ := ctx["tokens"].(float64)
			t.Logf("context %v tokens: %v", tokens, b)
			if sum != num("total") || num("instructions") <= 0 || num("user") <= 0 || num("last_user") <= 0 || num("last_user") >= num("user") {
				t.Fatalf("the parts add up to %d, their total is %d: %v", sum, num("total"), b)
			}
			if tc.tokenizer != "" && (num("total") != int(tokens) || num("framing") <= 0 || b["framing_measured"] != true) {
				t.Fatalf("with a provider that counts the request, the parts are the context (%v tokens) and the framing is measured: %v", tokens, b)
			}
			if tc.tokenizer == "" && (num("framing") != 0 || b["framing_measured"] != false) {
				t.Fatalf("a provider that counts less than the pieces leaves no measured framing: %v", b)
			}
			listed := 0
			for _, tl := range anySlice(b["tool_list"]) {
				f, _ := tl.(map[string]any)["tokens"].(float64)
				listed += int(f)
			}
			if listed != num("tools") {
				t.Fatalf("the tools listed weigh %d, the tools part is %d", listed, num("tools"))
			}
			if code, _ := rt.do(call{key: rt.key("chat"), user: "bob"}, "GET", "/v1/conversations/"+id+"/context", nil); code != 404 {
				t.Fatalf("another user reads the context: %d", code)
			}
		})
	}
}

func anySlice(v any) []any {
	s, _ := v.([]any)
	return s
}
