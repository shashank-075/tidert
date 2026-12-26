package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/tidert/tidert/runtime/internal/platform/config"
)

// JWTVerifier checks bearer tokens against the issuers the daemon trusts:
// its own (the users of the daemon) and, optionally, host applications'
// identity providers, whose users act under their own namespace.
type JWTVerifier struct {
	issuers map[string]TrustedIssuer
	leeway  time.Duration
	proven  provenTokens
}

// provenTokens remembers tokens whose signature was checked, for a minute: one
// request verifies its token several times. Only the signature is remembered;
// expiry, revocation and what the token is for are checked every time.
type provenTokens struct {
	mu     sync.Mutex
	tokens map[[32]byte]provenToken
}

type provenToken struct {
	claims jwt.MapClaims
	issuer string
	until  time.Time
}

const (
	provenFor = time.Minute
	maxProven = 10_000
)

func (p *provenTokens) get(key [32]byte, now time.Time) (jwt.MapClaims, string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.tokens[key]
	if !ok || now.After(t.until) {
		return nil, "", false
	}
	return maps.Clone(t.claims), t.issuer, true
}

func (p *provenTokens) put(key [32]byte, claims jwt.MapClaims, issuer string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tokens == nil || len(p.tokens) >= maxProven {
		p.tokens = make(map[[32]byte]provenToken, 64)
	}
	p.tokens[key] = provenToken{maps.Clone(claims), issuer, now.Add(provenFor)}
}

// TrustedIssuer is one identity provider and the rules its tokens follow.
type TrustedIssuer struct {
	// ID names the issuer in config (auth.issuers[].id) and logs.
	ID          string
	Issuer      string
	Audience    string
	UserIDClaim string
	// SubjectPrefix is prepended to the user id and the tenant ("myapp:").
	// Empty only for the daemon's own issuer.
	SubjectPrefix string
	// TenantClaim is the dotted path of the organization claim.
	TenantClaim string
	// RequireTenant refuses a token without the tenant claim.
	RequireTenant bool
	// RequireExpiry refuses a token without exp.
	RequireExpiry bool
	// ForwardToken lets the daemon present the user's token to its own model
	// gateway. Only for the daemon's own issuer: a host application's token is
	// for the daemon alone.
	ForwardToken bool
	// TrustClaims lets the TideRT claims count (roles, permissions, plan,
	// scopes, delegation); without it only identityClaims are kept.
	TrustClaims bool
	// AllowedFor lists IssuerUseSession and IssuerUseTokenExchange; empty
	// means session only.
	AllowedFor []string
	JWKS       *JWKS
}

// Uses of a trusted issuer's tokens.
const (
	IssuerUseSession       = config.IssuerUseSession
	IssuerUseTokenExchange = config.IssuerUseTokenExchange
)

func (is TrustedIssuer) allows(use string) bool {
	if len(is.AllowedFor) == 0 {
		return use == IssuerUseSession
	}
	return slices.Contains(is.AllowedFor, use)
}

type VerifierClaims struct {
	UserID      string
	Email       string
	Name        string
	Roles       []string
	Permissions []string
	// Issuer is the iss of the token; Tenant the namespaced organization of
	// the user, when the issuer declares one.
	Issuer string
	// IssuerID is the configured name of that issuer.
	IssuerID string
	Tenant   string
	// ForwardToken says the token may be presented to the daemon's gateway.
	ForwardToken bool
	IssuedAt     time.Time
	ExpiresAt    time.Time
	Raw          map[string]any
	// Billed is whose usage the calls count as, when it is not the user's. The runtime sets it, never a token.
	Billed *billedUser
}

type billedUser struct {
	ID, Email, Name string
}

var (
	ErrJWTNoToken          = errors.New("jwt: no token")
	ErrJWTUnsupportedAlg   = errors.New("jwt: unsupported alg (RS256 or ES256 required)")
	ErrJWTMissingKid       = errors.New("jwt: token missing kid")
	ErrJWTInvalidSignature = errors.New("jwt: invalid signature")
	ErrJWTExpired          = errors.New("jwt: token expired")
	ErrJWTNotYet           = errors.New("jwt: token not yet valid")
	ErrJWTWrongIssuer      = errors.New("jwt: issuer mismatch")
	ErrJWTWrongAudience    = errors.New("jwt: audience mismatch")
	ErrJWTMissingUserID    = errors.New("jwt: user_id claim missing")
	ErrJWTBadSubject       = errors.New("jwt: user or tenant is not a plain name")
	ErrJWTMissingTenant    = errors.New("jwt: tenant claim missing")
	ErrJWTNotASession      = errors.New("jwt: this token does not open a session")
	ErrJWTNoExpiry         = errors.New("jwt: token has no expiry")
	ErrJWTRevoked          = errors.New("jwt: token revoked")
)

var sessionTokenTypes = map[string]bool{"": true, "access": true, "device-pair": true}

// NewJWTVerifier trusts the daemon's own issuer only.
func NewJWTVerifier(jwks *JWKS, issuer, audience, userIDClaim string, leeway time.Duration) *JWTVerifier {
	return NewMultiIssuerVerifier(leeway, TrustedIssuer{
		Issuer: issuer, Audience: audience, UserIDClaim: userIDClaim, TrustClaims: true, ForwardToken: true, JWKS: jwks,
	})
}

// NewMultiIssuerVerifier trusts each of the given issuers, told apart by the
// tokens' iss claim.
func NewMultiIssuerVerifier(leeway time.Duration, issuers ...TrustedIssuer) *JWTVerifier {
	if leeway <= 0 {
		leeway = 60 * time.Second
	}
	v := &JWTVerifier{issuers: make(map[string]TrustedIssuer, len(issuers)), leeway: leeway}
	for _, is := range issuers {
		if is.UserIDClaim == "" {
			is.UserIDClaim = "sub"
		}
		v.issuers[is.Issuer] = is
	}
	return v
}

// Verify accepts a token that opens a session on the daemon.
func (v *JWTVerifier) Verify(ctx context.Context, token string) (*VerifierClaims, error) {
	return v.VerifyFor(ctx, token, IssuerUseSession)
}

// VerifyFor accepts a token from an issuer trusted for this use.
func (v *JWTVerifier) VerifyFor(ctx context.Context, token, use string) (*VerifierClaims, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, ErrJWTNoToken
	}
	digest := sha256.Sum256([]byte(token))
	cached, cachedIssuer, proven := v.proven.get(digest, time.Now())
	var is TrustedIssuer
	if trusted, ok := v.issuers[cachedIssuer]; proven && ok {
		is = trusted
	} else {
		proven = false
		var err error
		if is, err = v.issuerOf(token); err != nil {
			return nil, err
		}
	}

	opts := []jwt.ParserOption{
		jwt.WithValidMethods([]string{"RS256", "ES256"}),
		jwt.WithLeeway(v.leeway),
		jwt.WithIssuer(is.Issuer),
	}
	if is.Audience != "" {
		opts = append(opts, jwt.WithAudience(is.Audience))
	}
	if is.RequireExpiry {
		opts = append(opts, jwt.WithExpirationRequired())
	}
	if proven {
		if err := jwt.NewValidator(opts...).Validate(cached); err != nil {
			return nil, translateJWTError(err)
		}
		return v.accept(is, cached, use)
	}
	parsed, err := jwt.NewParser(opts...).ParseWithClaims(token, jwt.MapClaims{}, func(t *jwt.Token) (interface{}, error) {
		kid, _ := t.Header["kid"].(string)
		key, err := is.JWKS.GetKey(kid)
		if err != nil {
			return nil, err
		}
		// The key decides the algorithm: an RSA key verifies RS256 only, an EC key ES256 only.
		switch key.(type) {
		case *rsa.PublicKey:
			if _, ok := t.Method.(*jwt.SigningMethodRSA); ok {
				return key, nil
			}
		case *ecdsa.PublicKey:
			if _, ok := t.Method.(*jwt.SigningMethodECDSA); ok {
				return key, nil
			}
		}
		return nil, ErrJWTUnsupportedAlg
	})
	if err != nil {
		return nil, translateJWTError(err)
	}
	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok || !parsed.Valid {
		return nil, ErrJWTInvalidSignature
	}
	v.proven.put(digest, claims, is.Issuer, time.Now())
	return v.accept(is, claims, use)
}

// accept applies the issuer's rules to the claims of a genuine token.
func (v *JWTVerifier) accept(is TrustedIssuer, claims jwt.MapClaims, use string) (*VerifierClaims, error) {
	if !is.allows(use) {
		return nil, ErrJWTNotASession
	}

	uid, _ := claims[is.UserIDClaim].(string)
	if uid == "" {
		return nil, ErrJWTMissingUserID
	}
	if is.SubjectPrefix != "" && !plainSubject(uid) {
		return nil, ErrJWTBadSubject
	}
	uid = is.SubjectPrefix + uid
	if typ, _ := claims["type"].(string); !sessionTokenTypes[typ] {
		return nil, ErrJWTNotASession
	}
	if jti, _ := claims["jti"].(string); revokedTokens.revoked(jti) {
		return nil, ErrJWTRevoked
	}
	if iat, err := claims.GetIssuedAt(); err == nil && iat != nil && revokedTokens.cutBefore(uid, iat.Unix()) {
		return nil, ErrJWTRevoked
	}
	if exp, _ := claims.GetExpirationTime(); exp == nil {
		if os.Getenv("TIDE_AUTH_REQUIRE_EXP") == "true" {
			return nil, ErrJWTNoExpiry
		}
		noteEndlessToken(uid, claims)
	}

	raw := map[string]any(claims)
	if !is.TrustClaims {
		raw = identityOnly(claims, uid)
	}
	out := &VerifierClaims{
		UserID:   uid,
		Issuer:   is.Issuer,
		IssuerID: is.ID,
		Raw:      raw,

		ForwardToken: is.ForwardToken,
	}
	if is.TenantClaim != "" {
		if tenant, _ := claimAt(claims, is.TenantClaim).(string); tenant != "" {
			if is.SubjectPrefix != "" && !plainSubject(tenant) {
				return nil, ErrJWTBadSubject
			}
			out.Tenant = is.SubjectPrefix + tenant
		}
	}
	if is.RequireTenant && out.Tenant == "" {
		return nil, ErrJWTMissingTenant
	}
	if s, ok := claims["email"].(string); ok {
		out.Email = s
	}
	if s, ok := claims["name"].(string); ok {
		out.Name = s
	}
	if is.TrustClaims {
		out.Roles = stringList(claims["roles"])
		out.Permissions = stringList(claims["perms"])
		if out.Permissions == nil {
			out.Permissions = stringList(claims["permissions"])
		}
	}
	if iat, err := claims.GetIssuedAt(); err == nil && iat != nil {
		out.IssuedAt = iat.Time
	}
	if exp, err := claims.GetExpirationTime(); err == nil && exp != nil {
		out.ExpiresAt = exp.Time
	}
	return out, nil
}

// issuerOf picks the trusted issuer named by the token's iss claim. The
// claim is read before the signature is checked only to choose the keys;
// the parse that follows verifies the signature against them and the claim
// against the issuer.
func (v *JWTVerifier) issuerOf(token string) (TrustedIssuer, error) {
	unverified, _, err := jwt.NewParser().ParseUnverified(token, jwt.MapClaims{})
	if err != nil {
		return TrustedIssuer{}, translateJWTError(err)
	}
	iss, _ := unverified.Claims.GetIssuer()
	is, ok := v.issuers[iss]
	if !ok {
		return TrustedIssuer{}, ErrJWTWrongIssuer
	}
	return is, nil
}

var subjectPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@|+=-]{0,127}$`)

// plainSubject says whether a host application's user or tenant id can be used
// in paths and composed keys: no separator, no "..".
func plainSubject(s string) bool {
	return subjectPattern.MatchString(s) && !strings.Contains(s, "..")
}

// identityClaims are the standard claims kept from an issuer whose other
// claims do not count on the daemon.
var identityClaims = []string{"iss", "aud", "exp", "iat", "nbf", "jti", "azp", "email", "name"}

// identityOnly keeps the identity claims of a token, with sub replaced by the
// namespaced user id: the issuer's other claims (roles, plan, scopes,
// delegation, visitor tokens) never reach a decision on the daemon.
func identityOnly(claims jwt.MapClaims, uid string) map[string]any {
	out := make(map[string]any, len(identityClaims)+1)
	for _, k := range identityClaims {
		if v, ok := claims[k]; ok {
			out[k] = v
		}
	}
	out["sub"] = uid
	return out
}

// claimAt reads a dotted path ("app_metadata.org_id") in the claims.
func claimAt(claims jwt.MapClaims, path string) any {
	var cur any = map[string]any(claims)
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[part]
	}
	return cur
}

func translateJWTError(err error) error {
	switch {
	case errors.Is(err, jwt.ErrTokenExpired):
		return ErrJWTExpired
	case errors.Is(err, jwt.ErrTokenNotValidYet):
		return ErrJWTNotYet
	case errors.Is(err, jwt.ErrTokenSignatureInvalid):
		return ErrJWTInvalidSignature
	case errors.Is(err, jwt.ErrTokenInvalidIssuer):
		return ErrJWTWrongIssuer
	case errors.Is(err, jwt.ErrTokenInvalidAudience):
		return ErrJWTWrongAudience
	case errors.Is(err, jwt.ErrTokenSignatureInvalid):
		return ErrJWTInvalidSignature
	}
	return fmt.Errorf("jwt: %w", err)
}

func stringList(v any) []string {
	if v == nil {
		return nil
	}
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		return []string{t}
	}
	return nil
}

var endlessTokensSeen sync.Map

func noteEndlessToken(uid string, claims jwt.MapClaims) {
	jti, _ := claims["jti"].(string)
	typ, _ := claims["type"].(string)
	key := jti
	if key == "" {
		key = uid + "|" + typ
	}
	if _, seen := endlessTokensSeen.LoadOrStore(key, struct{}{}); seen {
		return
	}
	issued := ""
	if iat, err := claims.GetIssuedAt(); err == nil && iat != nil {
		issued = iat.UTC().Format(time.RFC3339)
	}
	slog.Warn("token without expiry accepted", "user", uid, "type", typ, "issued", issued)
}
