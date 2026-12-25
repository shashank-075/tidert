package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/rs/zerolog/log"
)

const (
	clockSkewLeeway = 5 * time.Second
	verifyCacheTTL  = 60 * time.Second
	verifyCacheMax  = 4096
)

type Issuer struct {
	Issuer   string `json:"issuer"`
	JWKSURL  string `json:"jwks_url"`
	Audience string `json:"audience,omitempty"`
	// RolesClaim is where the issuer puts a user's roles: a claim name, or
	// a dotted path such as realm_access.roles. "roles" when empty.
	RolesClaim string `json:"roles_claim,omitempty"`
	// AdminRoles are the roles that make a user an administrator of the
	// gateway. ["admin"] when empty.
	AdminRoles []string `json:"admin_roles,omitempty"`
}

type trustedIssuer struct {
	keys       jwt.Keyfunc
	audience   string
	rolesClaim string
	adminRoles []string
}

var signingMethods = []string{"RS256", "RS384", "RS512", "PS256", "PS384", "PS512", "ES256", "ES384", "ES512", "EdDSA"}

type Verifier struct {
	issuers map[string]trustedIssuer
	cache   *lru.Cache[string, cacheEntry]

	// adminKey is the SHA-256 of the operator's admin key, nil when none.
	adminKey []byte

	// apiKey is the optional personal-API-key verifier. nil means the
	// feature is disabled — tokens that look like "sk-tide-*" fall
	// through to the JWT path and get rejected as malformed JWTs (=401).
	// When set, Verify dispatches on the prefix BEFORE doing any JWT
	// work. Strict additive: never touches the JWT code path.
	apiKey *APIKeyVerifier

	local *LocalSignIn
}

func (v *Verifier) SetLocalSignIn(l *LocalSignIn) {
	v.local = l
}

// SetAPIKey enables personal-API-key auth. Pass nil to disable.
// Safe to call before serving traffic — never racing with Verify.
func (v *Verifier) SetAPIKey(ak *APIKeyVerifier) {
	v.apiKey = ak
}

// APIKey returns the wired APIKeyVerifier (or nil if the feature is
// disabled). Used by handlers that need to push state into the verifier
// — typically the DELETE /v1/api-keys/{id} route, which calls
// Invalidate(keyID) to flush the cached principal the instant a key is
// revoked.
func (v *Verifier) APIKey() *APIKeyVerifier {
	if v == nil {
		return nil
	}
	return v.apiKey
}

type cacheEntry struct {
	principal *Principal
	expiresAt time.Time
	jti       string
	sub       string
	iat       int64
}

func NewVerifier(ctx context.Context, jwksURL, issuer string, acceptIssuers []string) (*Verifier, error) {
	if jwksURL == "" {
		return nil, errors.New("auth: jwksURL is required")
	}
	return NewConfiguredVerifier(ctx, jwksURL, issuer, acceptIssuers, nil)
}

func ParseIssuers(raw string) ([]Issuer, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var list []Issuer
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, fmt.Errorf("auth: issuers is not a JSON list of {issuer, jwks_url, audience}: %w", err)
	}
	return list, nil
}

func NewConfiguredVerifier(ctx context.Context, jwksURL, issuer string, acceptIssuers []string, extra []Issuer) (*Verifier, error) {
	if jwksURL == "" && len(extra) == 0 {
		return nil, nil
	}
	var list []Issuer
	if jwksURL != "" {
		if issuer == "" {
			return nil, errors.New("auth: issuer is required")
		}
		legacyAdmins := []string{"admin"}
		if os.Getenv("GATEWAY_DEVELOPER_IS_ADMIN") == "true" {
			legacyAdmins = append(legacyAdmins, "developer")
		}
		list = append(list, Issuer{Issuer: issuer, JWKSURL: jwksURL, AdminRoles: legacyAdmins})
		for _, iss := range acceptIssuers {
			if iss != "" && iss != issuer {
				list = append(list, Issuer{Issuer: iss, JWKSURL: jwksURL, AdminRoles: legacyAdmins})
			}
		}
	}
	list = append(list, extra...)
	v, err := NewMultiIssuerVerifier(ctx, list)
	if err != nil {
		return nil, err
	}
	if jwksURL != "" {
		startRevocationFeed(ctx, revocationFeedURL(jwksURL))
	}
	return v, nil
}

func NewMultiIssuerVerifier(ctx context.Context, issuers []Issuer) (*Verifier, error) {
	if len(issuers) == 0 {
		return nil, errors.New("auth: at least one issuer is required")
	}
	byURL := map[string]keyfunc.Keyfunc{}
	trusted := make(map[string]trustedIssuer, len(issuers))
	for _, is := range issuers {
		if is.Issuer == "" || is.JWKSURL == "" {
			return nil, errors.New("auth: every issuer needs an issuer and a jwks_url")
		}
		if _, dup := trusted[is.Issuer]; dup {
			return nil, fmt.Errorf("auth: issuer %q is listed twice", is.Issuer)
		}
		kf, ok := byURL[is.JWKSURL]
		if !ok {
			var err error
			kf, err = keyfunc.NewDefaultCtx(ctx, []string{is.JWKSURL})
			if err != nil {
				return nil, fmt.Errorf("auth: jwks init failed for %s: %w", is.Issuer, err)
			}
			byURL[is.JWKSURL] = kf
		}
		rolesClaim := is.RolesClaim
		if rolesClaim == "" {
			rolesClaim = "roles"
		}
		adminRoles := is.AdminRoles
		if len(adminRoles) == 0 {
			adminRoles = []string{"admin"}
		}
		trusted[is.Issuer] = trustedIssuer{keys: kf.Keyfunc, audience: is.Audience, rolesClaim: rolesClaim, adminRoles: adminRoles}
	}
	cache, err := lru.New[string, cacheEntry](verifyCacheMax)
	if err != nil {
		return nil, fmt.Errorf("auth: lru cache init failed: %w", err)
	}
	return &Verifier{issuers: trusted, cache: cache}, nil
}

func (v *Verifier) Verify(token string) (*Principal, error) {
	// API key dispatch — strictly additive. When the feature flag is
	// off (apiKey == nil) this branch is skipped and the JWT path runs
	// exactly as before. Prefix check is ~5 ns, negligible on the hot
	// path.
	if v.isAdminKey(token) {
		return &Principal{UserID: "admin", Roles: []string{"admin"}, TokenType: "admin_key"}, nil
	}
	if v.local != nil && strings.HasPrefix(token, LocalSessionPrefix) {
		exp, ok := v.local.session(token)
		if !ok {
			return nil, errors.New("invalid_token: this local session has expired or does not exist")
		}
		return &Principal{UserID: "admin", Roles: []string{"admin"}, TokenType: "local_session", ExpiresAt: exp.Unix()}, nil
	}
	if v.apiKey != nil && strings.HasPrefix(token, APIKeyPrefix) {
		return v.apiKey.Verify(token)
	}

	if v.cache == nil {
		return nil, errors.New("invalid_token: no issuer configured")
	}
	h := tokenHash(token)
	if hit, ok := v.cache.Get(h); ok {
		if revokedTokens.revoked(hit.jti) || revokedTokens.cutBefore(hit.sub, hit.iat) {
			v.cache.Remove(h)
			return nil, errors.New("invalid_token: revoked")
		}
		if time.Now().Before(hit.expiresAt) {
			return hit.principal, nil
		}
		v.cache.Remove(h)
	}

	unverified, _, err := jwt.NewParser().ParseUnverified(token, jwt.MapClaims{})
	if err != nil {
		return nil, fmt.Errorf("invalid_token: %w", err)
	}
	claimedIss, _ := unverified.Claims.GetIssuer()
	trusted, known := v.issuers[claimedIss]
	if !known {
		return nil, fmt.Errorf("invalid_token: issuer_mismatch %q", claimedIss)
	}
	opts := []jwt.ParserOption{jwt.WithValidMethods(signingMethods), jwt.WithLeeway(clockSkewLeeway), jwt.WithIssuer(claimedIss)}
	if trusted.audience != "" {
		opts = append(opts, jwt.WithAudience(trusted.audience))
	}
	parsed, err := jwt.Parse(token, trusted.keys, opts...)
	if err != nil {
		return nil, fmt.Errorf("invalid_token: %w", err)
	}
	if !parsed.Valid {
		return nil, errors.New("invalid_token: parsed but not valid")
	}

	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok {
		return nil, errors.New("invalid_token: unexpected claim type")
	}

	if exp, _ := claims.GetExpirationTime(); exp == nil {
		if os.Getenv("GATEWAY_REQUIRE_TOKEN_EXP") == "true" {
			return nil, errors.New("invalid_token: no_expiry")
		}
		noteEndlessToken(claims)
	}

	jti, _ := claims["jti"].(string)
	if revokedTokens.revoked(jti) {
		return nil, errors.New("invalid_token: revoked")
	}

	tokenType, _ := claims["type"].(string)
	if tokenType == "" {
		tokenType = "access"
	}
	if tokenType != "access" {
		return nil, fmt.Errorf("invalid_token: refresh_token_not_allowed (type=%q)", tokenType)
	}

	sub, _ := claims["sub"].(string)
	if sub == "" {
		return nil, errors.New("invalid_token: empty_sub")
	}
	iat := claimAsInt64(claims["iat"])
	if revokedTokens.cutBefore(sub, iat) {
		return nil, errors.New("invalid_token: revoked")
	}

	if _, hasIat := claims["iat"]; !hasIat {
		return nil, errors.New("invalid_token: missing_claim: iat")
	}

	email, _ := claims["email"].(string)
	exp := claimAsInt64(claims["exp"])

	roles := adminMapped(extractRoles(claimAt(claims, trusted.rolesClaim)), trusted.adminRoles)

	p := &Principal{
		UserID:    sub,
		Email:     email,
		Roles:     roles,
		TokenType: tokenType,
		ExpiresAt: exp,
		JTI:       jti,
		RawClaims: claims,
	}
	if use, _ := claims["token_use"].(string); use == "embed_user" {
		owner, _ := claims["owner"].(string)
		if owner == "" || owner == sub || !strings.HasPrefix(sub, "eu_") || strings.HasPrefix(owner, "eu_") {
			return nil, errors.New("invalid_token: incomplete_embed_user")
		}
		p.EmbedUser, p.UserID, p.Email, p.Roles = sub, owner, "", extractRoles(claims["owner_roles"])
	}

	ttl := verifyCacheTTL
	if exp > 0 {
		until := time.Until(time.Unix(exp, 0))
		if until < ttl {
			ttl = until
		}
	}
	if ttl > 0 {
		v.cache.Add(h, cacheEntry{principal: p, expiresAt: time.Now().Add(ttl), jti: jti, sub: sub, iat: iat})
	}

	return p, nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:16])
}

func claimAsInt64(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	}
	return 0
}

func extractRoles(v any) []string {
	switch x := v.(type) {
	case []any:
		out := make([]string, 0, len(x))
		for _, r := range x {
			if s, ok := r.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return x
	}
	return nil
}

var _ = log.Logger

var endlessTokensSeen sync.Map

func noteEndlessToken(claims jwt.MapClaims) {
	sub, _ := claims["sub"].(string)
	jti, _ := claims["jti"].(string)
	typ, _ := claims["type"].(string)
	key := jti
	if key == "" {
		key = sub + "|" + typ
	}
	if _, seen := endlessTokensSeen.LoadOrStore(key, struct{}{}); seen {
		return
	}
	issued := ""
	if iat, err := claims.GetIssuedAt(); err == nil && iat != nil {
		issued = iat.UTC().Format(time.RFC3339)
	}
	log.Warn().Str("user", sub).Str("type", typ).Str("issued", issued).Msg("token without expiry accepted")
}

// minAdminKeyLen keeps the operator's admin key out of guessing range.
const minAdminKeyLen = 32

// SetAdminKey makes a secret chosen by the operator an administrator
// credential, for the dashboard's first sign-in and for scripts.
func (v *Verifier) SetAdminKey(key string) error {
	if len(key) < minAdminKeyLen {
		return fmt.Errorf("auth: the admin key needs at least %d characters", minAdminKeyLen)
	}
	sum := sha256.Sum256([]byte(key))
	v.adminKey = sum[:]
	return nil
}

func (v *Verifier) isAdminKey(token string) bool {
	if v == nil || v.adminKey == nil {
		return false
	}
	sum := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(sum[:], v.adminKey) == 1
}

// claimAt reads a claim by its name, or else by a dotted path through
// nested objects.
func claimAt(claims jwt.MapClaims, path string) any {
	if v, ok := claims[path]; ok {
		return v
	}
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

// adminMapped makes "admin" mean what the issuer's configuration says: it is
// present exactly when the user holds one of the issuer's admin roles.
func adminMapped(roles, adminRoles []string) []string {
	isAdmin := hasAnyRole(roles, adminRoles)
	out := roles[:0:0]
	for _, r := range roles {
		if r != "admin" {
			out = append(out, r)
		}
	}
	if isAdmin {
		out = append(out, "admin")
	}
	return out
}

func hasAnyRole(roles, wanted []string) bool {
	for _, r := range roles {
		for _, w := range wanted {
			if r == w {
				return true
			}
		}
	}
	return false
}

// NewAdminOnlyVerifier accepts only the admin key and API keys, for a
// gateway with no identity provider configured yet.
func NewAdminOnlyVerifier() (*Verifier, error) {
	cache, err := lru.New[string, cacheEntry](verifyCacheMax)
	if err != nil {
		return nil, err
	}
	return &Verifier{issuers: map[string]trustedIssuer{}, cache: cache}, nil
}
