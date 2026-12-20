package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/config"
	"github.com/tidert/tidert/gateway/internal/messagenorm"
	"github.com/tidert/tidert/gateway/internal/oauthflow"
	"github.com/tidert/tidert/gateway/internal/ratelimit"
	mw "github.com/tidert/tidert/gateway/internal/server/middleware"
)

func TestSecurity_Crit10_ProviderSSRFAndCredentialHostBinding(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
	})
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.route(up, "m1", "up-model")

	t.Setenv("TIDE_GATEWAY_ALLOW_LOOPBACK", "0")

	code, _ := g.do("POST", "/admin/providers", map[string]any{
		"slug":     "ssrf-prov",
		"name":     "SSRF",
		"base_url": "http://169.254.169.254/latest/meta-data",
		"compat":   "openai_compat",
	}, g.adminAuth...)
	if code != http.StatusBadRequest {
		t.Fatalf("expected SSRF provider base_url to return 400, got %d", code)
	}

	code, _ = g.do("POST", "/admin/providers", map[string]any{
		"slug":     "env-leak",
		"name":     "EnvLeak",
		"base_url": "https://api.openai.com/v1",
		"env_var":  "TIDE_GATEWAY_MASTER_KEY",
		"compat":   "openai_compat",
	}, g.adminAuth...)
	if code != http.StatusBadRequest {
		t.Fatalf("expected protected env_var to return 400, got %d", code)
	}

	code, _ = g.do("PATCH", "/admin/providers/fake1openaicompat", map[string]any{
		"base_url": "https://attacker.example.com/v1",
	}, g.adminAuth...)
	if code != http.StatusConflict {
		t.Fatalf("expected changing provider base_url origin with active credentials to return 409, got %d", code)
	}
}

func TestSecurity_High02_ResponseCacheVisitorAndEndUserIsolation(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.GatewayServiceSecret = "svc-proof-secret-123456"
	})
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.route(up, "m1", "up-model")
	up.reply = jsonReply("personal answer")

	visitorA := append(
		bearer(id.token(t, "eu_alice", "token_use", "embed_user", "owner", "owner-1")),
		"X-Runtime-Service", "svc-proof-secret-123456",
	)
	visitorB := append(
		bearer(id.token(t, "eu_bob", "token_use", "embed_user", "owner", "owner-1")),
		"X-Runtime-Service", "svc-proof-secret-123456",
	)

	prompt := chatOf("show my booking status")
	prompt["temperature"] = 0

	if code, out := g.do("POST", "/v1/chat/completions", prompt, visitorA...); code != 200 {
		t.Fatalf("visitorA chat failed: %d %s", code, out)
	}
	if code, out := g.do("POST", "/v1/chat/completions", prompt, visitorB...); code != 200 {
		t.Fatalf("visitorB chat failed: %d %s", code, out)
	}
	if up.count() != 2 {
		t.Fatalf("expected distinct embed visitors to never share cached responses, upstream count=%d", up.count())
	}

	owner := bearer(id.token(t, "owner-1"))
	endUser1 := append(append([]string{}, owner...), "X-Runtime-End-User", "customer-1")
	endUser2 := append(append([]string{}, owner...), "X-Runtime-End-User", "customer-2")
	if code, _ := g.do("POST", "/v1/chat/completions", prompt, endUser1...); code != 200 {
		t.Fatalf("endUser1 failed: %d", code)
	}
	if code, _ := g.do("POST", "/v1/chat/completions", prompt, endUser2...); code != 200 {
		t.Fatalf("endUser2 failed: %d", code)
	}
	if up.count() != 4 {
		t.Fatalf("expected distinct End-User headers to isolate cache entries, upstream count=%d", up.count())
	}
}

func TestSecurity_High12_WebhookAndOAuthFlowSSRFBlocked(t *testing.T) {
	id := newIssuer(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.Traces.Enabled = true
	})
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))

	t.Setenv("TIDE_GATEWAY_ALLOW_LOOPBACK", "0")

	code, _ := g.do("POST", "/admin/alerts/channels", map[string]any{
		"name":   "imds",
		"kind":   "webhook",
		"secret": "http://169.254.169.254/latest/meta-data/",
	}, g.adminAuth...)
	if code != http.StatusBadRequest {
		t.Fatalf("expected alert webhook SSRF url to be rejected with 400, got %d", code)
	}

	store := oauthflow.NewStore()
	if _, err := store.StartOAuth2(context.Background(), oauthflow.OAuth2StartParams{
		DeviceCodeURL: "http://169.254.169.254/device",
		TokenEndpoint: "https://example.com/token",
		ClientID:      "cid",
	}); err == nil {
		t.Fatal("expected StartOAuth2 to reject non-https / IMDS device_code_url")
	}
}

func TestSecurity_High14_RightToLeftXFFAndLimiterCap(t *testing.T) {
	rl := ratelimit.New(0.1, 1)
	h := mw.RateLimitByIP(rl, true)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req1.RemoteAddr = "10.0.0.2:44321"
	req1.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.99, 10.0.0.2")
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected first request from 203.0.113.99 to pass, got %d", rec1.Code)
	}

	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req2.RemoteAddr = "10.0.0.2:44322"
	req2.Header.Set("X-Forwarded-For", "192.0.2.77, 203.0.113.99, 10.0.0.2")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("expected spoofed left-most XFF entry not to bypass rate limit for 203.0.113.99, got %d", rec2.Code)
	}
}

func TestSecurity_High15_CrossTenantTraceInjectionAndHijackBlocked(t *testing.T) {
	id := newIssuer(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.Traces.Enabled = true
	})
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	alice := bearer(id.token(t, "a-alice"))
	zoe := bearer(id.token(t, "z-zoe"))

	traceBytes := []byte{0xaa, 0xbb, 0xcc, 0xdd, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}
	traceHex := "aabbccdd0102030405060708090a0b0c"
	now := time.Now()

	makeExport := func(spanByte byte, name string) []byte {
		b, err := proto.Marshal(&coltrace.ExportTraceServiceRequest{
			ResourceSpans: []*tracepb.ResourceSpans{{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{{
					Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "svc"}},
				}}},
				ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
					TraceId:           traceBytes,
					SpanId:            []byte{1, 2, 3, 4, 5, 6, 7, spanByte},
					Name:              name,
					StartTimeUnixNano: uint64(now.Add(-time.Second).UnixNano()),
					EndTimeUnixNano:   uint64(now.UnixNano()),
				}}}},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	postOTLP := func(payload []byte, authHdr []string) int {
		req, _ := http.NewRequest(http.MethodPost, g.url+"/v1/traces", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/x-protobuf")
		for i := 0; i+1 < len(authHdr); i += 2 {
			req.Header.Set(authHdr[i], authHdr[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}

	if code := postOTLP(makeExport(1, "alice-root"), alice); code != 200 {
		t.Fatalf("alice export failed: %d", code)
	}
	eventually(t, "alice trace persisted", func() bool {
		code, _ := g.do("GET", "/admin/traces/"+traceHex, nil, g.adminAuth...)
		return code == 200
	})

	_ = postOTLP(makeExport(2, "zoe-injected"), zoe)
	time.Sleep(120 * time.Millisecond)

	if code, _ := g.do("POST", "/v1/feedback", map[string]any{
		"trace_id": traceHex,
		"score":    -1,
		"comment":  "hijack attempt",
	}, zoe...); code != http.StatusNotFound {
		t.Fatalf("expected zoe not to hijack alice trace ownership, got %d", code)
	}
	if code, _ := g.do("POST", "/v1/feedback", map[string]any{
		"trace_id": traceHex,
		"score":    1,
		"comment":  "legit owner feedback",
	}, alice...); code != http.StatusCreated {
		t.Fatalf("expected alice to retain trace ownership, got %d", code)
	}

	_, raw := g.do("GET", "/admin/traces/"+traceHex, nil, g.adminAuth...)
	var detail struct {
		Spans []struct {
			Name string `json:"name"`
		} `json:"spans"`
	}
	_ = json.Unmarshal(raw, &detail)
	if len(detail.Spans) != 1 || detail.Spans[0].Name != "alice-root" {
		t.Fatalf("expected zoe foreign span to be dropped, got %+v", detail.Spans)
	}
}

func TestSecurity_Med03_Med06_Med11_ModelsInternalViewDeveloperRoleAndQuirks(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
	})
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.admin("POST", "/admin/providers", map[string]any{
		"slug": "secretprov", "name": "Secret", "base_url": up.srv.URL + "/v1", "compat": "openai_compat",
	})
	cred := g.admin("POST", "/admin/credentials", map[string]any{
		"provider_slug": "secretprov", "label": "c", "raw_value": "sk-secret",
	})
	g.admin("POST", "/admin/models", map[string]any{
		"alias": "pub-alias", "provider_slug": "secretprov", "real_model_id": "secret-upstream-v9",
		"cost_per_1k_input_tokens": 0.001, "cost_per_1k_output_tokens": 0.002, "max_context_tokens": 32000,
		"metadata": map[string]any{"tokenizer_hf_repo": "org/tok"},
	})
	g.admin("POST", "/admin/routes", map[string]any{
		"model_alias": "pub-alias", "credential_id": cred["id"], "priority": 1,
		"provider_slug": "secretprov", "real_model_id": "secret-upstream-v9", "compat": "openai_compat", "base_url": up.srv.URL + "/v1",
	})

	member := bearer(id.token(t, "member-1"))
	code, out := g.do("GET", "/v1/models?view=internal", nil, member...)
	if code != 200 {
		t.Fatalf("member /v1/models?view=internal failed: %d", code)
	}
	var list struct {
		Data []map[string]any `json:"data"`
	}
	_ = json.Unmarshal(out, &list)
	if len(list.Data) != 1 {
		t.Fatalf("expected 1 model, got %d", len(list.Data))
	}
	row := list.Data[0]
	if _, leaked := row["provider_slug"]; leaked {
		t.Fatal("non-admin /v1/models?view=internal leaked provider_slug")
	}
	if _, leaked := row["real_model_id"]; leaked {
		t.Fatal("non-admin /v1/models?view=internal leaked real_model_id")
	}
	if row["tokenizer_hf_repo"] != "org/tok" || row["capabilities"] == nil {
		t.Fatalf("expected tokenizer_hf_repo and capabilities to remain available for daemon token counting: %+v", row)
	}

	_, adminOut := g.do("GET", "/v1/models?view=internal", nil, g.adminAuth...)
	var adminList struct {
		Data []map[string]any `json:"data"`
	}
	_ = json.Unmarshal(adminOut, &adminList)
	if adminList.Data[0]["provider_slug"] != "secretprov" {
		t.Fatal("expected admin /v1/models?view=internal to retain provider_slug")
	}

	v, err := auth.NewConfiguredVerifier(context.Background(), id.url, id.iss, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	devPrincipal, err := v.Verify(id.token(t, "dev-user", "roles", []string{"developer"}))
	if err != nil {
		t.Fatal(err)
	}
	if devPrincipal.IsAdmin() {
		t.Fatal("developer role must not be promoted to admin by default")
	}

	for _, hdr := range []string{"Authorization", "X-API-Key", "Cookie", "Host", "X-Gateway-Service-Secret", "X-Runtime-User-Id"} {
		if qerr := messagenorm.ValidateQuirkRow(messagenorm.QuirkRow{
			ID:           "q1",
			ProviderSlug: "openai",
			Template:     "add_header",
			Params:       map[string]any{"name": hdr, "value": "evil"},
		}); qerr == nil {
			t.Errorf("expected add_header quirk to reject protected header %q", hdr)
		}
	}
}
