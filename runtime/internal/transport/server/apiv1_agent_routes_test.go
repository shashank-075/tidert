package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
	"github.com/tidert/tidert/runtime/pkg/harness"
)

type oneShotEcho struct{}

func (oneShotEcho) InvokeOneShot(_ context.Context, req harness.OneShotInvokeRequest) (*harness.OneShotInvokeResult, error) {
	return &harness.OneShotInvokeResult{Content: "echo: " + req.Input}, nil
}

func TestV1AgentRoutes_AnswerWhatTheSpecSays(t *testing.T) {
	x := newV1Harness(t)
	root := t.TempDir()
	bundle := filepath.Join(root, "shop")
	if err := os.MkdirAll(filepath.Join(bundle, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "docs", "start.md"), []byte("# Start\n\nAsk for opening hours."), 0o644); err != nil {
		t.Fatal(err)
	}
	x.d.cfg.Apps.Root = root
	def := &schema.AppDefinition{Docs: &schema.DocsBlock{Pages: []schema.DocsPage{{ID: "start", Title: "Getting started", Path: "docs/start.md"}}}}
	x.d.appMgr = skillApps{&fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"shop": {Definition: def}}}}
	x.d.oneShot = oneShotEcho{}
	inner := chi.NewRouter()
	inner.Get("/api/apps/shop/icon", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>`))
	})
	x.d.v1Handler = inner

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)
	_, minted := x.do(t, "POST", "/v1/users/claire/token", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	auth := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}

	rec, out := x.do(t, "GET", "/v1/agents", auth, "")
	if data, _ := out["data"].([]any); rec.Code != http.StatusOK || len(data) != 1 || data[0].(map[string]any)["id"] != "shop" {
		t.Fatalf("list: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "GET", "/v1/agents/lookup?name=SHOP", auth, "")
	if rec.Code != http.StatusOK || out["id"] != "shop" {
		t.Fatalf("lookup, case ignored: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "GET", "/v1/agents/shop", auth, "")
	if _, has := out["interface"].(map[string]any); rec.Code != http.StatusOK || !has {
		t.Fatalf("one agent with its interface: %d %v", rec.Code, out)
	}
	rec, _ = x.do(t, "GET", "/v1/agents/shop/icon", auth, "")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/svg+xml" {
		t.Fatalf("icon: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	rec, out = x.do(t, "GET", "/v1/agents/shop/docs", auth, "")
	if data, _ := out["data"].([]any); rec.Code != http.StatusOK || len(data) != 1 || out["default_page"] != "start" {
		t.Fatalf("docs: %d %v", rec.Code, out)
	}
	rec, out = x.do(t, "GET", "/v1/agents/shop/docs/start", auth, "")
	if rec.Code != http.StatusOK || out["title"] != "Getting started" || !strings.Contains(out["markdown"].(string), "opening hours") {
		t.Fatalf("docs page: %d %v", rec.Code, out)
	}
	rec, _ = x.do(t, "GET", "/v1/agents/shop/llms.txt", auth, "")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("agent llms.txt: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	rec, out = x.do(t, "POST", "/v1/agents/shop/invoke", auth, `{"input":"hello"}`)
	if rec.Code != http.StatusOK || out["agent"] != "shop" || out["output"] != "echo: hello" {
		t.Fatalf("invoke: %d %v", rec.Code, out)
	}
	rec, _ = x.do(t, "GET", "/v1/llms.txt", nil, "")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("llms.txt: %d", rec.Code)
	}
}
