package mcpoauth

import (
	"context"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/service"
)

type ServerAuthLookup func(appID, serverID string) *schema.MCPAuthConfig

func (s *Service) SetServerAuthLookup(fn ServerAuthLookup) { s.serverAuth = fn }

func (s *Service) ResolveAuth(ctx context.Context, userID, appID, moduleID, toolName string) (*service.AuthContext, *service.AuthChallenge, error) {
	if moduleID != "mcp" || userID == "" || s.serverAuth == nil {
		return nil, nil, nil
	}
	serverID := serverFromTool(toolName)
	if serverID == "" {
		return nil, nil, nil
	}
	cfg := s.serverAuth(appID, serverID)
	if cfg != nil && cfg.Type == schema.MCPAuthHostToken {
		ac, err := s.hostToken(ctx, userID, appID, serverID)
		return ac, nil, err
	}
	if cfg == nil || cfg.Type != schema.MCPAuthOAuth2 {
		return nil, nil, nil
	}
	ac, provider, err := s.userAuth(ctx, cfg, userID, appID, serverID)
	if ac != nil || err != nil {
		return ac, nil, err
	}

	authURL, state, aerr := s.Authorize(ctx, cfg, userID, appID, serverID)
	if aerr != nil {
		return nil, nil, aerr
	}
	return nil, &service.AuthChallenge{
		Provider: provider, ServerID: serverID, AuthURL: authURL, State: state,
	}, nil
}

func tokenTypeOr(t string) string {
	if t == "" {
		return "Bearer"
	}
	return t
}

func serverFromTool(name string) string {
	before, _, found := strings.Cut(name, "__")
	if !found {
		return ""
	}
	return strings.TrimPrefix(before, "mcp_")
}
