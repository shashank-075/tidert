package mcpoauth

import (
	"context"
	"errors"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/service"
)

type ServerAuthLookup func(appID, serverID string) *schema.MCPAuthConfig

// Loan is a user whose credentials serve someone who writes to them.
type Loan struct {
	User string
	// Visitor is the id of the person who writes, given to the server.
	Visitor string
}

// ErrOwnerNotConnected means that the user a visitor writes to has not connected this server.
var ErrOwnerNotConnected = errors.New("the user this person writes to has not connected this service")

// SetLoans says for which calls the credentials of another user are lent. tool is empty when the tools are listed.
func (s *Service) SetLoans(fn func(ctx context.Context, userID, appID, serverID, tool string) *Loan) {
	s.loans = fn
}

func (s *Service) loan(ctx context.Context, userID, appID, serverID, tool string) (string, string) {
	if s.loans != nil {
		if l := s.loans(ctx, userID, appID, serverID, tool); l != nil {
			return l.User, l.Visitor
		}
	}
	return userID, ""
}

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
	if !cfg.PerUser() {
		return nil, nil, nil
	}
	_, action, _ := strings.Cut(toolName, "__")
	holder, visitor := s.loan(ctx, userID, appID, serverID, action)
	if cfg.Type == schema.MCPAuthHostToken {
		ac, err := s.hostToken(ctx, holder, appID, serverID)
		return ac.For(visitor), nil, err
	}
	ac, provider, err := s.userAuth(ctx, cfg, holder, appID, serverID)
	if ac != nil || err != nil {
		return ac.For(visitor), nil, err
	}
	if holder != userID {
		return nil, nil, ErrOwnerNotConnected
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
