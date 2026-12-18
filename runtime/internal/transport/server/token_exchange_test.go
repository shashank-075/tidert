package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	"github.com/tidert/tidert/runtime/internal/platform/config"
)

const (
	exchangeClientID     = "myapp-backend"
	exchangeClientSecret = "s3cret-of-the-backend"
)

func secretHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

type exchangeBench struct {
	exchange *TokenExchange
	verifier *JWTVerifier
	host     *ecIssuer
	handler  http.Handler
}

// A daemon trusting a host application's issuer for token exchange only, with
// that application's backend registered as an exchange client.
func newExchangeBench(t *testing.T, keyFile string) *exchangeBench {
	t.Helper()
	host := newECIssuer(t, "host-1")
	hostIssuer := TrustedIssuer{
		ID: "myapp", Issuer: host.issuer(), Audience: "authenticated", JWKS: host.jwks(t),
		SubjectPrefix: "myapp:", TenantClaim: "app_metadata.org_id", RequireTenant: true, RequireExpiry: true,
		AllowedFor: []string{IssuerUseTokenExchange},
	}
	exchange, err := NewTokenExchange(config.TokenExchange{
		Enabled:  true,
		Issuer:   "https://runtime.example.com",
		Audience: "tide",
		TokenTTL: 10 * time.Minute,
		KeyFile:  keyFile,
		Clients: []config.ExchangeClient{
			{ID: exchangeClientID, SecretSHA256: secretHash(exchangeClientSecret), Issuers: []string{"myapp"}},
			{ID: "other-backend", SecretSHA256: secretHash("other-secret"), Issuers: []string{"other"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	verifier := NewMultiIssuerVerifier(time.Minute, hostIssuer, exchange.TrustedIssuer())
	exchange.UseVerifier(verifier)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth/token", exchange.ServeToken)
	mux.HandleFunc("GET /.well-known/jwks.json", (&Daemon{tokenExchange: exchange}).serveJWKS)
	return &exchangeBench{exchange: exchange, verifier: verifier, host: host, handler: mux}
}

func (b *exchangeBench) post(t *testing.T, form url.Values, clientID, secret string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if clientID != "" {
		req.SetBasicAuth(clientID, secret)
	}
	rec := httptest.NewRecorder()
	b.handler.ServeHTTP(rec, req)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("a token response is never cached: Cache-Control=%q", cc)
	}
	return rec.Code, body
}

func exchangeForm(subjectToken string) url.Values {
	return url.Values{
		"grant_type":         {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"subject_token":      {subjectToken},
		"subject_token_type": {"urn:ietf:params:oauth:token-type:jwt"},
		"audience":           {"tide"},
	}
}

func TestTokenExchange_AHostBackendTradesItsUsersTokenForARuntimeToken(t *testing.T) {
	b := newExchangeBench(t, filepath.Join(t.TempDir(), "signing-key.pem"))

	code, body := b.post(t, exchangeForm(b.host.sign(t, hostUserClaims(b.host))), exchangeClientID, exchangeClientSecret)
	if code != http.StatusOK {
		t.Fatalf("exchange: %d %v", code, body)
	}
	if body["token_type"] != "Bearer" || body["issued_token_type"] != "urn:ietf:params:oauth:token-type:jwt" {
		t.Fatalf("an RFC 8693 response: %v", body)
	}
	if ttl, _ := body["expires_in"].(float64); ttl <= 0 || ttl > 600 {
		t.Fatalf("a short-lived token: expires_in=%v", body["expires_in"])
	}

	token, _ := body["access_token"].(string)
	c, err := b.verifier.Verify(context.Background(), token)
	if err != nil {
		t.Fatalf("the issued token opens a session on the daemon: %v", err)
	}
	if c.UserID != "myapp:4f1c0d2e-0000-4000-8000-000000000001" || c.Tenant != "myapp:org_82" {
		t.Fatalf("the user and tenant carry over, namespaced: %+v", c)
	}
	if c.Raw["azp"] != exchangeClientID || c.Issuer != "https://runtime.example.com" {
		t.Fatalf("the token names the client that asked for it and the daemon as issuer: %v", c.Raw)
	}
	if aud, _ := jwt.MapClaims(c.Raw).GetAudience(); len(aud) != 1 || aud[0] != "tide" {
		t.Fatalf("the token is for the runtime only: aud=%v", aud)
	}
}

func TestTokenExchange_RefusesWhatItCannotVouchFor(t *testing.T) {
	b := newExchangeBench(t, filepath.Join(t.TempDir(), "signing-key.pem"))
	userToken := b.host.sign(t, hostUserClaims(b.host))

	cases := []struct {
		name       string
		form       url.Values
		client     string
		secret     string
		wantStatus int
		wantError  string
	}{
		{"no client", exchangeForm(userToken), "", "", http.StatusUnauthorized, "invalid_client"},
		{"wrong secret", exchangeForm(userToken), exchangeClientID, "guess", http.StatusUnauthorized, "invalid_client"},
		{"unknown client", exchangeForm(userToken), "someone", exchangeClientSecret, http.StatusUnauthorized, "invalid_client"},
		{"other grant", func() url.Values { f := exchangeForm(userToken); f.Set("grant_type", "client_credentials"); return f }(),
			exchangeClientID, exchangeClientSecret, http.StatusBadRequest, "unsupported_grant_type"},
		{"other audience", func() url.Values { f := exchangeForm(userToken); f.Set("audience", "runtime-gateway"); return f }(),
			exchangeClientID, exchangeClientSecret, http.StatusBadRequest, "invalid_target"},
		{"no subject token", func() url.Values { f := exchangeForm(userToken); f.Del("subject_token"); return f }(),
			exchangeClientID, exchangeClientSecret, http.StatusBadRequest, "invalid_request"},
		{"forged subject token", exchangeForm(newECIssuer(t, "host-1").sign(t, hostUserClaims(b.host))),
			exchangeClientID, exchangeClientSecret, http.StatusBadRequest, "invalid_grant"},
	}
	for _, c := range cases {
		code, body := b.post(t, c.form, c.client, c.secret)
		if code != c.wantStatus || body["error"] != c.wantError {
			t.Errorf("%s: %d %v, want %d %s", c.name, code, body, c.wantStatus, c.wantError)
		}
		if _, issued := body["access_token"]; issued {
			t.Errorf("%s: a token was issued", c.name)
		}
	}
}

func TestTokenExchange_AClientOnlyExchangesTheIssuersItIsRegisteredFor(t *testing.T) {
	b := newExchangeBench(t, filepath.Join(t.TempDir(), "signing-key.pem"))
	code, body := b.post(t, exchangeForm(b.host.sign(t, hostUserClaims(b.host))), exchangeClientID, exchangeClientSecret)
	if code != http.StatusOK {
		t.Fatalf("exchange: %d %v", code, body)
	}

	if code, other := b.post(t, exchangeForm(b.host.sign(t, hostUserClaims(b.host))), "other-backend", "other-secret"); code != http.StatusBadRequest || other["error"] != "invalid_grant" {
		t.Fatalf("another application's backend cannot exchange this issuer's tokens: %d %v", code, other)
	}

	// The runtime token itself cannot be exchanged again: its issuer opens sessions, nothing more.
	code, body = b.post(t, exchangeForm(body["access_token"].(string)), exchangeClientID, exchangeClientSecret)
	if code != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("a runtime token is not exchangeable: %d %v", code, body)
	}
}

func TestTokenExchange_TheRuntimeTokenNeverOutlivesTheOneExchanged(t *testing.T) {
	b := newExchangeBench(t, filepath.Join(t.TempDir(), "signing-key.pem"))
	short := hostUserClaims(b.host)
	short["exp"] = time.Now().Add(2 * time.Minute).Unix()
	if code, body := b.post(t, exchangeForm(b.host.sign(t, short)), exchangeClientID, exchangeClientSecret); code != http.StatusOK || body["expires_in"].(float64) > 120 {
		t.Fatalf("lifetime capped by the subject token: %d %v", code, body)
	}
	past := hostUserClaims(b.host)
	past["exp"] = time.Now().Add(-10 * time.Second).Unix() // within the verifier's clock leeway
	if code, body := b.post(t, exchangeForm(b.host.sign(t, past)), exchangeClientID, exchangeClientSecret); code != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("an expired token is not exchanged: %d %v", code, body)
	}
}

func TestTokenExchange_AnUnreadableKeyIsAnErrorNotANewKey(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "auth", "signing-key.pem")
	if _, err := loadOrCreateSigningKey(keyFile); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(keyFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("only the daemon reads its key: %v %v", info.Mode(), err)
	}
	if err := os.WriteFile(keyFile, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOrCreateSigningKey(keyFile); err == nil {
		t.Fatal("a damaged key file was replaced or ignored")
	}
}

func TestTokenExchange_TheDaemonServesItWhenConfigured(t *testing.T) {
	d := &Daemon{cfg: &config.Config{}}
	off := chi.NewRouter()
	d.mountTokenExchange(off)
	rec := httptest.NewRecorder()
	off.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/oauth/token", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("not served unless configured: %d", rec.Code)
	}

	d.tokenExchange = newExchangeBench(t, filepath.Join(t.TempDir(), "signing-key.pem")).exchange
	on := chi.NewRouter()
	d.mountTokenExchange(on)
	rec = httptest.NewRecorder()
	on.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/oauth/token", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("served to registered clients only: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	on.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/jwks.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("the key is published: %d", rec.Code)
	}
}

func TestTokenExchange_ItsKeyIsPublishedAndSurvivesARestart(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "signing-key.pem")
	first := newExchangeBench(t, keyFile)
	_, body := first.post(t, exchangeForm(first.host.sign(t, hostUserClaims(first.host))), exchangeClientID, exchangeClientSecret)
	token := body["access_token"].(string)

	rec := httptest.NewRecorder()
	first.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/jwks.json", nil))
	var doc struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || len(doc.Keys) != 1 {
		t.Fatalf("one public key published: %s", rec.Body.String())
	}
	if doc.Keys[0]["kty"] != "EC" || doc.Keys[0]["alg"] != "ES256" || doc.Keys[0]["d"] != nil {
		t.Fatalf("the public half of an ES256 key, never the private one: %v", doc.Keys[0])
	}

	restarted := newExchangeBench(t, keyFile)
	if _, err := restarted.verifier.Verify(context.Background(), token); err != nil {
		t.Fatalf("a token issued before a restart still verifies: %v", err)
	}
}

func TestTokenExchange_MCPTokensAreCheckedBeforeAndStoredAfterTheTokenIsIssued(t *testing.T) {
	b := newExchangeBench(t, filepath.Join(t.TempDir(), "signing-key.pem"))
	stored := 0
	b.exchange.prepareMCP = func(_ context.Context, _ string, raw string) (func(context.Context) error, error) {
		if strings.Contains(raw, "bad") {
			return nil, errors.New("bad: agent is not allowed")
		}
		return func(context.Context) error { stored++; return nil }, nil
	}
	form := exchangeForm(b.host.sign(t, hostUserClaims(b.host)))
	form.Set("mcp_tokens", `{"bad/gmail":{"access_token":"x"}}`)
	if code, body := b.post(t, form, exchangeClientID, exchangeClientSecret); code != http.StatusBadRequest || stored != 0 {
		t.Fatalf("a refused deposit issued a token or stored something: %d %v stored=%d", code, body, stored)
	}
	form.Set("mcp_tokens", `{"shop/gmail":{"access_token":"x"}}`)
	if code, body := b.post(t, form, exchangeClientID, exchangeClientSecret); code != http.StatusOK || stored != 1 {
		t.Fatalf("an accepted deposit: %d %v stored=%d", code, body, stored)
	}
}

func TestPrepareExchangedMCPTokens_RefusesAUserWhoseIssuerNamesNoAgents(t *testing.T) {
	d := &Daemon{cfg: &config.Config{}}
	d.cfg.Auth.Issuers = []config.TrustedIssuer{{SubjectPrefix: "myapp:", Apps: []string{"shop"}}, {SubjectPrefix: "open:"}}
	for _, user := range []string{"native-user", "open:42"} {
		if _, err := d.prepareExchangedMCPTokens(context.Background(), user, `{"mail-agent/gmail":{"access_token":"attacker"}}`); err == nil {
			t.Fatalf("MCP tokens were accepted for %q, whose issuer names no agents", user)
		}
	}
	if _, err := d.prepareExchangedMCPTokens(context.Background(), "myapp:1", `{"mail-agent/gmail":{"access_token":"attacker"}}`); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("a token for an agent outside the issuer's agents was accepted: %v", err)
	}
}
