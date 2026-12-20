package routes

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

func TestWriteSSEEvent_FormatsCorrectly(t *testing.T) {
	var buf bytes.Buffer
	payload := map[string]any{"id": "x", "choices": []any{}}
	if err := writeSSEEvent(&buf, payload); err != nil {
		t.Fatalf("writeSSEEvent: %v", err)
	}
	got := buf.String()
	if !strings.HasPrefix(got, "data: ") {
		t.Fatalf("missing SSE prefix: %q", got)
	}
	if !strings.HasSuffix(got, "\n\n") {
		t.Fatalf("missing SSE terminator: %q", got)
	}
	// Body must be parseable JSON between the prefix and the trailing
	// blank line.
	body := strings.TrimPrefix(got, "data: ")
	body = strings.TrimRight(body, "\n")
	var roundtrip map[string]any
	if err := json.Unmarshal([]byte(body), &roundtrip); err != nil {
		t.Fatalf("body not valid JSON: %v\n%q", err, body)
	}
	if roundtrip["id"] != "x" {
		t.Fatalf("payload corrupted: %v", roundtrip)
	}
}

func TestWriteSSELiteral_FormatsCorrectly(t *testing.T) {
	var buf bytes.Buffer
	if err := writeSSELiteral(&buf, "[DONE]"); err != nil {
		t.Fatalf("writeSSELiteral: %v", err)
	}
	want := "data: [DONE]\n\n"
	if buf.String() != want {
		t.Fatalf("literal mismatch: got %q want %q", buf.String(), want)
	}
}

func TestWriteSSEEvent_PayloadRoundTrips(t *testing.T) {
	// HTML chars get escaped by json.Marshal — that's stdlib default
	// and matches the previous fmt.Fprintf path. The browser SSE
	// consumer decodes JSON before render, so the escaping is invisible
	// to end users. We only assert round-trip equality.
	var buf bytes.Buffer
	original := map[string]any{"html": "<b>hi</b> & co"}
	_ = writeSSEEvent(&buf, original)
	body := strings.TrimPrefix(strings.TrimRight(buf.String(), "\n"), "data: ")
	var got map[string]any
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("body not valid JSON: %v", err)
	}
	if got["html"] != "<b>hi</b> & co" {
		t.Fatalf("round-trip mismatch: got %v", got["html"])
	}
}

// Benchmark side-by-side with the old fmt.Fprintf approach so we can
// document the real-world delta.
func BenchmarkSSE_Old_Fprintf(b *testing.B) {
	payload := makeStreamPayload()
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		w := io.Discard
		buf, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", buf)
	}
}

func BenchmarkSSE_New_PooledBuffer(b *testing.B) {
	payload := makeStreamPayload()
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = writeSSEEvent(io.Discard, payload)
	}
}

func BenchmarkWriteSSEStreamChunk_TypedZeroAlloc(b *testing.B) {
	text := "Voici un texte d'environ quatre-vingts tokens représentatif d'un chunk SSE typique."
	chunk := &schemas.BifrostStreamChunk{
		BifrostChatResponse: &schemas.BifrostChatResponse{
			ID:      "chatcmpl-abc",
			Model:   "claude-sonnet-4-6",
			Created: 1717450000,
			Choices: []schemas.BifrostResponseChoice{{
				Index: 0,
				ChatStreamResponseChoice: &schemas.ChatStreamResponseChoice{
					Delta: &schemas.ChatStreamResponseChoiceDelta{Content: &text},
				},
			}},
		},
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if err := writeSSEStreamChunk(io.Discard, chunk, "chatcmpl-abc"); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestWriteSSEStreamChunk_MatchesLiteLLMMapWireJSON(t *testing.T) {
	role := "assistant"
	text := "hello <world> & friends"
	reasoning := "step 1"
	stop := "stop"
	toolReason := "tool_calls"
	toolName := "read_file"
	toolArgs := `{"path":"main.go"}`
	toolID := "call_1"
	toolType := "function"

	cases := []struct {
		name  string
		chunk *schemas.BifrostStreamChunk
	}{
		{
			name:  "nil chunk",
			chunk: nil,
		},
		{
			name: "content delta",
			chunk: &schemas.BifrostStreamChunk{
				BifrostChatResponse: &schemas.BifrostChatResponse{
					ID:      "chatcmpl-1",
					Created: 1730000000,
					Model:   "gpt-4o",
					Choices: []schemas.BifrostResponseChoice{{
						Index: 0,
						ChatStreamResponseChoice: &schemas.ChatStreamResponseChoice{
							Delta: &schemas.ChatStreamResponseChoiceDelta{
								Role:    &role,
								Content: &text,
							},
						},
					}},
				},
			},
		},
		{
			name: "reasoning delta",
			chunk: &schemas.BifrostStreamChunk{
				BifrostChatResponse: &schemas.BifrostChatResponse{
					ID:                "chatcmpl-2",
					Created:           1730000001,
					Model:             "deepseek-r1",
					SystemFingerprint: "fp_123",
					Choices: []schemas.BifrostResponseChoice{{
						Index: 0,
						ChatStreamResponseChoice: &schemas.ChatStreamResponseChoice{
							Delta: &schemas.ChatStreamResponseChoiceDelta{
								Reasoning: &reasoning,
							},
						},
					}},
				},
			},
		},
		{
			name: "tool calls and finish reason",
			chunk: &schemas.BifrostStreamChunk{
				BifrostChatResponse: &schemas.BifrostChatResponse{
					ID:      "chatcmpl-3",
					Created: 1730000002,
					Model:   "claude-sonnet-4-6",
					Choices: []schemas.BifrostResponseChoice{{
						Index:        0,
						FinishReason: &toolReason,
						ChatStreamResponseChoice: &schemas.ChatStreamResponseChoice{
							Delta: &schemas.ChatStreamResponseChoiceDelta{
								ToolCalls: []schemas.ChatAssistantMessageToolCall{{
									Index: 0,
									ID:    &toolID,
									Type:  &toolType,
									Function: schemas.ChatAssistantMessageToolCallFunction{
										Name:      &toolName,
										Arguments: toolArgs,
									},
								}},
							},
						},
					}},
				},
			},
		},
		{
			name: "terminal usage chunk with cache and reasoning details",
			chunk: &schemas.BifrostStreamChunk{
				BifrostChatResponse: &schemas.BifrostChatResponse{
					ID:      "chatcmpl-4",
					Created: 1730000003,
					Model:   "o3",
					Choices: []schemas.BifrostResponseChoice{{
						Index:        0,
						FinishReason: &stop,
					}},
					Usage: &schemas.BifrostLLMUsage{
						PromptTokens:     1200,
						CompletionTokens: 350,
						PromptTokensDetails: &schemas.ChatPromptTokensDetails{
							CachedReadTokens:  800,
							CachedWriteTokens: 100,
						},
						CompletionTokensDetails: &schemas.ChatCompletionTokensDetails{
							ReasoningTokens: 200,
							TextTokens:      150,
						},
					},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotBuf, wantBuf bytes.Buffer
			if err := writeSSEStreamChunk(&gotBuf, tc.chunk, "chatcmpl-test"); err != nil {
				t.Fatalf("writeSSEStreamChunk: %v", err)
			}
			if err := writeSSEEvent(&wantBuf, bifrostStreamChunkToLiteLLM(tc.chunk, "chatcmpl-test")); err != nil {
				t.Fatalf("writeSSEEvent: %v", err)
			}
			gotBody := strings.TrimPrefix(strings.TrimRight(gotBuf.String(), "\n"), "data: ")
			wantBody := strings.TrimPrefix(strings.TrimRight(wantBuf.String(), "\n"), "data: ")
			var gotMap, wantMap map[string]any
			if err := json.Unmarshal([]byte(gotBody), &gotMap); err != nil {
				t.Fatalf("unmarshal got: %v\n%s", err, gotBody)
			}
			if err := json.Unmarshal([]byte(wantBody), &wantMap); err != nil {
				t.Fatalf("unmarshal want: %v\n%s", err, wantBody)
			}
			if !reflect.DeepEqual(gotMap, wantMap) {
				t.Fatalf("wire mismatch:\ngot:  %s\nwant: %s", gotBody, wantBody)
			}
		})
	}
}

func TestLazyXMLStreamCapture_HandlesPlainAndSplitToolCallChunks(t *testing.T) {
	var plainBufs map[int]*strings.Builder
	for _, delta := range []string{"Hello ", "from ", "the ", "stream."} {
		captureStreamXMLCandidate(&plainBufs, 0, delta)
	}
	if plainBufs != nil {
		t.Fatalf("expected nil xmlBuffer for plain prose stream, got %v", plainBufs)
	}

	var xmlBufs map[int]*strings.Builder
	for _, delta := range []string{
		"Checking file now: <",
		"tool_",
		`call>{"name":"read_file","arguments":{"path":"go.mod"}}</tool_`,
		"call>",
	} {
		captureStreamXMLCandidate(&xmlBufs, 0, delta)
	}
	if xmlBufs == nil {
		t.Fatal("expected xmlBuffer to arm on '<'")
	}
	rec := httptest.NewRecorder()
	emitXMLToolCallsCorrection(rec, rec, xmlBufs, "chatcmpl-xml", "glm-5")
	out := rec.Body.String()
	if !strings.Contains(out, `"finish_reason":"tool_calls"`) || !strings.Contains(out, `"read_file"`) {
		t.Fatalf("expected corrective tool_calls SSE event, got %q", out)
	}
}

func makeStreamPayload() map[string]any {
	// Representative streaming delta with ~80 tokens of content.
	return map[string]any{
		"id":      "chatcmpl-abc",
		"object":  "chat.completion.chunk",
		"created": 1717450000,
		"model":   "claude-sonnet-4-6",
		"choices": []map[string]any{{
			"index": 0,
			"delta": map[string]any{
				"role":    "assistant",
				"content": "Voici un texte d'environ quatre-vingts tokens représentatif d'un chunk SSE typique. Le modèle continue d'écrire et produit des deltas à intervalle régulier — c'est exactement le scénario que la gateway sert en streaming.",
			},
			"finish_reason": nil,
		}},
	}
}
