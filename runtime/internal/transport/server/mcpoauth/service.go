package mcpoauth

import (
	"context"
	"fmt"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/infrastructure/module/service"
)

type Service struct {
	tokens           *Store
	states           *StateStore
	flow             *Flow
	serverAuth       ServerAuthLookup
	serverURL        ServerURLLookup
	discoverer       *discoverer
	clients          *clientStore
	redirectB        string
	pieceRedirectURL string

	// Refresh-on-read registry: providers register how to refresh their tokens
	// so GetToken hands back a valid token, never a silently-expired one.
	refreshMu   sync.Mutex
	refreshers  map[string]Refresher
	refreshLkMu sync.Mutex
	refreshLks  map[string]*sync.Mutex
}

func NewService(db *gorm.DB, sealer *Sealer) *Service {
	return &Service{
		tokens:     NewStore(db, sealer),
		states:     NewStateStore(db, sealer),
		flow:       NewFlow(),
		discoverer: newDiscoverer(),
		clients:    newClientStore(db, sealer),
	}
}

func (s *Service) Authorize(ctx context.Context, cfg *schema.MCPAuthConfig, userID, appID, serverID string) (authURL, state string, err error) {
	return s.AuthorizeReturning(ctx, cfg, userID, appID, serverID, "")
}

func (s *Service) AuthorizeReturning(ctx context.Context, cfg *schema.MCPAuthConfig, userID, appID, serverID, returnTo string) (authURL, state string, err error) {
	enriched, err := s.enrich(ctx, cfg, appID, serverID)
	if err != nil {
		return "", "", err
	}
	ra := resolveAuth(enriched)
	if ra.AuthorizeURL == "" || ra.ClientID == "" {
		return "", "", fmt.Errorf("mcpoauth: server %q has no usable authorize_url/client_id", serverID)
	}
	state, err = generateState()
	if err != nil {
		return "", "", err
	}
	nonce, err := generateState()
	if err != nil {
		return "", "", err
	}
	var verifier, challenge string
	if ra.PKCE {
		if verifier, challenge, err = generatePKCE(); err != nil {
			return "", "", err
		}
	}
	if err = s.states.Put(ctx, PendingState{
		State:       state,
		UserID:      userID,
		AppID:       appID,
		Provider:    ra.Provider,
		ServerID:    serverID,
		Verifier:    verifier,
		Nonce:       nonce,
		RedirectURI: ra.RedirectURI,
		ReturnTo:    returnTo,
	}); err != nil {
		return "", "", err
	}
	return buildAuthorizeURL(ra, state, challenge), state, nil
}

func (s *Service) StateReturnTo(ctx context.Context, state string) (string, bool, error) {
	return s.states.ReturnTo(ctx, state)
}

func (s *Service) AuthorizeForPiece(ctx context.Context, cfg *schema.MCPAuthConfig, userID, appID, serverID, clientID, clientSecret string) (authURL, state string, err error) {
	ra := resolveAuth(cfg)
	if clientID != "" {
		ra.ClientID = clientID
	}
	if clientSecret != "" {
		ra.ClientSecret = clientSecret
	}
	if ra.AuthorizeURL == "" || ra.ClientID == "" {
		return "", "", fmt.Errorf("mcpoauth: piece %q has no usable authorize_url/client_id", serverID)
	}
	if ra.RedirectURI == "" {
		if s.pieceRedirectURL != "" {
			ra.RedirectURI = s.pieceRedirectURL
		} else {
			ra.RedirectURI = s.redirectB + "/api/oauth/mcp/callback"
		}
	}
	random, err := generateState()
	if err != nil {
		return "", "", err
	}
	state = s.outwardOAuthState(random)
	nonce, err := generateState()
	if err != nil {
		return "", "", err
	}
	var verifier, challenge string
	if ra.PKCE {
		if verifier, challenge, err = generatePKCE(); err != nil {
			return "", "", err
		}
	}
	if err = s.states.Put(ctx, PendingState{
		State:        state,
		UserID:       userID,
		AppID:        appID,
		Provider:     ra.Provider,
		ServerID:     serverID,
		Verifier:     verifier,
		Nonce:        nonce,
		RedirectURI:  ra.RedirectURI,
		ClientID:     clientID,
		ClientSecret: clientSecret,
	}); err != nil {
		return "", "", err
	}
	return buildAuthorizeURL(ra, state, challenge), state, nil
}

func (s *Service) TakeState(ctx context.Context, state string) (*PendingState, error) {
	return s.states.TakeValid(ctx, state)
}

func (s *Service) MintState(ctx context.Context, userID, appID, serverID, provider, redirectURI string) (string, error) {
	random, err := generateState()
	if err != nil {
		return "", err
	}
	state := s.outwardOAuthState(random)
	if err := s.states.Put(ctx, PendingState{
		State:       state,
		UserID:      userID,
		AppID:       appID,
		Provider:    provider,
		ServerID:    serverID,
		RedirectURI: redirectURI,
	}); err != nil {
		return "", err
	}
	return state, nil
}

func (s *Service) Exchange(ctx context.Context, cfg *schema.MCPAuthConfig, p *PendingState, code string) error {
	enriched, err := s.enrich(ctx, cfg, p.AppID, p.ServerID)
	if err != nil {
		return err
	}
	ra := resolveAuth(enriched)
	tok, err := s.flow.exchange(ctx, ra, code, p.RedirectURI, p.Verifier)
	if err != nil {
		return err
	}
	if tok.AccessToken == "" {
		return fmt.Errorf("mcpoauth: token endpoint returned no access_token")
	}
	return s.tokens.Set(ctx, p.UserID, p.Provider, tok)
}

func (s *Service) ExchangeForPiece(ctx context.Context, cfg *schema.MCPAuthConfig, p *PendingState, code string) (*Token, error) {
	ra := resolveAuth(cfg)
	tok, err := s.flow.exchange(ctx, ra, code, p.RedirectURI, p.Verifier)
	if err != nil {
		return nil, err
	}
	if tok.AccessToken == "" {
		return nil, fmt.Errorf("mcpoauth: token endpoint returned no access_token")
	}
	return tok, nil
}

func (s *Service) SetManual(ctx context.Context, userID, provider string, tok *Token) error {
	return s.tokens.Set(ctx, userID, provider, tok)
}

// GetToken returns a VALID access token for the user+provider, refreshing it
// transparently when it is at/near expiry and the provider registered a
// refresher. It never returns a silently-expired token: if a token is expired
// and cannot be refreshed (no refresh_token, refresh not configured, or the
// endpoint rejects it), it returns (nil, err) so callers — and the UI that reads
// through them — reflect the true connection state instead of "connected" lies.
func (s *Service) GetToken(ctx context.Context, userID, provider string) (*Token, error) {
	tok, err := s.tokens.Get(ctx, userID, provider)
	if err != nil || tok == nil {
		return tok, err
	}
	refresh := s.refresherFor(provider)
	if refresh == nil || !tokenExpiringSoon(tok) {
		return tok, nil
	}

	unlock := s.refreshLock(userID, provider)
	defer unlock()
	// Re-read under the lock: another goroutine may have refreshed already.
	tok, err = s.tokens.Get(ctx, userID, provider)
	if err != nil {
		return nil, err
	}
	if tok == nil {
		return nil, nil
	}
	if !tokenExpiringSoon(tok) {
		return tok, nil
	}
	if tok.RefreshToken == "" {
		return nil, fmt.Errorf("mcpoauth: %s token expired and has no refresh_token — reconnect required", provider)
	}
	fresh, rerr := refresh(ctx, tok.RefreshToken)
	if rerr != nil {
		return nil, fmt.Errorf("mcpoauth: refresh %s token: %w", provider, rerr)
	}
	if fresh == nil || fresh.AccessToken == "" {
		return nil, fmt.Errorf("mcpoauth: refresh %s returned no access token", provider)
	}
	if fresh.RefreshToken == "" {
		fresh.RefreshToken = tok.RefreshToken // provider didn't rotate it
	}
	// Persist the fresh token; if the write fails, still return it for this call.
	_ = s.tokens.Set(ctx, userID, provider, fresh)
	return fresh, nil
}

func (s *Service) Revoke(ctx context.Context, cfg *schema.MCPAuthConfig, userID, appID, serverID string) error {
	if cfg != nil && cfg.Type == schema.MCPAuthHostToken {
		return s.tokens.Delete(ctx, userID, hostTokenKey(appID, serverID))
	}
	enriched, err := s.enrich(ctx, cfg, appID, serverID)
	if err != nil {
		enriched = cfg
	}
	ra := resolveAuth(enriched)
	if tok, err := s.tokens.Get(ctx, userID, ra.Provider); err == nil && tok != nil && tok.AccessToken != "" {
		_ = s.flow.revoke(ctx, ra, tok.AccessToken)
	}
	return s.tokens.Delete(ctx, userID, ra.Provider)
}

// ListingAuthContext is the caller's own credential for a server, to connect
// and list its tools: never another user's.
func (s *Service) ListingAuthContext(ctx context.Context, cfg *schema.MCPAuthConfig, userID, appID, serverID string) *service.AuthContext {
	if cfg == nil || userID == "" {
		return nil
	}
	if cfg.Type == schema.MCPAuthHostToken {
		ac, _ := s.hostToken(ctx, userID, appID, serverID)
		return ac
	}
	if cfg.Type != schema.MCPAuthOAuth2 {
		return nil
	}
	enriched, err := s.enrich(ctx, cfg, appID, serverID)
	if err != nil {
		return nil
	}
	ra := resolveAuth(enriched)
	tok, err := s.tokens.Get(ctx, userID, ra.Provider)
	if err != nil || tok == nil || tok.AccessToken == "" {
		return nil
	}
	fresh, rerr := s.flow.refreshIfNeeded(ctx, ra, tok)
	if rerr != nil || fresh == nil {
		return nil
	}
	if fresh != tok {
		_ = s.tokens.Set(ctx, userID, ra.Provider, fresh)
	}
	return &service.AuthContext{
		Token:        fresh.AccessToken,
		TokenType:    tokenTypeOr(fresh.TokenType),
		EnvTokenVar:  ra.EnvTokenVar,
		ExpiresAt:    fresh.ExpiresAt,
		Provider:     ra.Provider,
		RefreshToken: fresh.RefreshToken,
		Scope:        fresh.Scope,
		ClientID:     ra.ClientID,
		ClientSecret: ra.ClientSecret,
	}
}

func (s *Service) HasValidToken(ctx context.Context, userID, provider string) bool {
	tok, err := s.tokens.Get(ctx, userID, provider)
	if err != nil || tok == nil || tok.AccessToken == "" {
		return false
	}
	if tok.ExpiresAt == 0 {
		return true
	}
	if time.Now().UTC().Unix() >= tok.ExpiresAt-300 {
		return tok.RefreshToken != ""
	}
	return true
}
