package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestContextLength_ALongConversationReachesTheProviderWhole(t *testing.T) {
	up := newUpstream(t)
	g := newGateway(t, nil)
	g.route(up, "m1", "gpt-4o")
	up.reply = jsonReply("ok")
	msgs := []any{}
	for i := range 200 {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, map[string]any{"role": role, "content": fmt.Sprintf("note %d %s", i, strings.Repeat("the client confirmed the delivery address ", 130))})
	}
	code, out := g.do("POST", "/v1/chat/completions", map[string]any{"model": "m1", "messages": msgs})
	if code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	got, _ := up.requests[0]["messages"].([]any)
	if len(got) != len(msgs) {
		t.Fatalf("the provider got %d of the %d messages: the gateway took some out without a word", len(got), len(msgs))
	}
}

func TestContextLength_ARefusalIsTheErrorOpenAIReturns(t *testing.T) {
	for _, tc := range []struct {
		code int
		body string
	}{
		{400, `{"error":{"message":"This model's maximum context length is 128000 tokens","type":"invalid_request_error","code":"context_length_exceeded"}}`},
		{400, `{"error":{"message":"prompt is too long: 210331 tokens > 200000 maximum","type":"invalid_request_error"}}`},
		{413, `{"error":{"message":"Input is too long for requested model.","type":"request_too_large"}}`},
	} {
		for _, stream := range []bool{false, true} {
			up := newUpstream(t)
			g := newGateway(t, nil)
			g.route(up, "m1", "up-model")
			up.reply = status(tc.code, tc.body)
			body := chatOf("hi")
			body["stream"] = stream
			code, out := g.do("POST", "/v1/chat/completions", body)
			var sent, got struct {
				Error struct{ Message, Type, Code, Param string }
			}
			_ = json.Unmarshal([]byte(tc.body), &sent)
			_ = json.Unmarshal(out, &got)
			if code != 400 || got.Error.Code != "context_length_exceeded" || got.Error.Type != "invalid_request_error" || got.Error.Message != sent.Error.Message {
				t.Errorf("provider %d %s (stream=%v): client got %d %s", tc.code, tc.body, stream, code, out)
			}
		}
	}
}
