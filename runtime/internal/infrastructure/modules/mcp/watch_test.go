package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func addTool(srv *mcpsdk.Server, name string) {
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: name}, func(context.Context, *mcpsdk.CallToolRequest, struct{}) (*mcpsdk.CallToolResult, any, error) {
		return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "done"}}}, nil, nil
	})
}

func statelessHandler(srv *mcpsdk.Server) http.Handler {
	return mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
}

func watchedPool(t *testing.T, h http.Handler) (*pool, chan owner) {
	t.Helper()
	ts := httptest.NewServer(h)
	p := newPool(0)
	t.Cleanup(func() { p.shutdown(context.Background()); ts.CloseClientConnections(); ts.Close() })
	told := make(chan owner, 16)
	p.onChange = func(o owner) { told <- o }
	if _, err := p.connect(t.Context(), "shop", connectSpec{Transport: "http", URL: ts.URL, owner: owner{app: "app1", user: "ada"}}); err != nil {
		t.Fatal(err)
	}
	return p, told
}

func TestWatch_AToolAddedByTheServerIsKnownWithoutWaitingForTheNextReading(t *testing.T) {
	srv := echoServer()
	listening := make(chan struct{})
	var once sync.Once
	h := statelessHandler(srv)
	p, told := watchedPool(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Method") == "subscriptions/listen" {
			time.AfterFunc(200*time.Millisecond, func() { once.Do(func() { close(listening) }) })
		}
		h.ServeHTTP(w, r)
	}))
	select {
	case <-listening:
	case <-time.After(5 * time.Second):
		t.Fatal("the server's changes are not followed")
	}
	addTool(srv, "refund")
	select {
	case o := <-told:
		if o != (owner{app: "app1", user: "ada"}) {
			t.Fatalf("told about %+v", o)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the change was not reported")
	}
	if got := len(p.live()[0].tools); got != 2 {
		t.Fatalf("%d tools, want 2", got)
	}
}

func TestWatch_AServerThatCutsItKeepsAnsweringCalls(t *testing.T) {
	h := statelessHandler(echoServer())
	cut := make(chan struct{})
	var once sync.Once
	p, _ := watchedPool(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Method") == "subscriptions/listen" {
			ctx, cancel := context.WithTimeout(r.Context(), 50*time.Millisecond)
			defer cancel()
			h.ServeHTTP(w, r.WithContext(ctx))
			once.Do(func() { close(cut) })
			return
		}
		h.ServeHTTP(w, r)
	}))
	select {
	case <-cut:
	case <-time.After(5 * time.Second):
		t.Fatal("no watch was opened")
	}
	time.Sleep(100 * time.Millisecond)
	if res, err := p.callTool(t.Context(), "shop", "echo", map[string]any{}); err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
}

// The transport used to open at most 64 connections to one server: the 65th call waited for another to end.
func TestTransport_ManyCallsToOneServerRunAtTheSameTime(t *testing.T) {
	const calls = 200
	var arrived sync.WaitGroup
	arrived.Add(calls)
	together := make(chan struct{})
	go func() { arrived.Wait(); close(together) }()
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "slow", Version: "1"}, nil)
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "wait"}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
		arrived.Done()
		select {
		case <-together:
		case <-ctx.Done():
		}
		return &mcpsdk.CallToolResult{}, nil, nil
	})
	p, _ := watchedPool(t, statelessHandler(srv))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var done sync.WaitGroup
	failed := make(chan error, calls)
	for range calls {
		done.Go(func() {
			if _, err := p.callTool(ctx, "shop", "wait", map[string]any{}); err != nil {
				failed <- err
			}
		})
	}
	done.Wait()
	if n := len(failed); n > 0 {
		t.Fatalf("%d of %d calls failed, the first with: %s", n, calls, strings.TrimSpace((<-failed).Error()))
	}
}
