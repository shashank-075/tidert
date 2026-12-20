package server

import (
	"context"
	"errors"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/publicapi"
)

type JWTAuthValidator struct {
	Verifier *JWTVerifier
	DevMode  bool
	// EndUser, when set, lets a published project's end user open the
	// realtime socket with their eut_ token (same exchange as HTTP).
	EndUser apiKeyExchangeFunc
}

func (v *JWTAuthValidator) Validate(ctx context.Context, token string, metadata map[string]any) (*AuthIdentity, error) {
	token = strings.TrimSpace(token)

	if v.EndUser != nil && strings.HasPrefix(token, publicapi.TokenPrefix) {
		id, err := v.EndUser(ctx, token)
		if err != nil || id == nil || id.Claims == nil {
			return nil, errors.New("auth: invalid end-user token")
		}
		e := embedUserFromClaims(id.Claims)
		if e == nil || !e.valid() {
			return nil, errors.New("auth: invalid end-user token")
		}
		rememberEmbedUser(e)
		return &AuthIdentity{UserID: id.Claims.UserID}, nil
	}

	if token != "" && v.Verifier != nil {
		claims, err := v.Verifier.Verify(ctx, token)
		if err == nil {
			if _, delegated := delegatedAgents(claims); delegated {
				return nil, errors.New("auth: delegated tokens cannot open realtime sockets")
			}
			if e := embedUserFromClaims(claims); e != nil {
				if !e.valid() {
					return nil, errors.New("auth: incomplete embed visitor token")
				}
				rememberEmbedUser(e)
			}
			return &AuthIdentity{
				UserID:       claims.UserID,
				Capabilities: claims.Permissions,
				Roles:        claims.Roles,
			}, nil
		}
		if !v.DevMode {
			return nil, err
		}
	}
	if v.DevMode {
		uid, _ := metadata["user_id"].(string)
		if uid == "" {
			uid = "anonymous"
		}
		return &AuthIdentity{UserID: uid}, nil
	}
	return nil, errors.New("auth: no token")
}
