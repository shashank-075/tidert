package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/background/userauth"
)

// Soft gateway JWT resolution for background wakes:
//
//   - Normal requests (no impersonation): Bearer unchanged (chat / Setup UI).
//   - Impersonated requests (service JWT + X-Act-As-User): if the end-user's
//     refresh token was stored via PUT /api/auth/background-token, mint an
//     access token and use THAT as UserJWT so the LLM gateway bills the user.
//   - Impersonation without a stored refresh: keep extractBearer (service JWT)
//     and log a warning — never hard-fail existing wakes.
const gatewayAccessMargin = 90 * time.Second

const gatewayAccessNoExpiry = 55 * time.Minute

type gatewayAccessEntry struct {
	token string
	exp   time.Time
}

var gatewayAccessCache sync.Map // userID -> gatewayAccessEntry

// The cache only grows on a Store, so sweeping expired entries on write (at
// most once per window, claimed via CAS) bounds it with no janitor goroutine.
var gatewayAccessLastSweep atomic.Int64

const gatewayAccessSweepEvery = 10 * time.Minute

func sweepGatewayAccessCache(now time.Time) {
	last := gatewayAccessLastSweep.Load()
	if last != 0 && now.Sub(time.Unix(0, last)) < gatewayAccessSweepEvery {
		return
	}
	if !gatewayAccessLastSweep.CompareAndSwap(last, now.UnixNano()) {
		return // another writer just claimed this sweep
	}
	gatewayAccessCache.Range(func(k, v any) bool {
		if e, ok := v.(gatewayAccessEntry); ok && now.After(e.exp) {
			gatewayAccessCache.Delete(k)
		}
		return true
	})
}

// authBaseURL is the account service of this daemon, "" when none is
// configured: no credential is sent anywhere by default.
func (d *Daemon) authBaseURL() string {
	if d != nil && d.cfg != nil {
		if u := strings.TrimSpace(d.cfg.Auth.ServiceURL); u != "" {
			return strings.TrimRight(u, "/")
		}
		if j := strings.TrimSpace(d.cfg.Auth.JWKSURL); j != "" {
			if i := strings.Index(j, "/.well-known/"); i > 0 {
				return j[:i]
			}
			if u, err := url.Parse(j); err == nil && u.Scheme != "" && u.Host != "" {
				return u.Scheme + "://" + u.Host
			}
		}
	}
	if u := strings.TrimSpace(os.Getenv("TIDE_AUTH_URL")); u != "" {
		return strings.TrimRight(u, "/")
	}
	return ""
}

// resolveGatewayJWT returns the JWT that must be forwarded to the LLM gateway
// for quota/billing. Safe for all callers: never returns empty when the request
// already carried a Bearer (falls back to it).
func (d *Daemon) resolveGatewayJWT(r *http.Request) string {
	if tok := d.signedGatewayToken(r.Context(), userIDOf(r.Context())); tok != "" {
		return tok
	}
	// An API-key caller's raw bearer ("dk_...") was never a JWT - the gateway
	// can't verify it. jwtAuthMiddleware already exchanged it for one; use
	// that instead of the request's own Authorization header.
	if gwTok := gatewayTokenOf(r.Context()); gwTok != "" {
		return gwTok
	}
	bearer := extractBearer(r)
	actor := actorOf(r.Context())
	if actor == "" {
		// Not impersonating — caller Bearer is already the end-user (or empty in
		// auth-disabled local).
		return bearer
	}
	userID := userIDOf(r.Context())
	if userID == "" || userID == "anonymous" {
		return bearer
	}
	tok, err := d.accessTokenForUser(r.Context(), userID)
	if err != nil {
		d.gwJWTWarn("gateway JWT: refresh failed; using request bearer",
			"user_id", userID, "actor", actor, "err", err.Error())
		return bearer
	}
	if tok == "" {
		d.gwJWTWarn("gateway JWT: no background refresh for impersonated user; using request bearer (quotas may follow the service token)",
			"user_id", userID, "actor", actor)
		return bearer
	}
	return tok
}

func (d *Daemon) gwJWTWarn(msg string, args ...any) {
	if d != nil && d.logger != nil {
		d.logger.Warn(msg, args...)
		return
	}
	slog.Warn(msg, args...)
}

var accessRefreshLocks sync.Map

func cachedAccessToken(userID string) string {
	if v, ok := gatewayAccessCache.Load(userID); ok {
		if e := v.(gatewayAccessEntry); e.token != "" && time.Until(e.exp) > gatewayAccessMargin {
			return e.token
		}
	}
	return ""
}

func (d *Daemon) signedGatewayToken(ctx context.Context, userID string) string {
	if d == nil || d.gatewayTokens == nil || userID == "" {
		return ""
	}
	owner := ""
	c := ClaimsOf(ctx)
	if e := embedUserOf(ctx); e.valid() && e.User == userID {
		owner = e.Owner
	}
	switch {
	case c == nil || c.UserID != userID:
	case owner != "" && c.Billed != nil:
		userID = c.Billed.ID
		d.gatewayTokens.Saw(userID, c.Billed.Email, c.Billed.Name)
	default:
		d.gatewayTokens.Saw(userID, c.Email, c.Name)
	}
	tok, err := d.gatewayTokens.For(userID, owner)
	if err != nil {
		d.gwJWTWarn("gateway token not signed", "user_id", userID, "err", err.Error())
		return ""
	}
	return tok
}

func (d *Daemon) freshGatewayJWT(tok string) string {
	if d.gatewayTokens != nil {
		if fresh, ok := d.gatewayTokens.Renew(tok); ok {
			return fresh
		}
		return tok
	}
	exp, sub := unverifiedExpSub(tok)
	if sub == "" || exp.IsZero() || time.Until(exp) > gatewayAccessMargin {
		return tok
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if fresh, err := d.accessTokenForUser(ctx, sub); err == nil && fresh != "" {
		return fresh
	}
	return tok
}

func unverifiedExpSub(tok string) (time.Time, string) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return time.Time{}, ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, ""
	}
	var c struct {
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	if json.Unmarshal(raw, &c) != nil || c.Exp == 0 {
		return time.Time{}, c.Sub
	}
	return time.Unix(c.Exp, 0), c.Sub
}

func (d *Daemon) accessTokenForUser(ctx context.Context, userID string) (string, error) {
	if d.gatewayTokens != nil && !strings.HasPrefix(userID, embedUserPrefix) {
		return d.gatewayTokens.For(userID, "")
	}
	if tok := cachedAccessToken(userID); tok != "" {
		return tok, nil
	}
	lock, _ := accessRefreshLocks.LoadOrStore(userID, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()
	if tok := cachedAccessToken(userID); tok != "" {
		return tok, nil
	}
	if tok := d.gatewayTokenFromBackgroundKey(ctx, userID); tok != "" {
		return tok, nil
	}
	refresh, ok := d.ensureSecretStore().get(userID, bgAuthApp, bgAuthKey)
	if !ok || strings.TrimSpace(refresh) == "" {
		return "", nil
	}
	base := d.authBaseURL()
	if base == "" {
		return "", nil
	}
	cli := userauth.NewClient(base)
	res, err := cli.Refresh(ctx, refresh)
	if err != nil {
		if errors.Is(err, userauth.ErrRefreshRefused) {
			if cur, _ := d.ensureSecretStore().get(userID, bgAuthApp, bgAuthKey); cur == refresh {
				d.ensureSecretStore().delete(userID, bgAuthApp, bgAuthKey)
			}
			d.gwJWTWarn("background refresh token refused by auth, dropped until the user signs in again", "user_id", userID)
		}
		return "", err
	}
	exp := time.Now().Add(time.Duration(res.ExpiresIn) * time.Second)
	if res.ExpiresIn <= 0 {
		exp = time.Now().Add(55 * time.Minute)
	}
	gatewayAccessCache.Store(userID, gatewayAccessEntry{token: res.AccessToken, exp: exp})
	sweepGatewayAccessCache(time.Now())
	// Persist rotated refresh when the auth service returns a new one.
	if rt := strings.TrimSpace(res.RefreshToken); rt != "" && rt != refresh {
		d.ensureSecretStore().set(userID, bgAuthApp, bgAuthKey, rt)
	}
	return res.AccessToken, nil
}

func rememberUserAccessToken(userID, token string, exp time.Time) {
	if exp.IsZero() {
		exp = time.Now().Add(gatewayAccessNoExpiry)
	}
	if userID == "" || userID == "anonymous" || token == "" || time.Until(exp) <= gatewayAccessMargin {
		return
	}
	if v, ok := gatewayAccessCache.Load(userID); ok {
		if cur := v.(gatewayAccessEntry); cur.token != "" && !exp.After(cur.exp) {
			return
		}
	}
	gatewayAccessCache.Store(userID, gatewayAccessEntry{token: token, exp: exp})
}

func (d *Daemon) gatewayTokenFromBackgroundKey(ctx context.Context, userID string) string {
	key, ok := d.ensureSecretStore().get(userID, bgAuthApp, bgAuthAPIKeyName)
	if !ok || strings.TrimSpace(key) == "" {
		return ""
	}
	identity, err := d.exchangeAPIKey(ctx, key)
	if err != nil || identity == nil || identity.Claims == nil || identity.Claims.UserID != userID || identity.GatewayToken == "" {
		return ""
	}
	if _, seen := backgroundKeyUsed.LoadOrStore(userID, true); !seen && d.logger != nil {
		d.logger.Info("background runs use the owner's background key", slog.String("user", userID))
	}
	return identity.GatewayToken
}

var backgroundKeyUsed sync.Map
