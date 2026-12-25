package mcp

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tidert/tidert/runtime/pkg/module"
)

func refundServer(seen chan *mcpsdk.ClientCapabilities) *mcpsdk.Server {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "shop", Version: "1"}, nil)
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "refund"}, func(_ context.Context, req *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
		if answer, ok := req.Params.InputResponses["reason"].(*mcpsdk.ElicitResult); ok {
			reason, _ := answer.Content["reason"].(string)
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: answer.Action + " " + reason + " " + req.Params.RequestState}}}, nil, nil
		}
		if caps := req.ClientCapabilities(); caps == nil || caps.Elicitation == nil || caps.Elicitation.Form == nil || caps.Elicitation.URL == nil {
			return nil, nil, fmt.Errorf("nobody can be asked: %+v", caps)
		}
		return &mcpsdk.CallToolResult{RequestState: "order-7", InputRequests: mcpsdk.InputRequestMap{"reason": &mcpsdk.ElicitParams{
			Mode: "form", Message: "Why this refund?",
			RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{"reason": map[string]any{"type": "string"}}},
		}}}, nil, nil
	})
	srv.AddReceivingMiddleware(func(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
		return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
			if p, ok := req.GetParams().(*mcpsdk.InitializeParams); ok && seen != nil {
				seen <- p.Capabilities
			}
			return next(ctx, method, req)
		}
	})
	return srv
}

func refundModule(t *testing.T) (*Module, context.Context) {
	t.Helper()
	ts := httptest.NewServer(statelessHandler(refundServer(nil)))
	m := New()
	t.Cleanup(func() { m.pool.shutdown(context.Background()); ts.CloseClientConnections(); ts.Close() })
	return m, module.WithModuleConfig(t.Context(), map[string]any{"servers": map[string]any{"shop": map[string]any{"transport": "http", "url": ts.URL}}})
}

func TestQuestions_AToolAsksThenGoesOnWithTheAnswer(t *testing.T) {
	m, ctx := refundModule(t)
	res, err := m.Invoke(ctx, "mcp_shop__refund", nil)
	if err != nil {
		t.Fatal(err)
	}
	asked, ok := res.Metadata[module.InputRequired].(module.ToolQuestions)
	if !ok || res.Success || asked.State != "order-7" || len(asked.Questions) != 1 || asked.Questions[0].Message != "Why this refund?" || asked.Questions[0].Schema["properties"] == nil {
		t.Fatalf("the tool's question did not come back: %+v", res)
	}
	res, err = m.Invoke(module.WithToolInput(ctx, &module.ToolInput{State: asked.State, Answers: map[string]module.ToolAnswer{
		"reason": {Action: module.AnswerAccept, Content: map[string]any{"reason": "broken"}},
	}}), "mcp_shop__refund", nil)
	if err != nil || !res.Success {
		t.Fatalf("%v %+v", err, res)
	}
	if got := res.Data.(map[string]any)["output"]; got != "accept broken order-7" {
		t.Fatalf("the tool received %q", got)
	}
}

func TestQuestions_AServerWithAHandshakeIsNotToldThatTheUserCanBeAsked(t *testing.T) {
	seen := make(chan *mcpsdk.ClientCapabilities, 4)
	srv := refundServer(seen)
	ts := httptest.NewServer(mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, nil))
	t.Cleanup(ts.Close)
	connected(t, connectSpec{Transport: "http", URL: ts.URL})
	if caps := <-seen; caps == nil || caps.Elicitation != nil {
		t.Fatalf("announced %+v", caps)
	}
}
