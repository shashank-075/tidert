package app

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tidert/tidert/gateway/internal/config"
)

type anthropicSSEEvent struct {
	Event string
	Data  map[string]any
}

func (g *gateway) streamMessages(body map[string]any, headers ...string) (int, []anthropicSSEEvent) {
	g.t.Helper()
	body["stream"] = true
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, g.url+"/v1/messages", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatalf("POST /v1/messages stream: %v", err)
	}
	defer resp.Body.Close()

	var events []anthropicSSEEvent
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	curEvent := ""
	for sc.Scan() {
		line := sc.Text()
		if after, ok := strings.CutPrefix(line, "event: "); ok {
			curEvent = strings.TrimSpace(after)
			continue
		}
		if after, ok := strings.CutPrefix(line, "data: "); ok {
			var payload map[string]any
			if err := json.Unmarshal([]byte(after), &payload); err == nil {
				events = append(events, anthropicSSEEvent{Event: curEvent, Data: payload})
			}
			curEvent = ""
		}
	}
	return resp.StatusCode, events
}

func TestAnthropicMessages_ClaudeCodeUnaryToolLoopAndCountTokens(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.APIKeysEnabled = true
		c.GatewayServiceSecret = "svc-secret"
	})
	g.routeAs(up, "glm-5", "glm-5-upstream", id.token(t, "admin-1", "roles", []string{"admin"}))
	g.admin("POST", "/admin/quota/plans", map[string]any{
		"id":        "payg",
		"name":      "Pay As You Go",
		"quota_def": map[string]any{"prepaid_only": true},
	})
	g.admin("PUT", "/admin/quota/users/kofi", map[string]any{"plan_id": "payg"})

	userJWT := bearer(id.token(t, "kofi"))
	code, key := g.createKey(userJWT, "chat:write")
	if code != 201 {
		t.Fatalf("createKey: %d", code)
	}
	claudeHeaders := []string{
		"x-api-key", key.Token,
		"anthropic-version", "2023-06-01",
	}

	code, out := g.do("POST", "/v1/messages/count_tokens", map[string]any{
		"model":  "glm-5",
		"system": "You are a concise software engineer.",
		"messages": []map[string]any{
			{"role": "user", "content": "Read main.go and summarize what it does."},
		},
		"tools": []map[string]any{
			{
				"name":         "Read",
				"description":  "Read a file from disk",
				"input_schema": map[string]any{"type": "object", "properties": map[string]any{"file_path": map[string]any{"type": "string"}}},
			},
		},
	}, claudeHeaders...)
	if code != 200 {
		t.Fatalf("count_tokens: %d %s", code, out)
	}
	var tokResp struct {
		InputTokens int `json:"input_tokens"`
	}
	if err := json.Unmarshal(out, &tokResp); err != nil || tokResp.InputTokens <= 5 {
		t.Fatalf("unexpected count_tokens payload: %s", out)
	}

	code, out = g.do("POST", "/v1/messages", map[string]any{
		"model":      "glm-5",
		"max_tokens": 1024,
		"messages":   []map[string]any{{"role": "user", "content": "Hello"}},
	}, claudeHeaders...)
	if code != 402 {
		t.Fatalf("expected 402 on empty prepaid wallet, got %d: %s", code, out)
	}
	var errEnv struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(out, &errEnv); err != nil || errEnv.Type != "error" || errEnv.Error.Message == "" {
		t.Fatalf("expected Anthropic-compatible error envelope on 402, got: %s", out)
	}

	code, _ = g.do("POST", "/v1/internal/users/kofi/topup", map[string]any{
		"ref":        "topup-kofi-1",
		"amount_usd": 5.00,
	}, "X-Gateway-Internal-Secret", "svc-secret")
	if code != 200 {
		t.Fatalf("topup failed: %d", code)
	}

	up.reply = func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-turn1",
			"object":  "chat.completion",
			"created": 1730000000,
			"model":   "glm-5-upstream",
			"choices": []any{map[string]any{
				"index":         0,
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role":    "assistant",
					"content": "Reading main.go now.",
					"tool_calls": []any{map[string]any{
						"id":   "toolu_read1",
						"type": "function",
						"function": map[string]any{
							"name":      "Read",
							"arguments": `{"file_path":"main.go"}`,
						},
					}},
				},
			}},
			"usage": map[string]any{"prompt_tokens": 250, "completion_tokens": 40, "total_tokens": 290},
		})
	}

	code, out = g.do("POST", "/v1/messages", map[string]any{
		"model":      "glm-5",
		"max_tokens": 1024,
		"system":     "You are a coding agent.",
		"tools": []map[string]any{{
			"name":         "Read",
			"description":  "Read a file",
			"input_schema": map[string]any{"type": "object", "properties": map[string]any{"file_path": map[string]any{"type": "string"}}},
		}},
		"messages": []map[string]any{
			{"role": "user", "content": "Read main.go"},
		},
	}, claudeHeaders...)
	if code != 200 {
		t.Fatalf("turn 1 POST /v1/messages: %d %s", code, out)
	}
	var msg1 struct {
		ID         string           `json:"id"`
		Type       string           `json:"type"`
		Role       string           `json:"role"`
		Model      string           `json:"model"`
		StopReason string           `json:"stop_reason"`
		Content    []map[string]any `json:"content"`
		Usage      struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(out, &msg1); err != nil {
		t.Fatalf("decode turn 1: %v (%s)", err, out)
	}
	if msg1.Type != "message" || msg1.Role != "assistant" || msg1.Model != "glm-5" || msg1.StopReason != "tool_use" {
		t.Fatalf("unexpected turn 1 response: %+v", msg1)
	}
	if len(msg1.Content) != 2 || msg1.Content[0]["type"] != "text" || msg1.Content[1]["type"] != "tool_use" {
		t.Fatalf("unexpected turn 1 content blocks: %+v", msg1.Content)
	}
	if msg1.Usage.InputTokens != 250 || msg1.Usage.OutputTokens != 40 {
		t.Fatalf("unexpected turn 1 usage: %+v", msg1.Usage)
	}

	up.reply = jsonReplyUsage("main.go starts the HTTP server.", 400, 30)
	code, out = g.do("POST", "/v1/messages", map[string]any{
		"model":      "glm-5",
		"max_tokens": 1024,
		"system":     "You are a coding agent.",
		"messages": []map[string]any{
			{"role": "user", "content": "Read main.go"},
			{"role": "assistant", "content": msg1.Content},
			{"role": "user", "content": []map[string]any{{
				"type":        "tool_result",
				"tool_use_id": "toolu_read1",
				"content":     "package main\nfunc main() { listen() }",
			}}},
		},
	}, claudeHeaders...)
	if code != 200 {
		t.Fatalf("turn 2 POST /v1/messages: %d %s", code, out)
	}

	lastReq := up.last()
	sentMsgs, _ := lastReq["messages"].([]any)
	foundToolRole := false
	for _, item := range sentMsgs {
		m, _ := item.(map[string]any)
		if m["role"] == "tool" && m["tool_call_id"] == "toolu_read1" {
			foundToolRole = true
		}
	}
	if !foundToolRole {
		b, _ := json.Marshal(sentMsgs)
		t.Fatalf("expected upstream OpenAI-compat provider to receive role=tool with tool_call_id=toolu_read1, got: %s", b)
	}
}

func TestAnthropicMessages_StreamThinkingTextAndToolUse(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.APIKeysEnabled = true
	})
	g.routeAs(up, "kimi-k2", "kimi-k2-upstream", id.token(t, "admin-1", "roles", []string{"admin"}))

	userJWT := bearer(id.token(t, "zainab"))
	_, key := g.createKey(userJWT, "chat:write")

	up.reply = sse(
		map[string]any{
			"id": "chatcmpl-s1", "object": "chat.completion.chunk", "created": 1730000000, "model": "kimi-k2-upstream",
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"reasoning_content": "Let me check git status."}}},
		},
		textChunk("chatcmpl-s1", "Running git status."),
		map[string]any{
			"id": "chatcmpl-s1", "object": "chat.completion.chunk", "created": 1730000000, "model": "kimi-k2-upstream",
			"choices": []any{map[string]any{
				"index": 0,
				"delta": map[string]any{
					"tool_calls": []any{map[string]any{
						"index": 0,
						"id":    "toolu_bash1",
						"type":  "function",
						"function": map[string]any{
							"name":      "Bash",
							"arguments": `{"command":"git `,
						},
					}},
				},
			}},
		},
		map[string]any{
			"id": "chatcmpl-s1", "object": "chat.completion.chunk", "created": 1730000000, "model": "kimi-k2-upstream",
			"choices": []any{map[string]any{
				"index":         0,
				"finish_reason": "tool_calls",
				"delta": map[string]any{
					"tool_calls": []any{map[string]any{
						"index": 0,
						"function": map[string]any{
							"arguments": `status"}`,
						},
					}},
				},
			}},
			"usage": map[string]any{"prompt_tokens": 320, "completion_tokens": 55, "total_tokens": 375},
		},
	)

	code, events := g.streamMessages(map[string]any{
		"model":      "kimi-k2",
		"max_tokens": 1024,
		"thinking":   map[string]any{"type": "enabled", "budget_tokens": 4096},
		"messages":   []map[string]any{{"role": "user", "content": "Check repo status"}},
		"tools": []map[string]any{{
			"name":         "Bash",
			"input_schema": map[string]any{"type": "object", "properties": map[string]any{"command": map[string]any{"type": "string"}}},
		}},
	}, "x-api-key", key.Token)

	if code != 200 {
		t.Fatalf("stream status=%d", code)
	}
	if len(events) < 8 {
		t.Fatalf("expected full Anthropic SSE sequence, got %d events: %+v", len(events), events)
	}
	if events[0].Event != "message_start" {
		t.Fatalf("first event=%q, want message_start", events[0].Event)
	}
	if events[len(events)-1].Event != "message_stop" {
		t.Fatalf("last event=%q, want message_stop", events[len(events)-1].Event)
	}

	var sawThinkingDelta, sawTextDelta, sawInputJSONDelta bool
	var partialJSON strings.Builder
	var stopReason string
	var outTokens float64
	for _, ev := range events {
		switch ev.Event {
		case "content_block_delta":
			delta, _ := ev.Data["delta"].(map[string]any)
			switch delta["type"] {
			case "thinking_delta":
				if delta["thinking"] == "Let me check git status." {
					sawThinkingDelta = true
				}
			case "text_delta":
				if delta["text"] == "Running git status." {
					sawTextDelta = true
				}
			case "input_json_delta":
				sawInputJSONDelta = true
				s, _ := delta["partial_json"].(string)
				partialJSON.WriteString(s)
			}
		case "message_delta":
			d, _ := ev.Data["delta"].(map[string]any)
			stopReason, _ = d["stop_reason"].(string)
			u, _ := ev.Data["usage"].(map[string]any)
			outTokens, _ = u["output_tokens"].(float64)
		}
	}

	if !sawThinkingDelta || !sawTextDelta || !sawInputJSONDelta {
		t.Fatalf("missing stream deltas: thinking=%v text=%v input_json=%v", sawThinkingDelta, sawTextDelta, sawInputJSONDelta)
	}
	if partialJSON.String() != `{"command":"git status"}` {
		t.Fatalf("accumulated partial_json=%q", partialJSON.String())
	}
	if stopReason != "tool_use" || int(outTokens) != 55 {
		t.Fatalf("message_delta stop_reason=%q output_tokens=%v", stopReason, outTokens)
	}
}
