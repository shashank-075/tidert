package mcpoauth

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/service"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

// renewWait is how close to its end, in seconds, a token is no longer sent while its replacement is on the way.
const renewWait = 60

// renewLease outlasts any answer of a sign-in server (the client gives up after 30 s): past it, the instance that was
// renewing has stopped.
const (
	renewLease = 45 * time.Second
	renewPoll  = 100 * time.Millisecond
)

var keepRetries = []time.Duration{100 * time.Millisecond, 500 * time.Millisecond, 2 * time.Second}

// userAuth is what a server is called with for this user, or nil when they have to sign in.
func (s *Service) userAuth(ctx context.Context, cfg *schema.MCPAuthConfig, userID, appID, serverID string) (ac *service.AuthContext, provider string, err error) {
	enriched, err := s.enrich(ctx, cfg, appID, serverID)
	if err != nil {
		return nil, "", err
	}
	ra := resolveAuth(enriched)
	tok, err := s.tokens.Get(ctx, userID, ra.Provider)
	if err != nil {
		return nil, ra.Provider, err
	}
	if tokenExpiringSoon(tok) {
		tok = s.current(ctx, ra, userID, tok)
	}
	if tok == nil || tok.AccessToken == "" {
		return nil, ra.Provider, nil
	}
	return &service.AuthContext{
		Token:        tok.AccessToken,
		TokenType:    tokenTypeOr(tok.TokenType),
		EnvTokenVar:  ra.EnvTokenVar,
		ExpiresAt:    tok.ExpiresAt,
		Provider:     ra.Provider,
		RefreshToken: tok.RefreshToken,
		Scope:        tok.Scope,
		ClientID:     ra.ClientID,
		ClientSecret: ra.ClientSecret,
	}, ra.Provider, nil
}

// current is the token to send in place of one that ends soon: the same one while it is still good, so that the call
// does not wait for the sign-in server, or its replacement.
func (s *Service) current(ctx context.Context, ra resolvedAuth, userID string, tok *Token) *Token {
	refresh := func(ctx context.Context, refreshToken string) (*Token, error) {
		return s.flow.refresh(ctx, ra, refreshToken)
	}
	left := tok.ExpiresAt - time.Now().Unix()
	if left > renewWait {
		if tok.RefreshToken != "" {
			s.startRenewal(ctx, userID, ra.Provider, refresh)
		}
		return tok
	}
	fresh, err := s.renewed(ctx, userID, ra.Provider, refresh)
	if err != nil && left > 0 {
		return tok
	}
	return fresh
}

// startRenewal renews a token once however many calls ask for it: a refresh token may only be good for one use. The
// renewal goes on when the call that started it ends.
func (s *Service) startRenewal(ctx context.Context, userID, provider string, refresh Refresher) <-chan singleflight.Result {
	return s.renewals.DoChan(tokenKey(userID, provider), func() (tok any, err error) {
		defer safego.RecoverErr("mcpoauth.renew", &err)
		return s.renew(context.WithoutCancel(ctx), userID, provider, refresh)
	})
}

func (s *Service) renewed(ctx context.Context, userID, provider string, refresh Refresher) (*Token, error) {
	select {
	case r := <-s.startRenewal(ctx, userID, provider, refresh):
		tok, _ := r.Val.(*Token)
		return tok, r.Err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// renew works from the database, never from memory: another instance may be renewing the token, and then its answer is
// waited for.
func (s *Service) renew(ctx context.Context, userID, provider string, refresh Refresher) (*Token, error) {
	for giveUp := time.Now().Add(renewLease + 5*time.Second); ; time.Sleep(renewPoll) {
		tok, sealed, err := s.tokens.read(ctx, userID, provider)
		if err != nil || tok == nil || !tokenExpiringSoon(tok) {
			return tok, err
		}
		if tok.RefreshToken == "" {
			return nil, fmt.Errorf("mcpoauth: %s token expired and has no refresh_token — reconnect required", provider)
		}
		mine, err := s.tokens.claim(ctx, userID, provider, sealed, renewLease)
		if err != nil {
			return nil, err
		}
		if mine {
			return s.spend(ctx, userID, provider, tok, sealed, refresh)
		}
		if time.Now().After(giveUp) {
			return nil, fmt.Errorf("mcpoauth: another instance did not finish renewing the %s token", provider)
		}
	}
}

// spend exchanges the refresh token of tok, which this instance alone may do.
func (s *Service) spend(ctx context.Context, userID, provider string, tok *Token, sealed []byte, refresh Refresher) (*Token, error) {
	fresh, err := refresh(ctx, tok.RefreshToken)
	if err == nil && (fresh == nil || fresh.AccessToken == "") {
		err = fmt.Errorf("the answer has no access token")
	}
	if err != nil {
		if now, sealedNow, rerr := s.tokens.read(ctx, userID, provider); rerr == nil && !bytes.Equal(sealedNow, sealed) {
			return now, nil
		}
		if rerr := s.tokens.release(ctx, userID, provider, sealed); rerr != nil {
			slog.Warn("mcpoauth: a renewal is still reserved", "provider", provider, "err", rerr.Error())
		}
		slog.Warn("mcpoauth: a token was not renewed", "provider", provider, "err", err.Error())
		return nil, fmt.Errorf("mcpoauth: refresh %s token: %w", provider, err)
	}
	if fresh.RefreshToken == "" {
		fresh.RefreshToken = tok.RefreshToken // provider didn't rotate it
	}
	replaced, err := s.tokens.replace(ctx, userID, provider, sealed, fresh)
	for _, wait := range keepRetries {
		if err == nil {
			break
		}
		// The token it replaces may be spent already: losing this one makes the user sign in again.
		time.Sleep(wait)
		replaced, err = s.tokens.replace(ctx, userID, provider, sealed, fresh)
	}
	if err != nil {
		slog.Error("mcpoauth: a renewed token could not be kept, its user will have to sign in again", "provider", provider, "err", err.Error())
		return fresh, nil
	}
	if !replaced {
		// The user signed out, or in again, during the renewal: what they did last stands.
		now, _, err := s.tokens.read(ctx, userID, provider)
		return now, err
	}
	return fresh, nil
}
