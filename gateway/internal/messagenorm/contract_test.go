package messagenorm

import (
	"strings"
	"testing"
)

// Contract tests verify that for each provider × scenario combination,
// Normalize() produces the EXACT expected output. Adding a new
// provider quirk: extend `contractCases` below + the corresponding
// rule in rules_*.go. CI runs `go test ./internal/messagenorm/...`
// on every PR.
//
// Test naming convention: <provider>_<quirk> (snake_case). One case
// per row, no shared state between cases.

type contractCase struct {
	name     string
	provider string
	model    string
	input    *Request
	// assert is called on the OUTPUT request and must return "" on
	// success or a string describing what's wrong on failure. We use
	// custom assertions instead of deep-equality because some rules
	// produce non-deterministic byte ordering (map iteration) that
	// equality matching would flag spuriously.
	assert func(t *testing.T, out *Request)
}

func TestContract(t *testing.T) {
	cases := []contractCase{
		// ── Universal: ensure_content_field ─────────────────────────
		{
			name:     "universal_ensure_content_assistant_tool_calls_only",
			provider: "deepseek",
			model:    "deepseek-chat",
			input: &Request{
				Messages: []Message{
					{Role: "user", Content: "hi"},
					{
						Role: "assistant",
						ToolCalls: []map[string]any{
							{"id": "c1", "type": "function", "function": map[string]any{"name": "f"}},
						},
					},
				},
			},
			assert: func(t *testing.T, out *Request) {
				if out.Messages[1].Content != "" {
					t.Errorf("expected assistant content=\"\", got %v", out.Messages[1].Content)
				}
			},
		},

		// ── Universal: normalize_role_case ──────────────────────────
		{
			name:     "universal_normalize_role_uppercase",
			provider: "groq",
			model:    "llama-3.3-70b",
			input: &Request{
				Messages: []Message{
					{Role: "USER", Content: "hi"},
					{Role: "Assistant", Content: "yes"},
				},
			},
			assert: func(t *testing.T, out *Request) {
				if out.Messages[0].Role != "user" {
					t.Errorf("expected role 'user', got %q", out.Messages[0].Role)
				}
				if out.Messages[1].Role != "assistant" {
					t.Errorf("expected role 'assistant', got %q", out.Messages[1].Role)
				}
			},
		},

		// ── Universal: convert_function_role_to_tool ────────────────
		{
			name:     "universal_function_role_to_tool",
			provider: "anthropic",
			model:    "claude-sonnet-4-7",
			input: &Request{
				Messages: []Message{
					{Role: "user", Content: "hi"},
					{Role: "function", Content: "{}", ToolCallID: "call_42"},
				},
			},
			assert: func(t *testing.T, out *Request) {
				if out.Messages[1].Role != "tool" {
					t.Errorf("expected role 'tool', got %q", out.Messages[1].Role)
				}
				if out.Messages[1].ToolCallID != "call_42" {
					t.Errorf("ToolCallID preserved: got %q", out.Messages[1].ToolCallID)
				}
			},
		},

		// ── Universal: strip_empty_tool_calls_array ─────────────────
		{
			name:     "universal_strip_empty_tool_calls",
			provider: "mistral",
			model:    "mistral-small",
			input: &Request{
				Messages: []Message{
					{Role: "assistant", Content: "hi", ToolCalls: []map[string]any{}},
				},
			},
			assert: func(t *testing.T, out *Request) {
				if out.Messages[0].ToolCalls != nil {
					t.Errorf("expected nil tool_calls, got %v", out.Messages[0].ToolCalls)
				}
			},
		},

		// ── Universal: dedup_consecutive_system ─────────────────────
		{
			name:     "universal_dedup_consecutive_system",
			provider: "openai",
			model:    "gpt-4o",
			input: &Request{
				Messages: []Message{
					{Role: "system", Content: "A"},
					{Role: "system", Content: "B"},
					{Role: "user", Content: "hi"},
				},
			},
			assert: func(t *testing.T, out *Request) {
				if len(out.Messages) != 2 {
					t.Errorf("expected 2 messages after dedup, got %d", len(out.Messages))
					return
				}
				if c, _ := out.Messages[0].Content.(string); !strings.Contains(c, "A") || !strings.Contains(c, "B") {
					t.Errorf("merged system should contain both A and B, got %q", c)
				}
			},
		},

		// ── Universal: validate_tool_call_id ────────────────────────
		{
			name:     "universal_tool_role_missing_id_gets_synthetic",
			provider: "openai",
			model:    "gpt-4o",
			input: &Request{
				Messages: []Message{
					{Role: "tool", Content: "result", ToolCallID: ""},
				},
			},
			assert: func(t *testing.T, out *Request) {
				if out.Messages[0].ToolCallID == "" {
					t.Errorf("expected synthetic ToolCallID, still empty")
				}
			},
		},

		// ── Universal: strip_unknown_tool_call_fields ───────────────
		{
			name:     "universal_strip_index_from_tool_call",
			provider: "groq",
			model:    "llama-3.3-70b",
			input: &Request{
				Messages: []Message{
					{
						Role: "assistant",
						ToolCalls: []map[string]any{
							{
								"id":       "c1",
								"type":     "function",
								"function": map[string]any{"name": "f"},
								"index":    0,
								"extra":    "junk",
							},
						},
					},
				},
			},
			assert: func(t *testing.T, out *Request) {
				tc := out.Messages[0].ToolCalls[0]
				if _, ok := tc["index"]; ok {
					t.Error("index should be stripped")
				}
				if _, ok := tc["extra"]; ok {
					t.Error("extra should be stripped")
				}
				if _, ok := tc["id"]; !ok {
					t.Error("id must remain")
				}
				if _, ok := tc["type"]; !ok {
					t.Error("type must remain")
				}
			},
		},

		// ── Anthropic: default_max_tokens ───────────────────────────
		{
			name:     "anthropic_default_max_tokens_when_absent",
			provider: "anthropic",
			model:    "claude-sonnet-4-7",
			input: &Request{
				Messages: []Message{{Role: "user", Content: "hi"}},
			},
			assert: func(t *testing.T, out *Request) {
				if out.Params == nil {
					t.Fatal("expected Params to be initialised")
				}
				if v, ok := out.Params["max_tokens"]; !ok || v != 4096 {
					t.Errorf("expected max_tokens=4096, got %v (ok=%v)", v, ok)
				}
			},
		},

		// ── OpenAI o1: rename_max_tokens + strip_blocked ────────────
		{
			name:     "openai_o1_rename_max_tokens",
			provider: "openai",
			model:    "o1-mini",
			input: &Request{
				Messages: []Message{{Role: "user", Content: "solve"}},
				Params: map[string]any{
					"max_tokens":  1024,
					"temperature": 0.7,
					"top_p":       0.9,
				},
			},
			assert: func(t *testing.T, out *Request) {
				if _, ok := out.Params["max_tokens"]; ok {
					t.Error("max_tokens should be removed")
				}
				if v, ok := out.Params["max_completion_tokens"]; !ok || v != 1024 {
					t.Errorf("max_completion_tokens=1024 expected, got %v", v)
				}
				if _, ok := out.Params["temperature"]; ok {
					t.Error("temperature should be stripped for o1")
				}
				if _, ok := out.Params["top_p"]; ok {
					t.Error("top_p should be stripped for o1")
				}
			},
		},

		// ── OpenAI o1: fold_system_into_user ────────────────────────
		{
			name:     "openai_o1_fold_system_into_user_prefix",
			provider: "openai",
			model:    "o1-mini",
			input: &Request{
				Messages: []Message{
					{Role: "system", Content: "You reason."},
					{Role: "user", Content: "Solve me."},
				},
				Params: map[string]any{},
			},
			assert: func(t *testing.T, out *Request) {
				if len(out.Messages) != 1 {
					t.Fatalf("expected 1 message after fold, got %d", len(out.Messages))
				}
				if out.Messages[0].Role != "user" {
					t.Errorf("expected user role, got %q", out.Messages[0].Role)
				}
				s, _ := out.Messages[0].Content.(string)
				if !strings.Contains(s, "You reason.") || !strings.Contains(s, "Solve me.") {
					t.Errorf("expected folded content, got %q", s)
				}
			},
		},

		// ── Mistral: coerce_tool_args_to_string ─────────────────────
		{
			name:     "mistral_coerce_tool_args_object_to_string",
			provider: "mistral",
			model:    "mistral-small",
			input: &Request{
				Messages: []Message{
					{
						Role: "assistant",
						ToolCalls: []map[string]any{
							{
								"id":   "c1",
								"type": "function",
								"function": map[string]any{
									"name":      "f",
									"arguments": map[string]any{"key": "value"},
								},
							},
						},
					},
				},
			},
			assert: func(t *testing.T, out *Request) {
				fn := out.Messages[0].ToolCalls[0]["function"].(map[string]any)
				s, ok := fn["arguments"].(string)
				if !ok {
					t.Fatalf("expected string arguments, got %T", fn["arguments"])
				}
				if !strings.Contains(s, "key") || !strings.Contains(s, "value") {
					t.Errorf("expected JSON-encoded args, got %q", s)
				}
			},
		},

		// ── DeepSeek: non_empty_user_content ────────────────────────
		{
			name:     "deepseek_empty_user_content_gets_space",
			provider: "deepseek",
			model:    "deepseek-chat",
			input: &Request{
				Messages: []Message{
					{Role: "user", Content: ""},
				},
			},
			assert: func(t *testing.T, out *Request) {
				if out.Messages[0].Content == "" {
					t.Error("empty user content should be replaced with placeholder")
				}
			},
		},

		// ── OpenRouter: ensure_referer_header ───────────────────────
		{
			name:     "openrouter_sends_no_app_credit_unless_named",
			provider: "openrouter",
			model:    "anthropic/claude-3.5-sonnet",
			input: &Request{
				Messages: []Message{{Role: "user", Content: "hi"}},
			},
			assert: func(t *testing.T, out *Request) {
				if _, ok := out.Headers["HTTP-Referer"]; ok {
					t.Errorf("an app nobody named was credited: %v", out.Headers)
				}
				if _, ok := out.Headers["X-Title"]; ok {
					t.Errorf("an app nobody named was credited: %v", out.Headers)
				}
			},
		},

		// ── Model: deepseek_r1_strip_tools ──────────────────────────
		{
			name:     "model_deepseek_r1_strips_tools",
			provider: "deepseek",
			model:    "deepseek-reasoner",
			input: &Request{
				Messages: []Message{{Role: "user", Content: "think"}},
				Tools:    []map[string]any{{"type": "function", "function": map[string]any{"name": "f"}}},
				Params:   map[string]any{"tool_choice": "auto"},
			},
			assert: func(t *testing.T, out *Request) {
				if len(out.Tools) != 0 {
					t.Errorf("R1 should have no tools, got %d", len(out.Tools))
				}
				if _, ok := out.Params["tool_choice"]; ok {
					t.Error("tool_choice should be stripped for R1")
				}
			},
		},

		// ── Model: claude_thinking_header ───────────────────────────
		{
			name:     "model_claude_thinking_adds_beta_header",
			provider: "anthropic",
			model:    "claude-opus-4-7-thinking",
			input: &Request{
				Messages: []Message{{Role: "user", Content: "think"}},
				Params:   map[string]any{"max_tokens": 4096},
			},
			assert: func(t *testing.T, out *Request) {
				if out.Headers == nil {
					t.Fatal("expected Headers")
				}
				v, ok := out.Headers["anthropic-beta"]
				if !ok {
					t.Error("expected anthropic-beta header")
				}
				if !strings.Contains(v, "interleaved-thinking") {
					t.Errorf("expected interleaved-thinking token, got %q", v)
				}
			},
		},

		// ── NVIDIA: strip_unsupported_params ────────────────────────
		{
			name:     "nvidia_strip_unsupported_params",
			provider: "nvidia",
			model:    "nemotron-3-super",
			input: &Request{
				Messages: []Message{{Role: "user", Content: "hi"}},
				Params: map[string]any{
					"presence_penalty":  0.5,
					"frequency_penalty": 0.5,
					"logprobs":          true,
				},
			},
			assert: func(t *testing.T, out *Request) {
				for _, k := range []string{"presence_penalty", "frequency_penalty", "logprobs"} {
					if _, ok := out.Params[k]; ok {
						t.Errorf("NVIDIA should strip %s", k)
					}
				}
			},
		},

		// ── Mistral: strip_parallel_tool_calls ──────────────────────
		{
			name:     "mistral_strip_parallel_tool_calls",
			provider: "mistral",
			model:    "mistral-large",
			input: &Request{
				Messages: []Message{{Role: "user", Content: "hi"}},
				Params:   map[string]any{"parallel_tool_calls": false},
			},
			assert: func(t *testing.T, out *Request) {
				if _, ok := out.Params["parallel_tool_calls"]; ok {
					t.Error("Mistral should strip parallel_tool_calls")
				}
			},
		},

		// ── Idempotency: re-normalising should be no-op ─────────────
		{
			name:     "idempotency_canonical_request_unchanged",
			provider: "openai",
			model:    "gpt-4o",
			input: &Request{
				Messages: []Message{
					{Role: "system", Content: "sys"},
					{Role: "user", Content: "hi"},
				},
				Params: map[string]any{"max_tokens": 1024, "temperature": 0.7},
			},
			assert: func(t *testing.T, out *Request) {
				if len(out.Messages) != 2 {
					t.Errorf("canonical message count should be preserved, got %d", len(out.Messages))
				}
				if v := out.Params["max_tokens"]; v != 1024 {
					t.Errorf("max_tokens unchanged expected, got %v", v)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			Normalize(tc.input, tc.provider, tc.model)
			tc.assert(t, tc.input)

			// Idempotency check: a second Normalize on the output of
			// the first must NOT change anything further. We can't
			// easily diff, but we can re-run the assertions — they
			// must still pass.
			Normalize(tc.input, tc.provider, tc.model)
			tc.assert(t, tc.input)
		})
	}
}

// TestKillSwitch verifies the bypass mechanism works.
func TestKillSwitch(t *testing.T) {
	SetKillSwitch(true)
	defer SetKillSwitch(false)

	req := &Request{
		Messages: []Message{
			{Role: "assistant", ToolCalls: []map[string]any{{"id": "c1"}}},
		},
	}
	Normalize(req, "deepseek", "deepseek-chat")
	if req.Messages[0].Content != nil {
		t.Errorf("kill-switch on: content should NOT be normalised, got %v", req.Messages[0].Content)
	}
}

// TestNilRequest verifies Normalize tolerates nil input.
func TestNilRequest(t *testing.T) {
	Normalize(nil, "openai", "gpt-4o") // must not panic
}

// TestEmptyMessages verifies Normalize tolerates empty message slices.
func TestEmptyMessages(t *testing.T) {
	req := &Request{Messages: nil}
	Normalize(req, "openai", "gpt-4o") // must not panic
}

// TestUnknownProvider verifies the Generic fallback is used.
func TestUnknownProvider(t *testing.T) {
	req := &Request{
		Messages: []Message{
			{Role: "assistant", ToolCalls: []map[string]any{{"id": "c1"}}},
		},
	}
	Normalize(req, "some_brand_new_provider_2027", "x-model-y")
	// Universal rule should still apply.
	if req.Messages[0].Content != "" {
		t.Errorf("universal rule should run on unknown provider, content=%v", req.Messages[0].Content)
	}
}
