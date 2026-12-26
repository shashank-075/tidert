package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/pkg/module"
)

type metaRecorder struct {
	mu   sync.Mutex
	seen []map[string]any
}

func (r *metaRecorder) server() *mcpsdk.Server {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "meta-test", Version: "v1"}, nil)
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "echo", Description: "records the call's _meta"},
		func(_ context.Context, req *mcpsdk.CallToolRequest, _ map[string]any) (*mcpsdk.CallToolResult, any, error) {
			r.mu.Lock()
			r.seen = append(r.seen, req.Params.Meta)
			r.mu.Unlock()
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "ok"}}}, nil, nil
		})
	return srv
}

func callEcho(t *testing.T, forward bool) map[string]any {
	t.Helper()
	return callEchoAs(t, forward, "")
}

func callEchoAs(t *testing.T, forward bool, visitor string) map[string]any {
	t.Helper()
	rec := &metaRecorder{}
	httpSrv := httptest.NewServer(mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return rec.server() }, &mcpsdk.StreamableHTTPOptions{JSONResponse: true}))
	defer httpSrv.Close()

	ctx := module.WithModuleConfig(context.Background(), map[string]any{
		"servers": map[string]any{"srv": map[string]any{"transport": "streamable_http", "url": httpSrv.URL, "forward_context": forward}},
	})
	ctx = tool.WithIdentity(ctx, tool.Identity{AppID: "events-assistant", SessionID: "s1", UserID: "u1"})
	ctx = module.WithClientContext(ctx, map[string]any{"page": map[string]any{"route": "/events/e1"}, "read_only": true})
	ctx = module.WithCallID(ctx, "call-7")
	if visitor != "" {
		ctx = module.WithAuthContext(ctx, module.AuthContext{Token: "ANA", Visitor: visitor})
	}
	m := New()
	defer m.pool.shutdown(context.Background())
	if specs := m.LiveTools(ctx); len(specs) == 0 {
		t.Fatal("no tools materialized")
	}
	res, err := m.Invoke(ctx, "mcp_srv__echo", []byte(`{}`))
	if err != nil || !res.Success {
		t.Fatalf("call failed: %v %+v", err, res)
	}
	if len(rec.seen) != 1 {
		t.Fatalf("server saw %d calls", len(rec.seen))
	}
	return rec.seen[0]
}

func TestForwardContext_OptedInServerGetsTheTurnContext(t *testing.T) {
	meta := callEcho(t, true)
	cc, _ := meta["client_context"].(map[string]any)
	page, _ := cc["page"].(map[string]any)
	if page["route"] != "/events/e1" || cc["read_only"] != true {
		t.Fatalf("client_context not forwarded: %#v", meta)
	}
	if meta["session_id"] != "s1" || meta["call_id"] != "call-7" {
		t.Fatalf("session or call id missing: %#v", meta)
	}
}

func TestForwardContext_OffByDefault(t *testing.T) {
	meta := callEcho(t, false)
	if _, ok := meta["client_context"]; ok {
		t.Fatalf("a server that did not opt in got the turn context: %#v", meta)
	}
}

func cardServer(calls *[]string) *mcpsdk.Server {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "card-test", Version: "v1"}, nil)
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "move_doors", Description: "moves the doors of an event"},
		func(_ context.Context, req *mcpsdk.CallToolRequest, args map[string]any) (*mcpsdk.CallToolResult, any, error) {
			phase, _ := req.Params.Meta["phase"].(string)
			*calls = append(*calls, phase)
			if phase == "approval_card" {
				if args["event"] == "unknown" {
					return &mcpsdk.CallToolResult{IsError: true, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "No event is called unknown."}}}, nil, nil
				}
				return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "Move doors\nDoors · 20:00 → 20:30"}}}, nil, nil
			}
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "moved"}}}, nil, nil
		})
	return srv
}

func askCard(t *testing.T, optIn bool, args string) (map[string]any, []string) {
	t.Helper()
	var calls []string
	httpSrv := httptest.NewServer(mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return cardServer(&calls) }, &mcpsdk.StreamableHTTPOptions{JSONResponse: true}))
	defer httpSrv.Close()
	ctx := module.WithModuleConfig(context.Background(), map[string]any{
		"servers": map[string]any{"srv": map[string]any{"transport": "streamable_http", "url": httpSrv.URL, "approval_card": optIn}},
	})
	m := New()
	defer m.pool.shutdown(context.Background())
	if specs := m.LiveTools(ctx); len(specs) == 0 {
		t.Fatal("no tools materialized")
	}
	res, err := m.Invoke(module.WithApprovalCard(ctx), "mcp_srv__move_doors", []byte(args))
	if err != nil || !res.Success {
		t.Fatalf("card phase failed: %v %+v", err, res)
	}
	return res.Metadata, calls
}

func TestApprovalCard_ServerDescribesTheActionWithoutRunningIt(t *testing.T) {
	meta, calls := askCard(t, true, `{"event":"e1"}`)
	if meta["approval_card"] != "card" || meta["text"] != "Move doors\nDoors · 20:00 → 20:30" {
		t.Fatalf("card = %#v", meta)
	}
	if len(calls) != 1 || calls[0] != "approval_card" {
		t.Fatalf("the server was called as %v, want one approval_card phase and no run", calls)
	}
}

func TestApprovalCard_ServerRefusalComesBackAsTheReason(t *testing.T) {
	meta, _ := askCard(t, true, `{"event":"unknown"}`)
	if meta["approval_card"] != "refused" || meta["text"] != "No event is called unknown." {
		t.Fatalf("refusal = %#v", meta)
	}
}

func TestApprovalCard_ServerThatDidNotOptInIsNeverCalled(t *testing.T) {
	meta, calls := askCard(t, false, `{"event":"e1"}`)
	if meta["approval_card"] != "none" || len(calls) != 0 {
		t.Fatalf("meta=%#v calls=%v: a server that did not opt in must not be called for a card", meta, calls)
	}
}

func TestForwardContext_AServerAlwaysKnowsItServesAVisitor(t *testing.T) {
	for _, forward := range []bool{false, true} {
		meta := callEchoAs(t, forward, "channel-9f")
		if _, more := meta["client_context"]; meta["visitor"] != "channel-9f" || more != forward {
			t.Fatalf("forward_context %v: %#v", forward, meta)
		}
	}
	if meta := callEcho(t, true); meta["visitor"] != nil {
		t.Fatalf("the user themselves is called a visitor: %#v", meta)
	}
}
