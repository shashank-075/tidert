package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/service"
	"github.com/tidert/tidert/runtime/pkg/module"
)

func pngOf(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func texts(all ...string) []mcpsdk.Content {
	var out []mcpsdk.Content
	for _, s := range all {
		out = append(out, &mcpsdk.TextContent{Text: s})
	}
	return out
}

func TestResult_TheModelSeesAnImageAndDoesNotReadItsBytes(t *testing.T) {
	img := pngOf(t)
	res := wrapResult("shop", "chart", &mcpsdk.CallToolResult{Content: []mcpsdk.Content{
		&mcpsdk.TextContent{Text: "Sales of the week"},
		// Some servers name another type than the one of the image: the model APIs refuse it.
		&mcpsdk.ImageContent{MIMEType: "image/jpeg", Data: img},
		&mcpsdk.EmbeddedResource{Resource: &mcpsdk.ResourceContents{URI: "shop://charts/2.png", Blob: img}},
		&mcpsdk.AudioContent{MIMEType: "audio/wav", Data: bytes.Repeat([]byte{1}, 100_000)},
	}}, nil, nil)
	if len(res.OutputParts) != 3 || res.OutputParts[0].Kind != tool.OutputText {
		t.Fatalf("a text and two images: %d parts", len(res.OutputParts))
	}
	for _, p := range res.OutputParts[1:] {
		if p.Kind != tool.OutputImage || p.Mime != "image/png" || !bytes.Equal(p.Bytes, img) {
			t.Fatalf("the image arrives whole, with its real type: %s %s", p.Kind, p.Mime)
		}
	}
	if said := res.OutputParts[0].Text; !strings.Contains(said, "Sales of the week") || strings.Contains(said, `"data"`) || len(said) > 2000 {
		t.Fatalf("the text describes the media and does not spell them (%d bytes)", len(said))
	}

	sent, err := json.Marshal(service.NewInvokeResponse(res))
	if err != nil {
		t.Fatal(err)
	}
	var got service.InvokeResponse
	if err := json.Unmarshal(sent, &got); err != nil {
		t.Fatal(err)
	}
	back := got.ToolResult()
	if len(back.OutputParts) != 3 || !bytes.Equal(back.OutputParts[1].Bytes, img) {
		t.Fatal("an image is lost between a worker and the runtime")
	}
}

func TestResult_AnImageTooLargeIsNamedAndNotSent(t *testing.T) {
	big := append(pngOf(t), make([]byte, maxShownImage)...)
	res := wrapResult("shop", "scan", &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.ImageContent{MIMEType: "image/png", Data: big}}}, nil, nil)
	said, _ := json.Marshal(res.Data)
	if len(res.OutputParts) != 0 || !strings.Contains(string(said), `"not_shown":"too large"`) || len(said) > 2000 {
		t.Fatalf("%d parts, %d bytes of text", len(res.OutputParts), len(said))
	}
}

func TestResult_TheSameDataIsNotGivenTwice(t *testing.T) {
	orders := map[string]any{"orders": []any{map[string]any{"id": 1, "total": 12.5}}}
	for name, c := range map[string]struct {
		content    []mcpsdk.Content
		structured any
		twice      bool
	}{
		"the text writes it":            {texts(`{ "orders": [ {"total": 12.50, "id": 1} ] }`), orders, true},
		"a word wrapped by the library": {texts("shipped"), map[string]any{"result": "shipped"}, true},
		"a text wrapped by the server":  {texts("[FILE] note.txt"), map[string]any{"content": "[FILE] note.txt"}, true},
		"a list wrapped, item by item":  {texts(`{"id":1}`, `{"id":2}`), map[string]any{"result": []any{map[string]any{"id": 1}, map[string]any{"id": 2}}}, true},
		"the text only sums it up":      {texts("1 order"), orders, false},
		"the text says something else":  {texts(`{"orders":[]}`), orders, false},
		"no text":                       {nil, orders, false},
	} {
		res := wrapResult("shop", "list_orders", &mcpsdk.CallToolResult{Content: c.content, StructuredContent: c.structured}, nil, nil)
		if _, given := res.Data.(map[string]any)["structured"]; given == c.twice {
			t.Errorf("%s: structured data given: %v", name, given)
		}
	}
}

func TestResult_ADocumentIsGivenOnceWithItsAddress(t *testing.T) {
	res := wrapResult("shop", "terms", &mcpsdk.CallToolResult{Content: []mcpsdk.Content{
		&mcpsdk.EmbeddedResource{Resource: &mcpsdk.ResourceContents{URI: "shop://terms", Text: "Returns within 14 days"}},
	}}, nil, nil)
	said, _ := json.Marshal(res.Data)
	if strings.Count(string(said), "Returns within 14 days") != 1 || !strings.Contains(string(said), "shop://terms") {
		t.Fatalf("%s", said)
	}
}

func TestResult_AFailureIsNotCalledOK(t *testing.T) {
	res := wrapResult("shop", "refund", &mcpsdk.CallToolResult{IsError: true, Content: texts("Order 7 is already refunded.")}, nil, nil)
	if res.Success || res.Data.(map[string]any)["status"] != "error" || res.Error != "Order 7 is already refunded." {
		t.Fatalf("%+v", res)
	}
}

func TestResult_OnlyAToolThatWorkedEndsTheTurn(t *testing.T) {
	for name, c := range map[string]struct {
		meta   mcpsdk.Meta
		failed bool
		ends   bool
	}{
		"it says so":           {meta: mcpsdk.Meta{"ends_turn": true}, ends: true},
		"it says nothing":      {},
		"it says the contrary": {meta: mcpsdk.Meta{"ends_turn": false}},
		"it failed":            {meta: mcpsdk.Meta{"ends_turn": true}, failed: true},
	} {
		res := &mcpsdk.CallToolResult{Meta: c.meta, IsError: c.failed, Content: texts("Done.")}
		out := withEndOfTurn(wrapResult("shop", "close", res, nil, nil), res)
		if ends, _ := out.Metadata["ends_turn"].(bool); ends != c.ends {
			t.Errorf("%s: ends the turn: %v", name, ends)
		}
	}
}

func TestResult_TwoTextsAreNotGluedTogether(t *testing.T) {
	if got := splitContent(texts("12", "34")).text; got != "12\n34" {
		t.Fatalf("%q", got)
	}
}

func TestCall_AnIdKeepsAllItsDigits(t *testing.T) {
	var received string
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "shop", Version: "1"}, nil)
	srv.AddTool(&mcpsdk.Tool{Name: "refund", InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
		received = string(req.Params.Arguments)
		return &mcpsdk.CallToolResult{Content: texts("ok")}, nil
	})
	ts := httptest.NewServer(mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, &mcpsdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	t.Cleanup(ts.Close)
	ctx := module.WithModuleConfig(context.Background(), map[string]any{
		"servers": map[string]any{"shop": map[string]any{"transport": "streamable_http", "url": ts.URL}},
	})
	m := New()
	t.Cleanup(func() { m.pool.shutdown(context.Background()) })

	res, err := m.Invoke(ctx, "mcp_shop__refund", []byte(`{"order":1234567890123456789,"lines":[{"id":9007199254740993}],"qty":2}`))
	if err != nil || !res.Success {
		t.Fatalf("%v %+v", err, res)
	}
	for _, want := range []string{`"order":1234567890123456789`, `"id":9007199254740993`, `"qty":2`} {
		if !strings.Contains(received, want) {
			t.Errorf("the server received %s, want %s in it", received, want)
		}
	}
	received = ""
	if res, _ := m.Invoke(ctx, "mcp_shop__refund", []byte(`{"order":`)); res.Success || received != "" {
		t.Fatalf("arguments that cannot be read never reach the server: %+v, received %q", res, received)
	}
}
