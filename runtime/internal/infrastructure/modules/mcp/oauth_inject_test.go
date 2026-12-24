package mcp

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/pkg/module"
)

type captureRT struct{ last *http.Request }

func (c *captureRT) RoundTrip(r *http.Request) (*http.Response, error) {
	c.last = r
	return &http.Response{StatusCode: 200, Body: http.NoBody, Header: http.Header{}}, nil
}

func TestHeaderRoundTripper_InjectsTokenFromContext(t *testing.T) {
	cap := &captureRT{}
	h := &headerRoundTripper{base: cap, headers: map[string]string{"X-Static": "1"}}

	ctx := module.WithAuthContext(context.Background(), module.AuthContext{Token: "AT", TokenType: "Bearer"})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://x", nil)
	if _, err := h.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if got := cap.last.Header.Get("Authorization"); got != "Bearer AT" {
		t.Fatalf("Authorization = %q, want %q", got, "Bearer AT")
	}
	if cap.last.Header.Get("X-Static") != "1" {
		t.Fatal("static header dropped")
	}
}

func TestHeaderRoundTripper_DefaultSchemeAndNoToken(t *testing.T) {
	cap := &captureRT{}
	h := &headerRoundTripper{base: cap, headers: nil}

	ctx := module.WithAuthContext(context.Background(), module.AuthContext{Token: "AT"})
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://x", nil)
	_, _ = h.RoundTrip(req)
	if got := cap.last.Header.Get("Authorization"); got != "Bearer AT" {
		t.Fatalf("default scheme: got %q", got)
	}

	req2, _ := http.NewRequest(http.MethodGet, "https://x", nil)
	_, _ = h.RoundTrip(req2)
	if cap.last.Header.Get("Authorization") != "" {
		t.Fatal("Authorization set without an auth context")
	}
}

func oauthStdioServer(envVar string) schema.MCPServerConfig {
	return schema.MCPServerConfig{
		Transport: "stdio", Command: "x",
		Auth: &schema.MCPAuthConfig{Type: "oauth2", Provider: "custom", EnvTokenVar: envVar},
	}
}

func TestConnKey(t *testing.T) {
	web := schema.MCPServerConfig{Transport: "streamable_http", URL: "https://x"}
	webAuth := schema.MCPServerConfig{Transport: "streamable_http", URL: "https://x", Auth: &schema.MCPAuthConfig{Type: "oauth2"}}
	stdioPlain := schema.MCPServerConfig{Transport: "stdio", Command: "x"}
	stdioAuth := oauthStdioServer("TOK")
	here, there := connectSpec{URL: "https://x"}, connectSpec{URL: "https://y"}

	for name, sc := range map[string]schema.MCPServerConfig{"stdio": stdioPlain, "http": web, "stdio oauth": stdioAuth, "http oauth": webAuth} {
		if connKey("s", sc, here, "app1", "userA") == connKey("s", sc, here, "app1", "userB") {
			t.Errorf("%s: two users never share a connection, so a server's state stays theirs", name)
		}
		if connKey("s", sc, here, "app1", "userA") == connKey("s", sc, here, "app2", "userA") {
			t.Errorf("%s: two apps never share a connection", name)
		}
		if connKey("s", sc, here, "app1", "userA") != connKey("s", sc, here, "app1", "userA") {
			t.Errorf("%s: one user of one app keeps the same connection", name)
		}
	}
	if connKey("s", web, here, "app1", "userA") == connKey("s", web, there, "app1", "userA") {
		t.Error("two servers of the same name are never the same connection")
	}
	if serverName(connKey("files", stdioPlain, here, "app1", "userA")) != "files" {
		t.Error("the server's name is read back from its key")
	}
}

func callCtx(userID, envVar, token string, servers map[string]any) context.Context {
	ctx := tool.WithIdentity(context.Background(), tool.Identity{UserID: userID, ModuleID: "mcp"})
	ctx = module.WithModuleConfig(ctx, map[string]any{"servers": servers})
	if token != "" {
		ctx = module.WithAuthContext(ctx, module.AuthContext{Token: token, EnvTokenVar: envVar})
	}
	return ctx
}

func TestEnsureConnected_PerUserStdioIsolation(t *testing.T) {
	m := New()
	m.pool.dialFn = func(_ context.Context, _ connectSpec) (mcpConn, error) { return &fakeConn{}, nil }

	servers := map[string]any{"srv": map[string]any{
		"transport": "stdio", "command": "x",
		"auth": map[string]any{"type": "oauth2", "provider": "custom", "env_token_var": "TOK"},
	}}

	m.ensureConnected(callCtx("userA", "TOK", "tokenA", servers), "")
	m.ensureConnected(callCtx("userB", "TOK", "tokenB", servers), "")

	key := "srv" + specKeySep + connectSpec{Transport: "stdio", Command: "x"}.digest() + userKeySep
	entA, okA := m.pool.get(key + "userA")
	entB, okB := m.pool.get(key + "userB")
	if !okA || !okB {
		t.Fatalf("expected per-user entries, got A=%v B=%v", okA, okB)
	}
	if len(m.pool.servers()) != 2 {
		t.Fatal("auth stdio must not create a shared entry")
	}
	if entA.spec.Env["TOK"] != "tokenA" || entB.spec.Env["TOK"] != "tokenB" {
		t.Fatalf("token not injected per user: A=%q B=%q", entA.spec.Env["TOK"], entB.spec.Env["TOK"])
	}
}

func TestEnsureConnected_ReconnectsOnTokenChange(t *testing.T) {
	m := New()
	dials := 0
	m.pool.dialFn = func(_ context.Context, _ connectSpec) (mcpConn, error) { dials++; return &fakeConn{}, nil }
	servers := map[string]any{"srv": map[string]any{
		"transport": "stdio", "command": "x",
		"auth": map[string]any{"type": "oauth2", "provider": "custom", "env_token_var": "TOK"},
	}}

	m.ensureConnected(callCtx("userA", "TOK", "tok1", servers), "")
	m.ensureConnected(callCtx("userA", "TOK", "tok1", servers), "")
	if dials != 1 {
		t.Fatalf("expected 1 dial for unchanged token, got %d", dials)
	}
	m.ensureConnected(callCtx("userA", "TOK", "tok2", servers), "")
	if dials != 2 {
		t.Fatalf("expected redial on token change, got %d dials", dials)
	}
}

func TestEnsureConnected_EachUserGetsItsOwnConnection(t *testing.T) {
	m := New()
	m.pool.dialFn = func(_ context.Context, _ connectSpec) (mcpConn, error) { return &fakeConn{}, nil }
	servers := map[string]any{"web": map[string]any{"transport": "streamable_http", "url": "https://x"}}

	m.ensureConnected(callCtx("userA", "", "", servers), "")
	m.ensureConnected(callCtx("userB", "", "", servers), "")
	m.ensureConnected(callCtx("userA", "", "", servers), "")
	if len(m.pool.servers()) != 2 {
		t.Fatalf("one connection per user, got %d", len(m.pool.servers()))
	}
}

func TestEvictOldestUserConn_KeepsTheOneStillInUse(t *testing.T) {
	p := newPool(2)
	base := time.Now().Add(-time.Hour)
	for i, id := range []string{"s\x00u1", "s\x00u2", "s\x00u3"} {
		p.putEntry(&serverEntry{id: id, conn: &fakeConn{}, status: statusConnected, createdAt: base.Add(time.Duration(i) * time.Second)})
	}
	if _, release, ok := p.acquire("s\x00u1"); ok {
		release()
	}
	p.evictOldestUserConn(userKeySep, 3)
	if _, ok := p.get("s\x00u1"); !ok {
		t.Fatal("the connection used last must survive, even if it is the oldest")
	}
	if _, ok := p.get("s\x00u2"); ok {
		t.Fatal("the least recently used connection goes")
	}
}

func TestEvictOldestUserConn(t *testing.T) {
	p := newPool(2)
	base := time.Now()
	for i, id := range []string{"s\x00u1", "s\x00u2", "s\x00u3"} {
		p.putEntry(&serverEntry{id: id, conn: &fakeConn{}, status: statusConnected, createdAt: base.Add(time.Duration(i) * time.Second)})
	}
	p.evictOldestUserConn(userKeySep, 3)
	if _, ok := p.get("s\x00u1"); ok {
		t.Fatal("oldest per-user conn should have been evicted")
	}
	if _, ok := p.get("s\x00u2"); !ok {
		t.Fatal("newer conn must survive")
	}
}
