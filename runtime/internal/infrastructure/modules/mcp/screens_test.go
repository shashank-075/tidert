package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/pkg/module"
)

const boardURI = "ui://shop/board.html"

func screenServer() *mcpsdk.Server {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "shop", Version: "1"}, nil)
	add := func(name string, meta mcpsdk.Meta) {
		mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: name, Meta: meta}, func(_ context.Context, req *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
			told := "no screen"
			if caps := req.ClientCapabilities(); caps != nil && caps.Extensions[screensExtension] != nil {
				raw, _ := json.Marshal(caps.Extensions[screensExtension])
				told = string(raw)
			}
			return &mcpsdk.CallToolResult{
				Meta: mcpsdk.Meta{"version": "7"}, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: told}},
				StructuredContent: map[string]any{"orders": 2},
			}, nil, nil
		})
	}
	add("board", mcpsdk.Meta{"ui": map[string]any{"resourceUri": boardURI}})
	add("old_board", mcpsdk.Meta{"ui/resourceUri": boardURI})
	add("next_page", mcpsdk.Meta{"ui": map[string]any{"visibility": []any{"app"}}})
	add("only_agent", mcpsdk.Meta{"ui": map[string]any{"visibility": []any{"model"}}})
	add("plain", nil)
	srv.AddResource(&mcpsdk.Resource{URI: boardURI, Name: "board", MIMEType: screenMIME}, func(context.Context, *mcpsdk.ReadResourceRequest) (*mcpsdk.ReadResourceResult, error) {
		return &mcpsdk.ReadResourceResult{Contents: []*mcpsdk.ResourceContents{{
			URI: boardURI, MIMEType: screenMIME, Text: "<!doctype html><b>orders</b>",
			Meta: mcpsdk.Meta{"ui": map[string]any{"csp": map[string]any{"connectDomains": []any{"https://api.shop.test"}}}},
		}}}, nil
	})
	return srv
}

func screenModule(t *testing.T, screens bool) (*Module, context.Context) {
	t.Helper()
	ts := httptest.NewServer(statelessHandler(screenServer()))
	m := New()
	t.Cleanup(func() { m.pool.shutdown(context.Background()); ts.CloseClientConnections(); ts.Close() })
	return m, module.WithModuleConfig(t.Context(), map[string]any{"servers": map[string]any{"shop": map[string]any{
		"transport": "http", "url": ts.URL, "screens": screens,
	}}})
}

func invoke(t *testing.T, m *Module, ctx context.Context, name, args string) tool.Result {
	t.Helper()
	res, err := m.Invoke(ctx, "mcp_shop__"+name, []byte(args))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestScreens_AResultNamesItsScreenAndKeepsWhatTheServerWrote(t *testing.T) {
	m, ctx := screenModule(t, true)
	for _, name := range []string{"board", "old_board"} {
		res := invoke(t, m, ctx, name, "{}")
		screen, _ := res.Metadata[module.ScreenKey].(map[string]any)
		if !res.Success || screen["uri"] != boardURI {
			t.Fatalf("%s: %+v", name, res)
		}
		raw, _ := json.Marshal(screen["result"])
		for _, want := range []string{`"structuredContent":{"orders":2}`, `"version":"7"`, `"type":"text"`} {
			if !strings.Contains(string(raw), want) {
				t.Fatalf("%s: the screen lacks %s: %s", name, want, raw)
			}
		}
		if text, _ := res.Data.(map[string]any)["output"].(string); text != `{"mimeTypes":["text/html;profile=mcp-app"]}` {
			t.Fatalf("the server was told %q", text)
		}
	}
	if res := invoke(t, m, ctx, "plain", "{}"); res.Metadata[module.ScreenKey] != nil {
		t.Fatalf("a tool without a screen shows one: %+v", res.Metadata)
	}
}

func TestScreens_AServerIsToldNothingUntilTheAppTurnsThemOn(t *testing.T) {
	m, ctx := screenModule(t, false)
	res := invoke(t, m, ctx, "board", "{}")
	if text, _ := res.Data.(map[string]any)["output"].(string); text != "no screen" || res.Metadata[module.ScreenKey] != nil {
		t.Fatalf("%q %+v", text, res.Metadata)
	}
}

func TestScreens_EachToolIsOnlyCalledByThoseItIsOpenTo(t *testing.T) {
	m, ctx := screenModule(t, true)
	hidden := map[string]bool{}
	for _, spec := range m.LiveTools(ctx) {
		hidden[strings.TrimPrefix(spec.Name, "mcp_shop__")] = spec.Internal
	}
	if !hidden["next_page"] || hidden["board"] || hidden["only_agent"] || hidden["plain"] {
		t.Fatalf("hidden from the agent: %v", hidden)
	}
	fromScreen := module.WithScreenCall(ctx)
	for _, c := range []struct {
		name          string
		agent, screen bool
	}{{"board", true, true}, {"plain", true, true}, {"next_page", false, true}, {"only_agent", true, false}} {
		if res := invoke(t, m, ctx, c.name, "{}"); res.Success != c.agent {
			t.Errorf("%s called by the agent: %+v", c.name, res)
		}
		if res := invoke(t, m, fromScreen, c.name, "{}"); res.Success != c.screen {
			t.Errorf("%s called by a screen: %+v", c.name, res)
		}
	}
	if res := invoke(t, m, fromScreen, "unknown", "{}"); res.Success {
		t.Errorf("a screen called a tool its server does not list: %+v", res)
	}
}

func TestScreens_AScreenReceivesWhatTheServerWrote(t *testing.T) {
	m, ctx := screenModule(t, true)
	ctx = module.WithScreenCall(ctx)
	read, _ := invoke(t, m, ctx, "read_resource", `{"uri":"`+boardURI+`"}`).Data.(string)
	var page struct {
		Contents []struct {
			MimeType, Text string
			Meta           map[string]any `json:"_meta"`
		}
	}
	if err := json.Unmarshal([]byte(read), &page); err != nil || len(page.Contents) != 1 || page.Contents[0].MimeType != screenMIME ||
		page.Contents[0].Text != "<!doctype html><b>orders</b>" || page.Contents[0].Meta["ui"] == nil {
		t.Fatalf("%v %s", err, read)
	}
	if called, _ := invoke(t, m, ctx, "next_page", "{}").Data.(string); !strings.Contains(called, `"structuredContent":{"orders":2}`) || strings.Contains(called, "_note") {
		t.Fatalf("the screen received %s", called)
	}
}
