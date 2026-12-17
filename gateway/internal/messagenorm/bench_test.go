package messagenorm

import (
	"testing"
)

// Benchmarks that pin the performance contract from doc.go.
//
// The CI guard (`go test -bench . -benchmem`) compares against the
// thresholds in the comments below. Any PR whose median ns/op exceeds
// the threshold for the corresponding case fails review.

// BenchmarkNormalize_NoOp is the hot path: every message is already
// canonical so every rule's Applies() returns false. Target: < 300 ns/op,
// 0 allocs/op.
func BenchmarkNormalize_NoOp(b *testing.B) {
	req := buildCanonicalRequest(10)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Reset state mutation that Normalize() does (providerID).
		req.providerID = 0
		Normalize(req, "openai", "gpt-4o")
	}
}

// BenchmarkNormalize_NoOpProviderUnknown forces ProviderGeneric path:
// universal rules only, no per-provider chain. Should be a touch
// faster than the openai path. Target: < 300 ns/op.
func BenchmarkNormalize_NoOpProviderUnknown(b *testing.B) {
	req := buildCanonicalRequest(10)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req.providerID = 0
		Normalize(req, "some_brand_new_provider_2027", "unknown-model-x")
	}
}

// BenchmarkNormalize_OneFix exercises the dominant production case:
// one assistant message has tool_calls but no content (the DeepSeek
// pattern). One rule fires. Target: < 500 ns/op marginal cost (we
// pre-build the request OUTSIDE the timer; only Normalize time counts).
func BenchmarkNormalize_OneFix(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		req := buildRequestWithMissingContent(10)
		b.StartTimer()
		Normalize(req, "deepseek", "deepseek-chat")
	}
}

// BenchmarkNormalize_O1RenameAndStrip exercises the o1/o3 path:
// rename max_tokens, strip blocked params, fold system into user.
// Target: < 1.5 µs marginal cost.
func BenchmarkNormalize_O1RenameAndStrip(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		req := buildO1HostileRequest(10)
		b.StartTimer()
		Normalize(req, "openai", "o1-mini")
	}
}

// BenchmarkNormalize_WorstCase: 50 messages, every rule fires, tools
// to strip, system to dedup. The pathological case we shouldn't hit
// in real traffic. Target: < 15 µs marginal cost.
func BenchmarkNormalize_WorstCase(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		req := buildWorstCaseRequest(50)
		b.StartTimer()
		Normalize(req, "anthropic", "claude-opus-4-7-thinking")
	}
}

// BenchmarkNormalize_Idempotent: post-fix, subsequent Normalize calls
// must be no-op (every Applies returns false on already-normalised
// request). Confirms our rules are idempotent + the no-op fast path
// works even on previously-mutated input. Target: matches NoOp baseline.
func BenchmarkNormalize_Idempotent(b *testing.B) {
	req := buildRequestWithMissingContent(10)
	Normalize(req, "deepseek", "deepseek-chat") // First call: fixes content
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req.providerID = 0
		Normalize(req, "deepseek", "deepseek-chat") // Subsequent: no-op
	}
}

// BenchmarkProviderID_Lookup spot-checks the slug→ID hot path. Should
// be ~3-5 ns since it's a switch over short literals.
func BenchmarkProviderID_Lookup(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ParseProvider("anthropic")
	}
}

// BenchmarkRegistry_ProviderRules tests the atomic.Pointer.Load
// hot path. Should be ~5 ns.
func BenchmarkRegistry_ProviderRules(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = registry.providerRules(ProviderAnthropic)
	}
}

// ── Fixture builders ────────────────────────────────────────────────

// buildCanonicalRequest returns a request that satisfies every rule
// (no mutation should occur). Used for no-op benchmarks.
func buildCanonicalRequest(n int) *Request {
	msgs := make([]Message, 0, n)
	msgs = append(msgs, Message{Role: "system", Content: "You are helpful."})
	msgs = append(msgs, Message{Role: "user", Content: "Hello."})
	for i := 0; i < n-2; i++ {
		role := "assistant"
		if i%2 == 1 {
			role = "user"
		}
		msgs = append(msgs, Message{Role: role, Content: "noop content"})
	}
	return &Request{
		Model:    "gpt-4o",
		Messages: msgs,
		Params:   map[string]any{"max_tokens": 1024, "temperature": 0.7},
	}
}

// buildRequestWithMissingContent simulates the DeepSeek scenario:
// one assistant message has tool_calls but no content.
func buildRequestWithMissingContent(n int) *Request {
	msgs := make([]Message, 0, n)
	msgs = append(msgs, Message{Role: "user", Content: "do thing"})
	for i := 0; i < n-2; i++ {
		msgs = append(msgs, Message{Role: "user", Content: "noop"})
	}
	// Last assistant turn: tool_calls only, content nil.
	msgs = append(msgs, Message{
		Role: "assistant",
		ToolCalls: []map[string]any{
			{
				"id":   "call_1",
				"type": "function",
				"function": map[string]any{
					"name":      "do_x",
					"arguments": `{"k":"v"}`,
				},
			},
		},
	})
	return &Request{Model: "deepseek-chat", Messages: msgs}
}

// buildO1HostileRequest carries every param o1 rejects + a system
// message that needs folding.
func buildO1HostileRequest(n int) *Request {
	msgs := []Message{
		{Role: "system", Content: "You reason carefully."},
		{Role: "user", Content: "Solve me."},
	}
	for i := 0; i < n-2; i++ {
		msgs = append(msgs, Message{Role: "user", Content: "more"})
	}
	return &Request{
		Model:    "o1-mini",
		Messages: msgs,
		Params: map[string]any{
			"max_tokens":          1024,
			"temperature":         0.7,
			"top_p":               0.9,
			"parallel_tool_calls": false,
			"logprobs":            true,
		},
	}
}

// buildWorstCaseRequest fires as many rules as possible: dedup system,
// extract system, strip vendor extras, ensure content, dedup tool
// fields, all at once.
func buildWorstCaseRequest(n int) *Request {
	msgs := []Message{
		{Role: "SYSTEM", Content: "Sys 1"}, // role case + dedup
		{Role: "system", Content: "Sys 2"},
		{Role: "user", Content: ""},        // empty user
		{Role: "function", Content: "foo"}, // legacy role
	}
	for i := 0; i < n-4; i++ {
		toolCalls := []map[string]any{
			{
				"id":                      "c" + string(rune('a'+i%26)),
				"type":                    "function",
				"function":                map[string]any{"name": "f", "arguments": map[string]any{"k": "v"}},
				"index":                   i, // non-canonical, should be stripped
				"provider_specific_field": "junk",
			},
		}
		msgs = append(msgs, Message{
			Role:      "assistant",
			ToolCalls: toolCalls,
		})
		msgs = append(msgs, Message{
			Role:       "tool",
			ToolCallID: "", // missing
			Content:    map[string]any{"result": "x"},
		})
	}
	return &Request{
		Model:    "claude-opus-4-7-thinking",
		Messages: msgs,
		Tools:    []map[string]any{{"type": "function", "function": map[string]any{"name": "f"}}},
		Params:   map[string]any{},
	}
}
