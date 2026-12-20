//go:build integration

// Project prepaid accounts over HTTP against a REAL Postgres:
//
//	go test -tags=integration -v ./internal/server/routes/ -run TestIntegration_Projects -timeout 5m

package routes

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/db/dbtest"
)

func newProjectsServer(t *testing.T) (*db.Pool, context.Context, *auth.APIKeyVerifier, func(p *auth.Principal, method, path, body string) (int, map[string]any)) {
	t.Helper()
	pool, ctx := dbtest.Open(t)
	verifier, err := auth.NewAPIKeyVerifier(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	h := &ProjectsHandler{DB: pool, APIKeyVerifier: verifier, KeysEnabled: true}
	r := chi.NewRouter()
	r.Put("/v1/projects/{project_id}/mode", h.SetMode)
	r.Put("/v1/projects/{project_id}/account", h.EnsureAccount)
	r.Get("/v1/projects/{project_id}/account", h.GetAccount)
	r.Post("/v1/projects/{project_id}/keys", h.CreateKey)
	r.Delete("/v1/projects/{project_id}/keys/{key_id}", h.RevokeKey)
	r.Get("/v1/projects/{project_id}/usage", h.Usage)
	do := func(p *auth.Principal, method, path, body string) (int, map[string]any) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if p != nil {
			req = req.WithContext(auth.WithPrincipal(req.Context(), p))
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	return pool, ctx, verifier, do
}

func TestIntegration_ProjectsAccountKeyUsage(t *testing.T) {
	pool, ctx, verifier, do := newProjectsServer(t)
	alice := &auth.Principal{UserID: "alice", TokenType: "access"}
	bob := &auth.Principal{UserID: "bob", TokenType: "access"}
	base := "/v1/projects/p-1"

	if code, out := do(alice, "PUT", base+"/account", `{"name":"Support"}`); code != 200 || out["balance_usd"] != 0.0 {
		t.Fatalf("open: %d %v", code, out)
	}
	if code, _ := do(alice, "PUT", base+"/account", `{"name":"Support 2"}`); code != 200 {
		t.Fatalf("re-open by its creator must be idempotent: %d", code)
	}

	// Nobody else can see, claim, key, or read it.
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/account", `{}`}, {"GET", "/account", ""}, {"POST", "/keys", ""}, {"GET", "/usage", ""},
	} {
		if code, _ := do(bob, c.method, base+c.path, c.body); code != 404 {
			t.Errorf("bob %s %s: %d (want 404)", c.method, c.path, code)
		}
	}
	// Only a creator session manages a project.
	for _, p := range []*auth.Principal{
		{UserID: "alice", TokenType: "api_key"},
		{UserID: "alice", TokenType: "access", EmbedUser: "eu_1"},
		{UserID: "proj_p-1", TokenType: "access"},
	} {
		if code, _ := do(p, "POST", base+"/keys", ""); code != 403 {
			t.Errorf("principal %+v minting a project key: %d (want 403)", p, code)
		}
	}
	if code, _ := do(nil, "GET", base+"/account", ""); code != 401 {
		t.Errorf("anonymous: %d", code)
	}
	if code, _ := do(alice, "PUT", "/v1/projects/bad%20id/account", ""); code != 400 {
		t.Errorf("invalid project id: %d", code)
	}

	// The key bills the project identity, with model scopes only.
	code, key := do(alice, "POST", base+"/keys", "")
	if code != 201 {
		t.Fatalf("create key: %d %v", code, key)
	}
	p, err := verifier.Verify(key["token"].(string))
	if err != nil || p.UserID != "proj_p-1" || p.TokenType != "api_key" {
		t.Fatalf("project key must resolve to the project identity: %+v err=%v", p, err)
	}
	for _, s := range p.Roles {
		if strings.HasPrefix(s, "keys:") || strings.HasPrefix(s, "usage:") {
			t.Errorf("project key carries management scope %q", s)
		}
	}

	// A project starts in test mode; going live needs a funded balance.
	if code, out := do(alice, "PUT", base+"/mode", `{"mode":"live"}`); code != 409 {
		t.Fatalf("live without balance: %d %v", code, out)
	}
	if code, _ := do(bob, "PUT", base+"/mode", `{"mode":"live"}`); code != 404 {
		t.Fatalf("bob switching alice's project: %d", code)
	}
	if _, err := pool.CreditOverage(ctx, "proj_p-1", 5); err != nil {
		t.Fatal(err)
	}
	if code, out := do(alice, "PUT", base+"/mode", `{"mode":"live"}`); code != 200 || out["mode"] != "live" {
		t.Fatalf("go live: %d %v", code, out)
	}

	// Usage of a project is stored under its creator and tagged with it.
	eu := func(s string) *string { return &s }
	repo := db.NewUsageRepo(pool)
	for _, ev := range []db.UsageEvent{
		{UserID: "proj_p-1", EndUser: eu("eu_a"), PromptTokens: 100, CompletionTokens: 10, TotalCostUSD: 0.5},
		{UserID: "proj_p-1", EndUser: eu("eu_a"), PromptTokens: 50, CompletionTokens: 5, TotalCostUSD: 0.25},
		{UserID: "proj_p-1", EndUser: eu("eu_b"), PromptTokens: 10, CompletionTokens: 1, TotalCostUSD: 0.1},
		{UserID: "alice", PromptTokens: 999, CompletionTokens: 999, TotalCostUSD: 9},
	} {
		if err := repo.Insert(ctx, ev); err != nil {
			t.Fatalf("insert %+v: %v", ev, err)
		}
	}
	var owners, tagged int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FILTER (WHERE user_id = 'alice'), COUNT(project_account) FROM gateway_usage_events`).Scan(&owners, &tagged)
	if owners != 4 || tagged != 3 {
		t.Fatalf("project events must be stored under the creator and tagged: owner rows=%d tagged=%d", owners, tagged)
	}
	code, usage := do(alice, "GET", base+"/usage?days=7", "")
	if code != 200 {
		t.Fatalf("usage: %d %v", code, usage)
	}
	total := usage["total"].(map[string]any)
	if total["requests"] != 3.0 || total["input_tokens"] != 160.0 {
		t.Fatalf("total: %v", total)
	}
	users := usage["end_users"].([]any)
	if len(users) != 2 || users[0].(map[string]any)["end_user"] != "eu_a" || users[0].(map[string]any)["cost_usd"] != 0.75 {
		t.Fatalf("per end user: %v", users)
	}

	// Revoke: bob cannot, alice can, and the key stops working at once.
	keyID := key["id"].(string)
	if code, _ := do(bob, "DELETE", base+"/keys/"+keyID, ""); code != 404 {
		t.Errorf("bob revoking alice's project key: %d", code)
	}
	if code, _ := do(alice, "DELETE", base+"/keys/"+keyID, ""); code != 204 {
		t.Fatalf("revoke: %d", code)
	}
	if _, err := verifier.Verify(key["token"].(string)); err == nil {
		t.Fatal("revoked project key still accepted")
	}
}
