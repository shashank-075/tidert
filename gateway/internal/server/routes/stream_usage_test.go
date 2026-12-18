package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/truncation"
	"github.com/tidert/tidert/gateway/internal/usage"
)

// A provider that reports no usage is billed the exact count of what was sent and generated when the model's tokenizer
// is public: no characters divided by four, no tokens added per message, the tool definitions included.
func TestCountUsage_APublicTokenizerCountsExactly(t *testing.T) {
	req := breakdownRequest("gpt-4o-mini")
	if _, ok := truncation.ExactTokens(req.Model, "x"); !ok {
		t.Skip("built without the token engine")
	}
	prompt, completion, source := countUsage(req, "one two three")
	want, _ := truncation.ExactTokens(req.Model, promptText(req))
	out, _ := truncation.ExactTokens(req.Model, "one two three")
	if prompt != want || completion != out || source != db.UsageCounted {
		t.Fatalf("got %d/%d %q, want the exact %d/%d counted", prompt, completion, source, want, out)
	}
	if !strings.Contains(promptText(req), "Finds a customer's orders") || !strings.Contains(promptText(req), `{"order":4417}`) {
		t.Fatal("the tool definitions and the tool calls are part of what was sent")
	}
}

// A model whose maker publishes no tokenizer keeps a count for billing only, never marked as counted.
func TestCountUsage_AClosedTokenizerIsBilledButNotMeasured(t *testing.T) {
	prompt, _, source := countUsage(breakdownRequest("claude-sonnet-5-5"), "one two three")
	if prompt <= 0 || source != db.UsageEstimated {
		t.Fatalf("got %d %q", prompt, source)
	}
}

func bigRequest(model string) *schemas.BifrostChatRequest {
	req := breakdownRequest(model)
	for i := range 400 {
		text := strings.Repeat("the client confirmed the delivery address and the invoice amount ", 80) + string(rune('a'+i%26))
		req.Input = append(req.Input, schemas.ChatMessage{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{ContentStr: &text}})
	}
	return req
}

// The client never waits for the gateway to count a call's tokens: a stream or an answer that came without usage is
// recorded in the background, after the request.
func TestCountUsage_TheClientNeverWaitsForIt(t *testing.T) {
	req := bigRequest("gpt-4o-mini")
	start := time.Now()
	countUsage(req, "done")
	counting := time.Since(start)

	h := &ChatHandler{Recorder: usage.NewRecorder(nil, 1, 1)}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r = r.WithContext(auth.WithPrincipal(r.Context(), &auth.Principal{UserID: "u1"}))
	var out generatedText
	out.add(contentChunk("chatcmpl-1", "done"))

	start = time.Now()
	h.recordStreamEnd(r, req, start, usageAccumulator{}, &out, "", nil, chatAttr{}, nil)
	stream := time.Since(start)
	str := func(s string) *string { return &s }
	resp := &schemas.BifrostChatResponse{Choices: []schemas.BifrostResponseChoice{{ChatNonStreamResponseChoice: &schemas.ChatNonStreamResponseChoice{Message: &schemas.ChatMessage{Role: schemas.ChatMessageRoleAssistant, Content: &schemas.ChatMessageContent{ContentStr: str("done")}}}}}}
	start = time.Now()
	h.recordResponseWithTrail(r, req, start, resp, nil, chatAttr{}, "", 1, nil)
	unary := time.Since(start)
	t.Logf("counting takes %v; the stream's end waited %v, the answer %v", counting, stream, unary)
	if stream*10 > counting || unary*10 > counting {
		t.Fatalf("the request waited for the count: stream %v, answer %v, counting %v", stream, unary, counting)
	}
}

// What runs after the request keeps its values, not its cancellation.
func TestUsageLater_OutlivesTheRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(auth.WithPrincipal(context.Background(), &auth.Principal{UserID: "u1"}))
	r := httptest.NewRequest("POST", "/", nil).WithContext(ctx)
	cancel()
	done := make(chan string, 1)
	usageLater(r, func(r *http.Request) {
		if r.Context().Err() != nil {
			done <- "cancelled"
			return
		}
		done <- userIDFromCtx(r)
	})
	if got := <-done; got != "u1" {
		t.Fatalf("got %q", got)
	}
}

func TestResponseID_KeepsTheProvidersIDTraceable(t *testing.T) {
	for in, want := range map[string]string{"chatcmpl-abc": "chatcmpl-abc", "gen_01XYZ": "chatcmpl-gen_01XYZ", "msg_1": "chatcmpl-msg_1"} {
		if got := responseID(in); got != want {
			t.Fatalf("%s -> %s, want %s", in, got, want)
		}
		if got := bifrostToLiteLLM(&schemas.BifrostChatResponse{ID: in})["id"]; got != want {
			t.Fatalf("unary %s -> %v, want %s", in, got, want)
		}
	}
	if a, b := responseID(""), responseID(""); a == b || len(a) < 20 {
		t.Fatal("no provider id gives a fresh id")
	}
}
