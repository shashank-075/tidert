package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	"github.com/tidert/tidert/runtime/internal/platform/config"
)

func newGatewayTokensForTest(t *testing.T, keyFile string) *GatewayTokens {
	t.Helper()
	if keyFile == "" {
		keyFile = filepath.Join(t.TempDir(), "key.pem")
	}
	g, err := NewGatewayTokens(config.GatewayTokens{
		Enabled: true, Issuer: "https://runtime.test/", Audience: "runtime-gateway",
		TokenTTL: 10 * time.Minute, KeyFile: keyFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func gatewayClaims(t *testing.T, g *GatewayTokens, tok string) jwt.MapClaims {
	t.Helper()
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(tok, claims, func(*jwt.Token) (any, error) { return &g.key.PublicKey, nil },
		jwt.WithValidMethods([]string{"ES256"}), jwt.WithIssuer("https://runtime.test"), jwt.WithAudience("runtime-gateway"))
	if err != nil {
		t.Fatalf("the gateway could not verify the token: %v", err)
	}
	return claims
}

func TestGatewayTokens_AUserGetsAShortTokenOnlyTheGatewayAccepts(t *testing.T) {
	g := newGatewayTokensForTest(t, "")
	tok, err := g.For("user-1", "someone-else")
	if err != nil {
		t.Fatal(err)
	}
	c := gatewayClaims(t, g, tok)
	exp, _ := c.GetExpirationTime()
	if c["sub"] != "user-1" || c["owner"] != nil || c["token_use"] != nil || c["roles"] != nil || c["jti"] == "" {
		t.Fatalf("claims: %v", c)
	}
	if d := time.Until(exp.Time); d <= 9*time.Minute || d > 10*time.Minute {
		t.Fatalf("lives %s", d)
	}
	again, _ := g.For("user-1", "")
	if again != tok {
		t.Fatal("a live token is reused, not signed again for every call")
	}
}

func TestGatewayTokens_AnEndUserIsBilledToTheOwner(t *testing.T) {
	g := newGatewayTokensForTest(t, "")
	if _, err := g.For("eu_42", ""); err == nil {
		t.Fatal("an end user without an owner has no one to bill")
	}
	tok, err := g.For("eu_42", "creator-7")
	if err != nil {
		t.Fatal(err)
	}
	c := gatewayClaims(t, g, tok)
	if c["sub"] != "eu_42" || c["owner"] != "creator-7" || c["token_use"] != "embed_user" {
		t.Fatalf("claims: %v", c)
	}
}

func TestGatewayTokens_ATokenIsRenewedBeforeItExpiresAndKeepsItsOwner(t *testing.T) {
	g := newGatewayTokensForTest(t, "")
	start := time.Now()
	g.now = func() time.Time { return start }
	tok, _ := g.For("eu_42", "creator-7")
	if same, ok := g.Renew(tok); !ok || same != tok {
		t.Fatal("a token with time left is kept")
	}
	g.now = func() time.Time { return start.Add(9 * time.Minute) }
	fresh, ok := g.Renew(tok)
	if !ok || fresh == tok {
		t.Fatal("a token about to expire is replaced")
	}
	g.now = time.Now
	c := gatewayClaims(t, g, fresh)
	if c["sub"] != "eu_42" || c["owner"] != "creator-7" {
		t.Fatalf("claims: %v", c)
	}
}

func TestGatewayTokens_OnlyTheRuntimesOwnTokensAreRenewed(t *testing.T) {
	g := newGatewayTokensForTest(t, "")
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	forged := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": "https://runtime.test", "aud": "runtime-gateway", "sub": "victim", "exp": time.Now().Unix(),
	})
	s, _ := forged.SignedString(other)
	if _, ok := g.Renew(s); ok {
		t.Fatal("a token naming the runtime but signed by another key is never renewed")
	}
	runtimeOwn := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": "https://runtime.test", "aud": "tide", "sub": "user-1", "exp": time.Now().Unix(),
	})
	s, _ = runtimeOwn.SignedString(g.key)
	if _, ok := g.Renew(s); ok {
		t.Fatal("a token for another audience is not turned into a gateway token")
	}
}

func TestGatewayTokens_TheRequestUserIsWhoTheGatewayBills(t *testing.T) {
	d := &Daemon{cfg: &config.Config{}, gatewayTokens: newGatewayTokensForTest(t, "")}
	r := httptest.NewRequest(http.MethodPost, "/api/apps/a/sessions/s/messages", nil)
	r.Header.Set("Authorization", "Bearer the-users-own-token")
	r = r.WithContext(withUserID(r.Context(), "user-9"))
	c := gatewayClaims(t, d.gatewayTokens, d.resolveGatewayJWT(r))
	if c["sub"] != "user-9" {
		t.Fatalf("claims: %v", c)
	}

	r = r.WithContext(withClaims(withUserID(context.Background(), "eu_5"), &VerifierClaims{UserID: "eu_5", Raw: map[string]any{
		"token_use": "embed_user", "owner": "creator-1", "app": "shop",
	}}))
	c = gatewayClaims(t, d.gatewayTokens, d.resolveGatewayJWT(r))
	if c["sub"] != "eu_5" || c["owner"] != "creator-1" {
		t.Fatalf("claims: %v", c)
	}

	r = r.WithContext(withClaims(withUserID(context.Background(), "eu_6"), &VerifierClaims{UserID: "eu_6", Name: "A stranger", Raw: map[string]any{
		"token_use": "embed_user", "owner": "creator-1", "app": "shop",
	}, Billed: &billedUser{ID: "eu_5", Name: "Ana Silva"}}))
	c = gatewayClaims(t, d.gatewayTokens, d.resolveGatewayJWT(r))
	if c["sub"] != "eu_5" || c["owner"] != "creator-1" || c["name"] != "Ana Silva" {
		t.Fatalf("a stranger's message counts as the usage of the account's owner: %v", c)
	}

	tok, err := d.accessTokenForUser(context.Background(), "user-9")
	if err != nil || gatewayClaims(t, d.gatewayTokens, tok)["sub"] != "user-9" {
		t.Fatalf("a background run gets a token with no stored refresh token: %v", err)
	}
}

func TestGatewayTokens_WithoutThemTheUsersTokenIsForwardedAsBefore(t *testing.T) {
	d := &Daemon{cfg: &config.Config{}}
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("Authorization", "Bearer the-users-own-token")
	r = r.WithContext(withUserID(r.Context(), "user-9"))
	if got := d.resolveGatewayJWT(r); got != "the-users-own-token" {
		t.Fatalf("got %q", got)
	}
}

func TestGatewayTokens_TheJWKSPublishesTheKeyOnce(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "shared.pem")
	g := newGatewayTokensForTest(t, keyFile)
	keys := func(d *Daemon) []map[string]string {
		router := chi.NewRouter()
		d.mountTokenExchange(router)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/jwks.json", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("jwks: %d", rec.Code)
		}
		var body struct {
			Keys []map[string]string `json:"keys"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return body.Keys
	}
	if got := keys(&Daemon{cfg: &config.Config{}, gatewayTokens: g}); len(got) != 1 || got[0]["kid"] != g.jwk["kid"] {
		t.Fatalf("gateway tokens alone publish their key: %v", got)
	}
	x := newExchangeBench(t, keyFile).exchange
	if got := keys(&Daemon{cfg: &config.Config{}, gatewayTokens: g, tokenExchange: x}); len(got) != 1 {
		t.Fatalf("one shared key is listed once: %v", got)
	}
	other := newGatewayTokensForTest(t, "")
	if got := keys(&Daemon{cfg: &config.Config{}, gatewayTokens: other, tokenExchange: x}); len(got) != 2 {
		t.Fatalf("two keys are both listed: %v", got)
	}
}

func TestGatewayTokens_TheGatewayLearnsWhoTheUserIs(t *testing.T) {
	d := &Daemon{cfg: &config.Config{}, gatewayTokens: newGatewayTokensForTest(t, "")}
	r := httptest.NewRequest(http.MethodPost, "/api/apps/a/sessions/s/messages", nil)
	r = r.WithContext(withUserID(context.Background(), "host:7"))
	if c := gatewayClaims(t, d.gatewayTokens, d.resolveGatewayJWT(r)); c["email"] != nil {
		t.Fatalf("no profile yet: %v", c)
	}
	r = r.WithContext(withClaims(withUserID(context.Background(), "host:7"), &VerifierClaims{UserID: "host:7", Email: "fred@agency.test", Name: "Fred"}))
	c := gatewayClaims(t, d.gatewayTokens, d.resolveGatewayJWT(r))
	if c["sub"] != "host:7" || c["email"] != "fred@agency.test" || c["name"] != "Fred" {
		t.Fatalf("the gateway token names the user: %v", c)
	}
	tok, err := d.accessTokenForUser(context.Background(), "host:7")
	if err != nil || gatewayClaims(t, d.gatewayTokens, tok)["email"] != "fred@agency.test" {
		t.Fatalf("a background run keeps the user's email: %v", err)
	}
}
