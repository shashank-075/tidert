package auth

import (
	"context"
	"os"
	"sync"

	"github.com/rs/zerolog/log"
)

type Principal struct {
	UserID    string
	Email     string
	Roles     []string
	TokenType string
	ExpiresAt int64
	JTI       string
	RawClaims map[string]any
	EmbedUser string
}

type ctxKey struct{}

// adminsWithoutSecondFactor holds the accounts already reported, so each is reported once per process.
var adminsWithoutSecondFactor sync.Map

var principalKey = ctxKey{}

func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalKey, p)
}

func FromContext(ctx context.Context) (*Principal, bool) {
	p, ok := ctx.Value(principalKey).(*Principal)
	return p, ok && p != nil
}

func (p *Principal) HasRole(role string) bool {
	if p == nil {
		return false
	}
	for _, r := range p.Roles {
		if r == role {
			return true
		}
	}
	return false
}

func (p *Principal) IsAdmin() bool {
	return p != nil && p.HasRole("admin")
}

func (p *Principal) SecondFactor() bool {
	return p != nil && p.RawClaims["mfa"] == true
}

func AdminSecondFactorMissing(p *Principal, path string) bool {
	if p.SecondFactor() {
		return false
	}
	if os.Getenv("GATEWAY_ADMIN_REQUIRE_MFA") == "true" {
		return true
	}
	uid := ""
	if p != nil {
		uid = p.UserID
	}
	if _, reported := adminsWithoutSecondFactor.LoadOrStore(uid, true); !reported {
		log.Warn().Str("user", uid).Str("path", path).Msg("admin without second factor")
	}
	return false
}
