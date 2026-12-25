package mcpoauth

import (
	"context"
	"time"
)

// Refresher exchanges a refresh token for a fresh token, using whatever the
// provider's token endpoint requires (auth style, body encoding). Each provider
// registers its own so GetToken can renew an expiring token transparently,
// without mcpoauth having to model every endpoint's quirks. Return (nil, err)
// when the refresh token is rejected — the token is then treated as unusable.
type Refresher func(ctx context.Context, refreshToken string) (*Token, error)

// refreshBuffer refreshes a token this many seconds before it actually expires,
// so a consumer never receives one that dies mid-request.
const refreshBuffer = 300

// RegisterRefresher wires how to refresh tokens for a provider (e.g.
// "github"). Called once at startup, per provider.
func (s *Service) RegisterRefresher(provider string, fn Refresher) {
	if provider == "" || fn == nil {
		return
	}
	s.refreshMu.Lock()
	if s.refreshers == nil {
		s.refreshers = map[string]Refresher{}
	}
	s.refreshers[provider] = fn
	s.refreshMu.Unlock()
}

func (s *Service) refresherFor(provider string) Refresher {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	return s.refreshers[provider]
}

// tokenExpiringSoon reports whether tok is within refreshBuffer of expiry. A
// token with no ExpiresAt (non-expiring, e.g. a classic GitHub OAuth token)
// never triggers a refresh.
func tokenExpiringSoon(tok *Token) bool {
	return tok != nil && tok.ExpiresAt != 0 && time.Now().UTC().Unix() >= tok.ExpiresAt-refreshBuffer
}
