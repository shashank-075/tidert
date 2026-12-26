package mcp

import (
	"context"
	"sync"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tidert/tidert/runtime/pkg/module"
)

func TestProgress_ACallSaysHowFarItHasGone(t *testing.T) {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "import", Version: "1"}, nil)
	tokens := make(chan any, 2)
	seen := make(chan struct{})
	var seenOnce sync.Once
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "load"}, func(ctx context.Context, req *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
		token := req.Params.GetProgressToken()
		tokens <- token
		for i := range 100 {
			if token != nil {
				_ = req.Session.NotifyProgress(ctx, &mcpsdk.ProgressNotificationParams{ProgressToken: token, Progress: float64(i + 1), Total: 100, Message: "row"})
				if i == 0 {
					select {
					case <-seen:
					case <-time.After(10 * time.Second):
					case <-ctx.Done():
					}
				}
			}
		}
		return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "done"}}}, nil, nil
	})
	p, _ := watchedPool(t, statelessHandler(srv))

	var mu sync.Mutex
	var got []module.Progress
	ctx := module.WithProgress(t.Context(), func(p module.Progress) {
		mu.Lock()
		got = append(got, p)
		mu.Unlock()
		seenOnce.Do(func() { close(seen) })
	})
	if _, err := p.callTool(ctx, "shop", "load", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	n := len(got)
	if n == 0 || got[0] != (module.Progress{Done: 1, Total: 100, Message: "row"}) {
		t.Fatalf("reported %+v", got)
	}
	if n > 10 {
		t.Fatalf("100 announcements in a row were reported %d times", n)
	}
	mu.Unlock()
	if token := <-tokens; token == nil {
		t.Fatal("the server was not asked for its progress")
	}
	if _, err := p.callTool(t.Context(), "shop", "load", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if token := <-tokens; token != nil {
		t.Fatal("the server was asked for a progress nobody follows")
	}
}
