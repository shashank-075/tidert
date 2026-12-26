package service

import (
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	pkgmodule "github.com/tidert/tidert/runtime/pkg/module"
)

// WireAuth is a credential as it travels to a worker, nil without a token.
func WireAuth(ac pkgmodule.AuthContext) *AuthContext {
	if ac.Token == "" {
		return nil
	}
	return &AuthContext{
		Token: ac.Token, TokenType: ac.TokenType, EnvTokenVar: ac.EnvTokenVar,
		ExpiresAt: ac.ExpiresAt, Provider: ac.Provider, RefreshToken: ac.RefreshToken,
		Scope: ac.Scope, ClientID: ac.ClientID, ClientSecret: ac.ClientSecret, Visitor: ac.Visitor,
	}
}

// For marks a credential lent for a visitor.
func (a *AuthContext) For(visitor string) *AuthContext {
	if a == nil || visitor == "" {
		return a
	}
	lent := *a
	lent.Visitor = visitor
	return &lent
}

// Module is the credential as a module reads it from its context.
func (a *AuthContext) Module() pkgmodule.AuthContext {
	return pkgmodule.AuthContext{
		Token: a.Token, TokenType: a.TokenType, EnvTokenVar: a.EnvTokenVar,
		ExpiresAt: a.ExpiresAt, Provider: a.Provider, RefreshToken: a.RefreshToken,
		Scope: a.Scope, ClientID: a.ClientID, ClientSecret: a.ClientSecret, Visitor: a.Visitor,
	}
}

// Result is the outcome of a call that waits for the user to sign in.
func (c *AuthChallenge) Result() tool.Result {
	return tool.Result{
		Success: false,
		Error:   "requires authentication for " + c.Provider,
		Metadata: map[string]any{
			"requires_oauth": true,
			"provider":       c.Provider,
			"server_id":      c.ServerID,
			"auth_url":       c.AuthURL,
			"state":          c.State,
		},
	}
}
