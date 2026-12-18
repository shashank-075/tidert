package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/tidert/tidert/runtime/internal/platform/config"
)

// RFC 8693 names.
const (
	grantTokenExchange = "urn:ietf:params:oauth:grant-type:token-exchange"
	tokenTypeJWT       = "urn:ietf:params:oauth:token-type:jwt"
	tokenTypeAccess    = "urn:ietf:params:oauth:token-type:access_token"
)

const (
	exchangeIssuerID    = "token-exchange"
	exchangeTenantClaim = "tenant"
	maxExchangeBody     = 64 << 10
)

// TokenExchange trades a host application's user token for a short-lived token
// of the daemon (RFC 8693). The host's backend asks for it, authenticated as an
// OAuth client; the token names the user, their tenant and that client, and is
// good for this daemon only.
type TokenExchange struct {
	issuer     string
	audience   string
	ttl        time.Duration
	key        *ecdsa.PrivateKey
	jwk        map[string]string
	clients    map[string]exchangeClient
	verifier   *JWTVerifier
	prepareMCP func(ctx context.Context, userID, rawMCPTokens string) (func(context.Context) error, error)
}

type exchangeClient struct {
	secretHash []byte
	issuers    []string
}

func NewTokenExchange(cfg config.TokenExchange) (*TokenExchange, error) {
	key, err := loadOrCreateSigningKey(cfg.KeyFile)
	if err != nil {
		return nil, err
	}
	jwk, err := publicJWK(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	clients := make(map[string]exchangeClient, len(cfg.Clients))
	for _, c := range cfg.Clients {
		hash, err := hex.DecodeString(c.SecretSHA256)
		if err != nil || len(hash) != sha256.Size {
			return nil, fmt.Errorf("token exchange: client %s: secret_sha256 is not a SHA-256", c.ID)
		}
		clients[c.ID] = exchangeClient{secretHash: hash, issuers: c.Issuers}
	}
	return &TokenExchange{
		issuer: cfg.Issuer, audience: cfg.Audience, ttl: cfg.TokenTTL,
		key: key, jwk: jwk, clients: clients,
	}, nil
}

// TrustedIssuer makes the daemon accept the tokens it signs here. Their subject
// and tenant are already namespaced.
func (x *TokenExchange) TrustedIssuer() TrustedIssuer {
	return TrustedIssuer{
		ID: exchangeIssuerID, Issuer: x.issuer, Audience: x.audience,
		TenantClaim: exchangeTenantClaim, RequireExpiry: true,
		AllowedFor: []string{IssuerUseSession},
		JWKS:       NewStaticJWKS(x.jwk["kid"], &x.key.PublicKey),
	}
}

// UseVerifier sets what checks the tokens to exchange.
func (x *TokenExchange) UseVerifier(v *JWTVerifier) { x.verifier = v }

// mountTokenExchange serves the token endpoint and the key that verifies its
// tokens, when configured. Public: the endpoint authenticates its own clients.
func (d *Daemon) mountTokenExchange(r chi.Router) {
	if d.tokenExchange != nil {
		d.tokenExchange.prepareMCP = d.prepareExchangedMCPTokens
		r.With(d.panicRecoverer).Post("/oauth/token", d.tokenExchange.ServeToken)
	}
	if d.tokenExchange != nil || d.gatewayTokens != nil {
		r.With(d.panicRecoverer).Get("/.well-known/jwks.json", d.serveJWKS)
	}
}

func (d *Daemon) serveJWKS(w http.ResponseWriter, _ *http.Request) {
	var keys []map[string]string
	seen := map[string]bool{}
	for _, jwk := range []map[string]string{d.tokenExchange.publicKey(), d.gatewayTokens.publicKey()} {
		if jwk != nil && !seen[jwk["kid"]] {
			seen[jwk["kid"]] = true
			keys = append(keys, jwk)
		}
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

func (x *TokenExchange) publicKey() map[string]string {
	if x == nil {
		return nil
	}
	return x.jwk
}

// ServeToken is the OAuth token endpoint.
func (x *TokenExchange) ServeToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, maxExchangeBody)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "the body is not a form")
		return
	}
	form := r.PostForm
	clientID, client, ok := x.authenticate(r, form)
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="token"`)
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "unknown client or wrong secret")
		return
	}
	if form.Get("grant_type") != grantTokenExchange {
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "only "+grantTokenExchange)
		return
	}
	if audience := form.Get("audience"); audience != "" && audience != x.audience {
		writeOAuthError(w, http.StatusBadRequest, "invalid_target", "only "+x.audience)
		return
	}
	subjectType := form.Get("subject_token_type")
	if form.Get("subject_token") == "" || (subjectType != tokenTypeJWT && subjectType != tokenTypeAccess) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "subject_token and a JWT subject_token_type are required")
		return
	}
	if form.Has("actor_token") {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "actor_token is not supported")
		return
	}
	if form.Has("scope") {
		writeOAuthError(w, http.StatusBadRequest, "invalid_scope", "scopes are not supported")
		return
	}
	subject, err := x.subject(r.Context(), client, form.Get("subject_token"))
	if err != nil {
		slog.Info("token exchange refused", "client", clientID, "err", err.Error())
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "the subject token is not accepted")
		return
	}
	var storeMCP func(context.Context) error
	if rawMCP := form.Get("mcp_tokens"); rawMCP != "" {
		if x.prepareMCP == nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", "mcp_tokens are not accepted on this runtime")
			return
		}
		store, err := x.prepareMCP(r.Context(), subject.UserID, rawMCP)
		if err != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		storeMCP = store
	}
	token, lifetime, err := x.issue(clientID, subject, time.Now())
	if err != nil {
		slog.Error("token exchange", "client", clientID, "err", err.Error())
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "the token could not be issued")
		return
	}
	if storeMCP != nil {
		if err := storeMCP(r.Context()); err != nil {
			slog.Error("token exchange: MCP tokens", "client", clientID, "err", err.Error())
			writeOAuthError(w, http.StatusInternalServerError, "server_error", "the MCP tokens could not be stored")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":      token,
		"issued_token_type": tokenTypeJWT,
		"token_type":        "Bearer",
		"expires_in":        int(lifetime.Seconds()),
	})
}

// authenticate checks the client's id and secret, from HTTP Basic or the form.
// An unknown client costs the same comparison as a wrong secret.
func (x *TokenExchange) authenticate(r *http.Request, form url.Values) (string, exchangeClient, bool) {
	id, secret, basic := r.BasicAuth()
	if basic {
		// RFC 6749 2.3.1: both are form-encoded inside HTTP Basic.
		var errID, errSecret error
		id, errID = url.QueryUnescape(id)
		secret, errSecret = url.QueryUnescape(secret)
		if errID != nil || errSecret != nil {
			return "", exchangeClient{}, false
		}
	} else {
		id, secret = form.Get("client_id"), form.Get("client_secret")
	}
	client, known := x.clients[id]
	expected := client.secretHash
	if !known {
		expected = make([]byte, sha256.Size)
	}
	given := sha256.Sum256([]byte(secret))
	match := subtle.ConstantTimeCompare(given[:], expected) == 1
	return id, client, known && match
}

// subject verifies the user's token and that this client may exchange it.
func (x *TokenExchange) subject(ctx context.Context, client exchangeClient, token string) (*VerifierClaims, error) {
	claims, err := x.verifier.VerifyFor(ctx, token, IssuerUseTokenExchange)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(client.issuers, claims.IssuerID) {
		return nil, fmt.Errorf("client not registered for issuer %s", claims.IssuerID)
	}
	// The verifier tolerates clock skew; a token to exchange has time left.
	if time.Until(claims.ExpiresAt) < time.Second {
		return nil, ErrJWTExpired
	}
	return claims, nil
}

// issue signs a token for the user, which never outlives the one exchanged.
func (x *TokenExchange) issue(clientID string, subject *VerifierClaims, now time.Time) (string, time.Duration, error) {
	expires := now.Add(x.ttl)
	if subject.ExpiresAt.Before(expires) {
		expires = subject.ExpiresAt
	}
	claims := jwt.MapClaims{
		"iss": x.issuer, "sub": subject.UserID, "aud": x.audience, "azp": clientID,
		"iat": now.Unix(), "exp": expires.Unix(), "jti": uuid.NewString(),
	}
	for name, value := range map[string]string{
		exchangeTenantClaim: subject.Tenant, "email": subject.Email, "name": subject.Name,
	} {
		if value != "" {
			claims[name] = value
		}
	}
	token := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	token.Header["kid"] = x.jwk["kid"]
	signed, err := token.SignedString(x.key)
	return signed, expires.Sub(now), err
}

// writeOAuthError answers in the RFC 6749 error format.
func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": description})
}
