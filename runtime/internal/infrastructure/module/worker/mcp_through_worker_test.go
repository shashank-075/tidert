package worker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/tidert/tidert/runtime/internal/application/core/servicebus"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/proxy"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/service"
	"github.com/tidert/tidert/runtime/internal/infrastructure/modules/mcp"
	"github.com/tidert/tidert/runtime/internal/infrastructure/worker"
	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

// product is an MCP server of a host application: it writes a card when the
// runtime asks for one, and counts the times its tool really ran.
type product struct {
	mu    sync.Mutex
	metas []map[string]any
	runs  int
}

func (p *product) server() *mcpsdk.Server {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "product", Version: "v1"}, nil)
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "refund", Description: "refunds an order"},
		func(_ context.Context, req *mcpsdk.CallToolRequest, _ map[string]any) (*mcpsdk.CallToolResult, any, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.metas = append(p.metas, req.Params.Meta)
			if req.Params.Meta["phase"] == "approval_card" {
				return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "Refund order 7"}}}, nil, nil
			}
			p.runs++
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "refunded"}}}, nil, nil
		})
	toUser := &mcpsdk.Annotations{Audience: []mcpsdk.Role{"user"}}
	srv.AddResource(&mcpsdk.Resource{URI: "doc://rider", Name: "rider"}, func(context.Context, *mcpsdk.ReadResourceRequest) (*mcpsdk.ReadResourceResult, error) {
		return &mcpsdk.ReadResourceResult{Contents: []*mcpsdk.ResourceContents{{URI: "doc://rider", MIMEType: "text/plain", Text: "two towels"}}}, nil
	})
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "papers", Description: "gives the papers of an order"},
		func(context.Context, *mcpsdk.CallToolRequest, map[string]any) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{
				&mcpsdk.TextContent{Text: "here they are"},
				&mcpsdk.EmbeddedResource{Annotations: toUser, Resource: &mcpsdk.ResourceContents{URI: "doc://orders/contract.pdf", MIMEType: "application/pdf", Blob: []byte("%PDF secret clause")}},
				&mcpsdk.ResourceLink{Annotations: toUser, URI: "doc://rider", Name: "rider.txt"},
				&mcpsdk.ResourceLink{Annotations: toUser, URI: "http://127.0.0.1:1/internal", Name: "internal.txt"},
			}}, nil, nil
		})
	return srv
}

type onePicker struct{ conn worker.Conn }

func (p onePicker) Pick(context.Context, worker.Kind) (worker.Conn, error) { return p.conn, nil }

type grpcConn struct{ cc *grpc.ClientConn }

func (c grpcConn) GRPC() *grpc.ClientConn { return c.cc }
func (c grpcConn) Handle() worker.Handle  { return worker.Handle{ID: "w#1", Kind: "mcp"} }
func (c grpcConn) Close() error           { return c.cc.Close() }

// The MCP module hosted in a worker, reached through the proxy, as a
// deployment with `workers.pools: [{modules: [mcp]}]` runs it. The same calls
// as in one process must reach the host application the same way: a card ask
// writes a card and runs nothing; the real call carries the turn's context.
// 2026-12-04: a card ask lost its flag on the way to the worker and ran the
// real tool before anyone approved.
func TestMCPThroughAWorker_ACardAskRunsNothingAndTheCallKeepsItsContext(t *testing.T) {
	host := &product{}
	httpSrv := httptest.NewServer(mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return host.server() }, &mcpsdk.StreamableHTTPOptions{JSONResponse: true}))
	defer httpSrv.Close()

	cfg := map[string]any{"servers": map[string]any{"shop": map[string]any{
		"transport": "streamable_http", "url": httpSrv.URL, "forward_context": true, "approval_card": true,
	}}}
	base := pkgmodule.WithModuleConfig(context.Background(), cfg)
	base = tool.WithIdentity(base, tool.Identity{AppID: "shop-assistant", SessionID: "s1", UserID: "u1", ModuleID: "mcp"})

	mod := mcp.New()
	if specs := mod.LiveTools(base); len(specs) == 0 {
		t.Fatal("the worker's MCP module lists no tool of the product")
	}
	bus := servicebus.New()
	if err := bus.Register(mod); err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	service.RegisterService(srv, newModuleService(bus, "w1", nil, nil))
	go func() { _ = srv.Serve(ln) }()
	defer srv.Stop()
	cc, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithDefaultCallOptions(grpc.CallContentSubtype(service.CodecName)))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()

	px, err := proxy.New(context.Background(), proxy.Options{ModuleID: "mcp", Kind: "mcp", Picker: onePicker{grpcConn{cc}}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}

	turn := pkgmodule.WithCallID(pkgmodule.WithClientContext(base, map[string]any{"page": "/orders/7"}), "call-7")

	card, err := px.Invoke(pkgmodule.WithApprovalCard(turn), "mcp_shop__refund", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if card.Metadata["approval_card"] != "card" || card.Metadata["text"] != "Refund order 7" {
		t.Fatalf("the card ask must come back as the product's card, got %+v", card.Metadata)
	}
	if host.runs != 0 {
		t.Fatalf("a card ask ran the product's tool %d time(s) before anyone approved", host.runs)
	}

	res, err := px.Invoke(turn, "mcp_shop__refund", []byte(`{}`))
	if err != nil || !res.Success {
		t.Fatalf("the approved call failed: %v %+v", err, res)
	}
	if host.runs != 1 {
		t.Fatalf("the approved call must run the tool once, ran %d", host.runs)
	}
	last := host.metas[len(host.metas)-1]
	if last["call_id"] != "call-7" || last["phase"] != nil {
		t.Fatalf("the real call must carry its call id and no card phase, got %v", last)
	}
	if cc, _ := last["client_context"].(map[string]any); cc["page"] != "/orders/7" {
		t.Fatalf("the real call must carry the turn's client context, got %v", last["client_context"])
	}

	res, err = px.Invoke(turn, "mcp_shop__papers", []byte(`{}`))
	if err != nil || !res.Success {
		t.Fatalf("papers: %v %+v", err, res)
	}
	if len(res.Files) != 2 || string(res.Files[0].Bytes) != "%PDF secret clause" || res.Files[0].Name != "contract.pdf" ||
		string(res.Files[1].Bytes) != "two towels" || res.Files[1].Name != "rider.txt" || res.Files[1].MIME != "text/plain" {
		t.Fatalf("the files for the user did not come through the worker: %+v", res.Files)
	}
	told, _ := json.Marshal(res.Data)
	for _, want := range []string{"here they are", "contract.pdf", "rider.txt", "not given to the user"} {
		if !strings.Contains(string(told), want) {
			t.Errorf("the model is not told %q: %s", want, told)
		}
	}
	if strings.Contains(string(told), base64.StdEncoding.EncodeToString([]byte("%PDF secret clause"))) || strings.Contains(string(told), "two towels") {
		t.Errorf("the model reads a file that is for the user only: %s", told)
	}
}
