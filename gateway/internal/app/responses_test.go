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

func TestResponses_OpenAICompatUnaryAndStreamAcrossChatProviders(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.APIKeysEnabled = true
	})
	g.routeAs(up, "deepseek-v3", "deepseek-chat", id.token(t, "admin-1", "roles", []string{"admin"}))

	userJWT := bearer(id.token(t, "moussa"))
	_, key := g.createKey(userJWT, "chat:write")

	up.reply = jsonReplyUsage("Hello from DeepSeek via Responses API", 140, 20)
	code, out := g.do("POST", "/v1/responses", map[string]any{
		"model":        "deepseek-v3",
		"instructions": "Reply concisely.",
		"input":        "Say hello",
	}, "Authorization", "Bearer "+key.Token)
	if code != 200 {
		t.Fatalf("POST /v1/responses unary: %d %s", code, out)
	}
	var unary struct {
		Object string `json:"object"`
		Model  string `json:"model"`
		Output []struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(out, &unary); err != nil {
		t.Fatalf("decode unary responses: %v (%s)", err, out)
	}
	if unary.Object != "response" || unary.Model != "deepseek-v3" || unary.Usage.InputTokens != 140 || unary.Usage.OutputTokens != 20 {
		t.Fatalf("unexpected unary responses envelope: %s", out)
	}
	gotText := ""
	for _, item := range unary.Output {
		for _, c := range item.Content {
			gotText += c.Text
		}
	}
	if !strings.Contains(gotText, "Hello from DeepSeek via Responses API") {
		t.Fatalf("unexpected unary output text %q in %s", gotText, out)
	}

	up.reply = sse(
		textChunk("chatcmpl-r1", "Streaming "),
		textChunk("chatcmpl-r1", "works!"),
		finishChunk("chatcmpl-r1", 90, 12),
	)
	reqBody, _ := json.Marshal(map[string]any{
		"model":  "deepseek-v3",
		"input":  "Stream please",
		"stream": true,
	})
	req, _ := http.NewRequest(http.MethodPost, g.url+"/v1/responses", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/responses stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("stream status=%d", resp.StatusCode)
	}

	var deltaText strings.Builder
	sawCompleted := false
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if after, ok := strings.CutPrefix(line, "data: "); ok {
			var ev map[string]any
			if json.Unmarshal([]byte(after), &ev) == nil {
				if d, ok2 := ev["delta"].(string); ok2 {
					deltaText.WriteString(d)
				}
				if ev["type"] == "response.completed" {
					sawCompleted = true
				}
			}
		}
	}
	if deltaText.String() != "Streaming works!" || !sawCompleted {
		t.Fatalf("stream delta=%q sawCompleted=%v", deltaText.String(), sawCompleted)
	}
}
