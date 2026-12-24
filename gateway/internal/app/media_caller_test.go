package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/config"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/modal"
	modalcfg "github.com/tidert/tidert/gateway/internal/modal/config"
	"github.com/tidert/tidert/gateway/internal/modal/providers/systemone"
	modalserver "github.com/tidert/tidert/gateway/internal/modal/server"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/usage"
)

// The calls served by gateway-modal once named their user and nothing else, and a decision that failed left no trace:
// nobody could tell which app was spending, or that its decisions were refused.
func TestMediaCalls_AreFiledUnderTheirAppAndAFailedDecisionIsRecorded(t *testing.T) {
	id := newIssuer(t)
	var cfg config.Config
	g := newGateway(t, func(c *config.Config) { id.trust(c); cfg = *c })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))

	answer := func(w http.ResponseWriter) {
		_, _ = io.WriteString(w, `{"model":"jev","answers":{"ok":{"noul":0.9}},"usage":{"input_tokens":700,"output_tokens":3}}`)
	}
	reply := answer
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reply(w) }))
	defer up.Close()
	g.admin("POST", "/admin/providers", map[string]any{"slug": "judge", "name": "Judge", "compat": "systemone", "auth_type": "api_key", "base_url": up.URL})
	cred := g.admin("POST", "/admin/credentials", map[string]any{"provider_slug": "judge", "label": "x", "raw_value": "sk-fake"})
	g.admin("POST", "/admin/models", map[string]any{"alias": "jev", "kind": "decision", "provider_slug": "judge", "real_model_id": "jev", "cost_per_1k_input_tokens": 0.001})
	g.admin("POST", "/admin/routes", map[string]any{"model_alias": "jev", "credential_id": cred["id"], "priority": 1, "provider_slug": "judge", "real_model_id": "jev", "compat": "systemone", "base_url": up.URL})
	g.admin("POST", "/admin/providers", map[string]any{"slug": "fakemedia", "name": "Fake", "compat": "fakemedia", "auth_type": "api_key"})
	g.admin("POST", "/admin/credentials", map[string]any{"provider_slug": "fakemedia", "label": "x", "raw_value": "sk-fake"})
	g.admin("POST", "/admin/models", map[string]any{"alias": "img", "kind": "image", "provider_slug": "fakemedia", "real_model_id": "img", "cost_per_image": 0.04})

	ctx := context.Background()
	cipher, err := credentials.NewCipher(cfg.MasterKey)
	if err != nil {
		t.Fatal(err)
	}
	issuers, _ := auth.ParseIssuers(cfg.AuthIssuers)
	verifier, err := auth.NewConfiguredVerifier(ctx, "", "", nil, issuers)
	if err != nil {
		t.Fatal(err)
	}
	creds, repo := credentials.NewRepo(g.pool, cipher, time.Minute), models.NewRepo(g.pool, time.Minute)
	registry := modal.NewRegistry(creds, repo)
	registry.RegisterDecision("systemone", systemone.New())
	registry.RegisterImage("fakemedia", &fakeMedia{})
	recorder := usage.NewRecorder(db.NewUsageRepo(g.pool), 1, 64)
	srv := httptest.NewServer(modalserver.New(modalcfg.Load(), modalserver.Deps{Verifier: verifier, Registry: registry, Models: repo, Credentials: creds, Recorder: recorder}).Handler)
	t.Cleanup(func() { srv.Close(); recorder.Shutdown() })

	post := func(user, path, body string) int {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(body))
		who := bearer(id.token(t, user, "scope", "images:write decisions:write"))
		req.Header.Set(who[0], who[1])
		req.Header.Set("X-Runtime-App-Id", "production/shop")
		req.Header.Set("X-Runtime-Session-Id", "s-1")
		req.Header.Set("X-Runtime-Agent-Id", "seller")
		req.Header.Set("X-Runtime-Agent-Role", "tool_search")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	const question = `{"model":"jev","state":"x","questions":{"ok":{"type":"noul","instructions":["ok?"]}}}`
	if code := post("ada", "/v1/decisions", question); code != 200 {
		t.Fatalf("decision: %d", code)
	}
	if code := post("ivy", "/v1/images/generations", `{"model":"img","prompt":"p"}`); code != 200 {
		t.Fatalf("image: %d", code)
	}
	reply = func(w http.ResponseWriter) { http.Error(w, "slow down", http.StatusTooManyRequests) }
	if code := post("bob", "/v1/decisions", question); code != 429 {
		t.Fatalf("a refused decision: %d", code)
	}

	for user, want := range map[string]string{
		"ada": "decision|jev|production/shop|s-1|seller|tool_search||0",
		"ivy": "image.generate|img|production/shop|s-1|seller|tool_search||0",
		"bob": "decision|jev|production/shop|s-1|seller|tool_search|rate_limit|429",
	} {
		var got string
		eventually(t, "the call of "+user+" is recorded", func() bool {
			var kind, model, app, sid, agent, role, code string
			var status int
			if g.pool.QueryRow(ctx, `SELECT kind, model, COALESCE(app_id,''), COALESCE(external_sid,''), COALESCE(agent_id,''), COALESCE(agent_role,''),
				COALESCE(error_code,''), COALESCE(upstream_status,0) FROM gateway_usage_events WHERE user_id = $1`, user).
				Scan(&kind, &model, &app, &sid, &agent, &role, &code, &status) != nil {
				return false
			}
			got = strings.Join([]string{kind, model, app, sid, agent, role, code}, "|") + "|" + map[bool]string{true: "0", false: "429"}[status == 0]
			return true
		})
		if got != want {
			t.Errorf("%s: recorded %q, want %q", user, got, want)
		}
	}
	var cost float64
	if err := g.pool.QueryRow(ctx, `SELECT total_cost_usd::float8 FROM gateway_usage_events WHERE user_id = 'bob'`).Scan(&cost); err != nil || cost != 0 {
		t.Errorf("a decision without an answer costs %v (%v), want nothing", cost, err)
	}
}
