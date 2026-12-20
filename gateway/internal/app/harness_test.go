package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/config"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/db/dbtest"
)

// upstream is a fake OpenAI-compatible provider. Each test sets what it
// streams back and reads what it received.
type upstream struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	requests []map[string]any
	reply    func(w http.ResponseWriter, body map[string]any)
	// inlineCost marks the provider as reporting each call's cost inside the
	// response, as Vercel AI Gateway does.
	inlineCost bool
	// keepCacheMarkers marks the provider as taking cache_control markers.
	keepCacheMarkers bool
}

func newUpstream(t *testing.T) *upstream {
	u := &upstream{t: t}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !(strings.HasSuffix(r.URL.Path, "/chat/completions") || strings.HasSuffix(r.URL.Path, "/messages") || strings.HasSuffix(r.URL.Path, "/embeddings") || strings.HasSuffix(r.URL.Path, "/responses")) {
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"up-model","object":"model"}]}`))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		u.mu.Lock()
		u.requests = append(u.requests, body)
		reply := u.reply
		u.mu.Unlock()
		if reply == nil {
			http.Error(w, "no reply configured", http.StatusInternalServerError)
			return
		}
		reply(w, body)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *upstream) last() map[string]any {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.requests) == 0 {
		return nil
	}
	return u.requests[len(u.requests)-1]
}

// sse streams the given chunks as an OpenAI provider does, then [DONE].
func sse(chunks ...map[string]any) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		f := w.(http.Flusher)
		for _, c := range chunks {
			b, _ := json.Marshal(c)
			fmt.Fprintf(w, "data: %s\n\n", b)
			f.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		f.Flush()
	}
}

func textChunk(id, text string) map[string]any {
	return map[string]any{"id": id, "object": "chat.completion.chunk", "created": 1730000000, "model": "up-model",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": text}}}}
}

func finishChunk(id string, prompt, completion int) map[string]any {
	return map[string]any{"id": id, "object": "chat.completion.chunk", "created": 1730000000, "model": "up-model",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
		"usage":   map[string]any{"prompt_tokens": prompt, "completion_tokens": completion, "total_tokens": prompt + completion}}
}

// gateway is the real gateway, wired by Build, served over HTTP.
type gateway struct {
	t         *testing.T
	url       string
	pool      *db.Pool
	app       *App
	adminAuth []string
}

func newGateway(t *testing.T, mutate func(*config.Config)) *gateway {
	t.Helper()
	t.Setenv("TIDE_GATEWAY_DB_MAX_CONNS", "4")
	t.Setenv("TIDE_GATEWAY_ALLOW_LOOPBACK", "1")
	t.Setenv("TIDE_GATEWAY_STRIPE_SECRET_KEY", "")
	t.Setenv("TIDE_GATEWAY_PRODUCTS", "")
	cfg := config.Load()
	cfg.DatabaseURL = dbtest.DSN(t)
	cfg.ListenAddr = ""
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	cfg.MasterKey = hex.EncodeToString(key)
	cfg.AuthDisabled = true
	cfg.JWKSURL = ""
	cfg.AuthIssuers = ""
	cfg.PriceCatalogs = ""
	if mutate != nil {
		mutate(&cfg)
	}
	a, err := Build(context.Background(), cfg)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	srv := httptest.NewServer(a.Server.Handler())
	t.Cleanup(func() {
		srv.Close()
		a.Close()
	})
	pool, err := db.New(context.Background(), cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &gateway{t: t, url: srv.URL, pool: pool, app: a}
}

func (g *gateway) do(method, path string, body any, headers ...string) (int, []byte) {
	g.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, g.url+path, rd)
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func (g *gateway) admin(method, path string, body any) map[string]any {
	g.t.Helper()
	code, out := g.do(method, path, body, g.adminAuth...)
	if code/100 != 2 {
		g.t.Fatalf("%s %s: %d %s", method, path, code, out)
	}
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	return m
}

// route makes the alias reach the fake provider.
func (g *gateway) route(u *upstream, alias, realModel string) {
	g.t.Helper()
	g.addRoute(u, alias, realModel, 1, true)
}

// routeExtra adds another provider behind an alias that already exists.
func (g *gateway) routeExtra(u *upstream, alias, realModel string, priority int) {
	g.t.Helper()
	g.addRoute(u, alias, realModel, priority, false)
}

func (g *gateway) addRoute(u *upstream, alias, realModel string, priority int, newModel bool) {
	g.t.Helper()
	g.addRouteWith(u, alias, realModel, priority, newModel, "openai_compat", nil)
}

// price is a model's price per million tokens, as providers publish it.
type price struct{ input, output, cacheRead, cacheWrite float64 }

// routePriced makes the alias reach the fake provider speaking compat, at
// the given price.
func (g *gateway) routePriced(u *upstream, alias, realModel, compat string, p price) {
	g.t.Helper()
	g.addRouteWith(u, alias, realModel, 1, true, compat, &p)
}

func (g *gateway) addRouteWith(u *upstream, alias, realModel string, priority int, newModel bool, compat string, p *price) {
	g.t.Helper()
	base := u.srv.URL + "/v1"
	slug := fmt.Sprintf("fake%d%s", priority, strings.ReplaceAll(compat, "_", ""))
	if code, _ := g.do("GET", "/admin/providers/"+slug, nil, g.adminAuth...); code == http.StatusNotFound {
		prov := map[string]any{"slug": slug, "name": "Fake", "base_url": base, "compat": compat, "auth_type": "api_key"}
		meta := map[string]any{}
		if u.inlineCost {
			meta["inline_cost"] = true
		}
		if u.keepCacheMarkers {
			meta["keep_cache_control"] = true
		}
		if len(meta) > 0 {
			prov["metadata"] = meta
		}
		g.admin("POST", "/admin/providers", prov)
	}
	cred := g.admin("POST", "/admin/credentials", map[string]any{"provider_slug": slug, "label": alias, "raw_value": "sk-fake"})
	if newModel {
		m := map[string]any{"alias": alias, "provider_slug": slug, "real_model_id": realModel,
			"cost_per_1k_input_tokens": 0.0025, "cost_per_1k_output_tokens": 0.01, "max_context_tokens": 128000}
		if p != nil {
			m["cost_per_1k_input_tokens"], m["cost_per_1k_output_tokens"] = p.input/1000, p.output/1000
			m["cost_per_1k_cache_read_tokens"], m["cost_per_1k_cache_write_tokens"] = p.cacheRead/1000, p.cacheWrite/1000
		}
		g.admin("POST", "/admin/models", m)
	}
	g.admin("POST", "/admin/routes", map[string]any{"model_alias": alias, "credential_id": cred["id"], "priority": priority,
		"provider_slug": slug, "real_model_id": realModel, "compat": compat, "base_url": base})
}

func (g *gateway) routeAs(u *upstream, alias, realModel, adminToken string) {
	g.t.Helper()
	g.adminAuth = []string{"Authorization", "Bearer " + adminToken}
	g.route(u, alias, realModel)
}

// stream posts a streamed chat and returns every SSE data payload.
func (g *gateway) stream(body map[string]any, headers ...string) (int, []string) {
	g.t.Helper()
	body["stream"] = true
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", g.url+"/v1/chat/completions", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatal(err)
	}
	defer resp.Body.Close()
	var events []string
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if data, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			events = append(events, data)
		}
	}
	return resp.StatusCode, events
}

// eventually polls until cond holds; usage rows are written asynchronously.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("never happened: %s", what)
}

func chatOf(text string) map[string]any {
	return map[string]any{"model": "m1", "messages": []any{map[string]any{"role": "user", "content": text}}}
}

func jsonReply(text string) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "chatcmpl-u1", "object": "chat.completion", "created": 1730000000, "model": "up-model",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": text}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 9, "completion_tokens": 4, "total_tokens": 13}})
	}
}

func (u *upstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.requests)
}

func jsonReplyUsage(text string, prompt, completion int) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "chatcmpl-u1", "object": "chat.completion", "created": 1730000000, "model": "up-model",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": text}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": prompt, "completion_tokens": completion, "total_tokens": prompt + completion}})
	}
}
