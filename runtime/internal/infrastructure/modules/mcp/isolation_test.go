package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/pkg/module"
)

// tokenServer is an MCP server that only answers with a token and reports the
// tokens of the requests it got.
func tokenServer(t *testing.T, toolName string) (url string, seen func() []string) {
	t.Helper()
	var mu sync.Mutex
	var tokens []string
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "t", Version: "1"}, nil)
	srv.AddTool(&mcpsdk.Tool{Name: toolName, InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "done"}}}, nil
		})
	h := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		// Closing a connection ends its session with the token it was opened with.
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			var msg struct{ Method string }
			_ = json.Unmarshal(body, &msg)
			mu.Lock()
			tokens = append(tokens, auth+" "+msg.Method)
			mu.Unlock()
		}
		if auth == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), tokens...)
	}
}

func settled(seen func() []string) int {
	before := 0
	for n := -1; n != before; time.Sleep(50 * time.Millisecond) {
		n, before = before, len(seen())
	}
	return before
}

func userServer(url string) map[string]any {
	return map[string]any{"host": map[string]any{
		"transport": "streamable_http", "url": url, "auth": map[string]any{"type": "oauth2"},
	}}
}

func listAs(m *Module, user, token string, servers map[string]any) []string {
	ctx := callCtx(user, "", "", servers)
	if token != "" {
		ctx = module.WithListingAuth(ctx, map[string]module.AuthContext{"host": {Token: token}})
	}
	var names []string
	for _, s := range m.LiveTools(ctx) {
		names = append(names, s.Name)
	}
	return names
}

func callAs(m *Module, user, token string, servers map[string]any, name string) tool.Result {
	res, _ := m.Invoke(callCtx(user, "", token, servers), name, []byte(`{}`))
	return res
}

func TestIsolation_AUserIsNeverServedWithAnothersToken(t *testing.T) {
	url, seen := tokenServer(t, "read")
	m := New()
	t.Cleanup(func() { m.pool.shutdown(context.Background()) })
	servers := userServer(url)

	if got := listAs(m, "anna", "tok-anna", servers); len(got) != 1 || got[0] != "mcp_host__read" {
		t.Fatalf("the caller's own token lists the tools: %v", got)
	}
	if res := callAs(m, "anna", "tok-anna", servers, "mcp_host__read"); !res.Success {
		t.Fatalf("anna's call: %+v", res)
	}

	before := settled(seen)
	if got := listAs(m, "bob", "", servers); len(got) != 0 {
		t.Errorf("bob has no token and sees no tool: %v", got)
	}
	if res := callAs(m, "bob", "", servers, "mcp_host__read"); res.Success {
		t.Error("bob's call without a token went through")
	}
	if res := callAs(m, "bob", "tok-bob", servers, "mcp_host__read"); !res.Success {
		t.Errorf("bob's call with his own token: %+v", res)
	}
	for _, tok := range seen()[before:] {
		if strings.Contains(tok, "anna") {
			t.Fatalf("bob's requests carried anna's token: %s", tok)
		}
	}
}

func TestIsolation_ARevokedTokenIsNotUsedAgain(t *testing.T) {
	url, seen := tokenServer(t, "read")
	m := New()
	t.Cleanup(func() { m.pool.shutdown(context.Background()) })
	servers := userServer(url)
	listAs(m, "anna", "tok-anna", servers)

	before := settled(seen)
	if res := callAs(m, "anna", "", servers, "mcp_host__read"); res.Success {
		t.Error("a call without a token used the one the connection was opened with")
	}
	m.pool.shutdown(context.Background())
	for _, tok := range seen()[before:] {
		if strings.Contains(tok, "anna") {
			t.Fatal("the removed token was sent again")
		}
	}
}

func TestIsolation_TwoAppsNamingAServerAlikeNeverShareIt(t *testing.T) {
	urlA, _ := tokenServer(t, "tool_a")
	urlB, seenB := tokenServer(t, "tool_b")
	m := New()
	t.Cleanup(func() { m.pool.shutdown(context.Background()) })

	if got := listAs(m, "anna", "tok-for-a", userServer(urlA)); len(got) != 1 || got[0] != "mcp_host__tool_a" {
		t.Fatalf("app A sees its own server: %v", got)
	}
	if got := listAs(m, "anna", "tok-for-b", userServer(urlB)); len(got) != 1 || got[0] != "mcp_host__tool_b" {
		t.Fatalf("app B sees its own server only: %v", got)
	}
	for _, tok := range seenB() {
		if strings.Contains(tok, "tok-for-a") {
			t.Fatal("app B's server received the token meant for app A's")
		}
	}
	if res := callAs(m, "anna", "tok-for-b", userServer(urlB), "mcp_other__tool"); res.Success {
		t.Error("a server the app does not declare was called")
	}
}
