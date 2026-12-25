package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tidert/tidert/gateway/internal/config"
)

// The key of a model lives in the gateway's database. When the database does
// not answer, the caller must read a passing failure it can try again, never
// "bad request": a client that records a refused document would drop it.
func TestDatabaseOutage_TheCallerIsToldToTryAgain(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.route(up, "m1", "up-model")
	up.reply = jsonReply("back")

	ctx := context.Background()
	rename := func(from, to string) {
		t.Helper()
		if _, err := g.pool.Exec(ctx, "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
			t.Fatal(err)
		}
	}
	rename("gateway_credentials", "gateway_credentials_away")

	streamed := chatOf("hi")
	streamed["stream"] = true
	withFallback := chatOf("hi")
	withFallback["models"] = []string{"m1"}
	for name, call := range map[string]struct {
		path string
		body map[string]any
	}{
		"chat":          {"/v1/chat/completions", chatOf("hi")},
		"stream":        {"/v1/chat/completions", streamed},
		"with-fallback": {"/v1/chat/completions", withFallback},
		"messages":      {"/v1/messages", map[string]any{"model": "m1", "max_tokens": 10, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}},
		"responses":     {"/v1/responses", map[string]any{"model": "m1", "input": "hi"}},
		"embeddings":    {"/v1/embeddings", map[string]any{"model": "m1", "input": "hi"}},
	} {
		code, header, out := g.post(call.path, call.body, bearer(id.token(t, name))...)
		if code != http.StatusServiceUnavailable || header.Get("Retry-After") == "" || !strings.Contains(out, "try again") {
			t.Errorf("%s: got %d, Retry-After %q, %s; want 503 and to try again", name, code, header.Get("Retry-After"), out)
		}
		eventually(t, "the failed call of "+name+" is kept", func() bool {
			var errCode string
			err := g.pool.QueryRow(ctx, `SELECT COALESCE(error_code, '') FROM gateway_usage_events WHERE user_id = $1`, name).Scan(&errCode)
			return err == nil && errCode == "gateway_database_unavailable"
		})
	}
	if up.count() != 0 {
		t.Fatalf("the provider was called %d times without a key", up.count())
	}

	rename("gateway_credentials_away", "gateway_credentials")
	if code, _, out := g.post("/v1/chat/completions", chatOf("hi"), bearer(id.token(t, "after"))...); code != http.StatusOK {
		t.Fatalf("once the database answers again: %d %s", code, out)
	}
}

func (g *gateway) post(path string, body map[string]any, headers ...string) (int, http.Header, string) {
	g.t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, g.url+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(out)
}
