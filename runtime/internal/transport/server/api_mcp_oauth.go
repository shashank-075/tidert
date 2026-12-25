package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"html"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
)

const mcpOAuthStateCookie = "tide_mcp_oauth"

func (d *Daemon) oauthStateTag(state string) string {
	mac := hmac.New(sha256.New, d.endUserTokenKey())
	mac.Write([]byte(state))
	return hex.EncodeToString(mac.Sum(nil))
}

func mcpOAuthCookieName(state string) string {
	sum := sha256.Sum256([]byte(state))
	return mcpOAuthStateCookie + "_" + hex.EncodeToString(sum[:8])
}

func (d *Daemon) setMCPOAuthCookie(w http.ResponseWriter, r *http.Request, state string) {
	http.SetCookie(w, &http.Cookie{
		Name:     mcpOAuthCookieName(state),
		Value:    d.oauthStateTag(state),
		Path:     "/",
		MaxAge:   600,
		HttpOnly: true,
		Secure:   d.mcpOAuthCookieSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (d *Daemon) mcpOAuthCookieSecure(r *http.Request) bool {
	return r.TLS != nil || strings.HasPrefix(d.publicAPIBase(), "https://")
}

type oauthBrowser int

const (
	oauthBrowserMissing oauthBrowser = iota
	oauthBrowserSame
	oauthBrowserOther
)

func (d *Daemon) mcpOAuthBrowser(w http.ResponseWriter, r *http.Request, state string) oauthBrowser {
	want := []byte(d.oauthStateTag(state))
	if c, err := r.Cookie(mcpOAuthCookieName(state)); err == nil {
		http.SetCookie(w, &http.Cookie{Name: c.Name, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: d.mcpOAuthCookieSecure(r), SameSite: http.SameSiteLaxMode})
		if hmac.Equal([]byte(c.Value), want) {
			return oauthBrowserSame
		}
		return oauthBrowserOther
	}
	if c, err := r.Cookie(mcpOAuthStateCookie); err == nil && hmac.Equal([]byte(c.Value), want) {
		http.SetCookie(w, &http.Cookie{Name: c.Name, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: d.mcpOAuthCookieSecure(r), SameSite: http.SameSiteLaxMode})
		return oauthBrowserSame
	}
	return oauthBrowserMissing
}

func oauthReturnURL(returnTo string, values map[string]string) string {
	u, err := url.Parse(returnTo)
	if err != nil {
		return returnTo
	}
	q := u.Query()
	for k, v := range values {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (d *Daemon) mcpServers(appID string) map[string]schema.MCPServerConfig {
	if d.mcpCatalog == nil {
		return nil
	}
	cfg := d.mcpCatalog.appMCPConfig(appID)
	if cfg == nil {
		return nil
	}
	raw, ok := cfg["servers"]
	if !ok {
		return nil
	}
	servers, _ := schema.NormalizeServers(raw)
	return servers
}

func (d *Daemon) mcpServerAuth(appID, serverID string) (*schema.MCPAuthConfig, bool) {
	sc, ok := d.mcpServers(appID)[serverID]
	if !ok || !sc.Auth.PerUser() {
		return nil, false
	}
	return sc.Auth, true
}

func (d *Daemon) mcpServerAuthLookup(appID, serverID string) *schema.MCPAuthConfig {
	cfg, _ := d.mcpServerAuth(appID, serverID)
	return cfg
}

func (d *Daemon) mcpServerURLLookup(appID, serverID string) string {
	return d.mcpServers(appID)[serverID].URL
}

func (d *Daemon) oauthReady(w http.ResponseWriter) bool {
	if d.mcpOAuth == nil {
		writeError(w, http.StatusServiceUnavailable, "oauth_unavailable", "mcp oauth is not configured on this daemon")
		return false
	}
	return true
}

func (d *Daemon) mcpOAuthAuthorize(w http.ResponseWriter, r *http.Request) {
	if !d.oauthReady(w) {
		return
	}
	appID := chi.URLParam(r, "app_id")
	userID := userIDOf(r.Context())
	serverID := r.URL.Query().Get("server_id")
	if serverID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "server_id is required")
		return
	}
	cfg, ok := d.mcpServerAuth(appID, serverID)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "this server takes no user token")
		return
	}
	if cfg.Type == schema.MCPAuthHostToken {
		writeError(w, http.StatusBadRequest, "bad_request", "the host application deposits the token of this server")
		return
	}
	authURL, state, err := d.mcpOAuth.Authorize(r.Context(), cfg, userID, appID, serverID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "authorize_failed", err.Error())
		return
	}
	d.setMCPOAuthCookie(w, r, state)
	writeJSON(w, http.StatusOK, map[string]any{
		"auth_url":  authURL,
		"state":     state,
		"provider":  d.mcpOAuth.ProviderKeyResolved(r.Context(), cfg, appID, serverID),
		"server_id": serverID,
	})
}

func (d *Daemon) mcpOAuthCallback(w http.ResponseWriter, r *http.Request) {
	if d.mcpOAuth == nil {
		writeOAuthHTML(w, http.StatusServiceUnavailable, "OAuth is not configured on this daemon.")
		return
	}
	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
	if code == "" || state == "" {
		writeOAuthHTML(w, http.StatusBadRequest, "Missing code or state.")
		return
	}
	switch d.mcpOAuthBrowser(w, r, state) {
	case oauthBrowserOther:
		writeOAuthHTML(w, http.StatusBadRequest, "This authorization was not started in this browser session.")
		return
	case oauthBrowserMissing:
		returnTo, found, err := d.mcpOAuth.StateReturnTo(r.Context(), state)
		switch {
		case err != nil:
			writeOAuthHTML(w, http.StatusInternalServerError, "Could not validate the request.")
		case !found && recentOAuthCompletions.done(state):
			writeOAuthHTML(w, http.StatusOK, "Authorization complete. You can close this window.")
		case !found:
			writeOAuthHTML(w, http.StatusBadRequest, "This authorization link is invalid or has expired. Please try again.")
		case returnTo == "":
			writeOAuthHTML(w, http.StatusBadRequest, "This authorization was not started in this browser session. Start it again from the app, in this browser.")
		default:
			http.Redirect(w, r, oauthReturnURL(returnTo, map[string]string{"connect_state": state, "connect_code": code}), http.StatusSeeOther)
		}
		return
	}
	p, err := d.mcpOAuth.TakeState(r.Context(), state)
	if err != nil {
		writeOAuthHTML(w, http.StatusInternalServerError, "Could not validate the request.")
		return
	}
	if p == nil {
		if recentOAuthCompletions.done(state) {
			writeOAuthHTML(w, http.StatusOK, "Authorization complete. You can close this window.")
			return
		}
		writeOAuthHTML(w, http.StatusBadRequest, "This authorization link is invalid or has expired. Please try again.")
		return
	}
	if p.AppID == managedMCPAppID {
		if d.managedMCP == nil {
			writeOAuthHTML(w, http.StatusServiceUnavailable, "Managed MCP servers are not configured.")
			return
		}
		view, found, gerr := d.managedMCP.Get(r.Context(), p.UserID, p.ServerID)
		if gerr != nil || !found || view.URL == "" {
			writeOAuthHTML(w, http.StatusBadRequest, "The server is no longer configured for OAuth.")
			return
		}
		ctx := mcpoauth.WithServerURL(r.Context(), view.URL)
		if err := d.mcpOAuth.Exchange(ctx, &schema.MCPAuthConfig{Type: "oauth2"}, p, code); err != nil {
			writeOAuthHTML(w, http.StatusBadGateway, "The provider rejected the authorization. Please try again.")
			return
		}
		recentOAuthCompletions.mark(state)
		writeOAuthHTML(w, http.StatusOK, "Authorization complete. You can close this window.")
		return
	}
	if p.AppID == githubWorkspaceAppID {
		cfg := &schema.MCPAuthConfig{
			Type:         "oauth2",
			Provider:     p.Provider,
			ClientID:     p.ClientID,
			ClientSecret: p.ClientSecret,
		}
		tok, xerr := d.mcpOAuth.ExchangeForPiece(r.Context(), cfg, p, code)
		if xerr != nil {
			writeOAuthHTML(w, http.StatusBadGateway, "The provider rejected the authorization. Please try again.")
			return
		}
		if serr := d.mcpOAuth.SetManual(r.Context(), p.UserID, p.Provider, tok); serr != nil {
			writeOAuthHTML(w, http.StatusInternalServerError, "Could not store the connection. Please try again.")
			return
		}
		recentOAuthCompletions.mark(state)
		writeOAuthHTML(w, http.StatusOK, "Authorization complete. You can close this window.")
		return
	}
	cfg, ok := d.mcpServerAuth(p.AppID, p.ServerID)
	if !ok {
		writeOAuthHTML(w, http.StatusBadRequest, "The server is no longer configured for OAuth.")
		return
	}
	if err := d.mcpOAuth.Exchange(r.Context(), cfg, p, code); err != nil {
		writeOAuthHTML(w, http.StatusBadGateway, "The provider rejected the authorization. Please try again.")
		return
	}
	d.mcpCatalog.invalidate(p.AppID)
	recentOAuthCompletions.mark(state)
	if p.ReturnTo != "" {
		http.Redirect(w, r, oauthReturnURL(p.ReturnTo, map[string]string{"connect_state": state, "connect_status": "connected"}), http.StatusSeeOther)
		return
	}
	writeOAuthHTML(w, http.StatusOK, "Authorization complete. You can close this window.")
}

var recentOAuthCompletions = &completedStates{seen: map[string]time.Time{}}

type completedStates struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func (c *completedStates) mark(state string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for s, t := range c.seen {
		if now.Sub(t) > 10*time.Minute {
			delete(c.seen, s)
		}
	}
	c.seen[state] = now
}

func (c *completedStates) done(state string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.seen[state]
	return ok && time.Since(t) <= 10*time.Minute
}

func (d *Daemon) mcpOAuthTokenSet(w http.ResponseWriter, r *http.Request) {
	if !d.oauthReady(w) {
		return
	}
	appID := chi.URLParam(r, "app_id")
	serverID := chi.URLParam(r, "server_id")
	userID := userIDOf(r.Context())
	cfg, ok := d.mcpServerAuth(appID, serverID)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "this server takes no user token")
		return
	}
	var req struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresAt    int64  `json:"expires_at"`
		ExpiresIn    int64  `json:"expires_in"`
		Scope        string `json:"scope"`
	}
	if err := readJSONLenient(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if req.AccessToken == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "access_token is required")
		return
	}
	tok := &mcpoauth.Token{
		AccessToken:  req.AccessToken,
		RefreshToken: req.RefreshToken,
		TokenType:    req.TokenType,
		ExpiresAt:    req.ExpiresAt,
		Scope:        req.Scope,
	}
	if tok.ExpiresAt == 0 && req.ExpiresIn > 0 {
		tok.ExpiresAt = time.Now().UTC().Unix() + req.ExpiresIn
	}
	provider := d.mcpOAuth.ProviderKeyResolved(r.Context(), cfg, appID, serverID)
	if err := d.mcpOAuth.SetManual(r.Context(), userID, provider, tok); err != nil {
		writeError(w, http.StatusInternalServerError, "token_set_failed", err.Error())
		return
	}
	d.mcpCatalog.invalidate(appID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (d *Daemon) mcpOAuthTokenRevoke(w http.ResponseWriter, r *http.Request) {
	if !d.oauthReady(w) {
		return
	}
	appID := chi.URLParam(r, "app_id")
	serverID := chi.URLParam(r, "server_id")
	userID := userIDOf(r.Context())
	cfg, ok := d.mcpServerAuth(appID, serverID)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "this server takes no user token")
		return
	}
	if err := d.mcpOAuth.Revoke(r.Context(), cfg, userID, appID, serverID); err != nil {
		writeError(w, http.StatusInternalServerError, "revoke_failed", err.Error())
		return
	}
	d.mcpCatalog.invalidate(appID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (d *Daemon) mcpPendingOAuth(w http.ResponseWriter, r *http.Request) {
	if !d.oauthReady(w) {
		return
	}
	appID := chi.URLParam(r, "app_id")
	userID := userIDOf(r.Context())
	pending := make([]map[string]any, 0)
	for serverID, sc := range d.mcpServers(appID) {
		if !sc.Auth.PerUser() {
			continue
		}
		provider := d.mcpOAuth.ProviderKeyResolved(r.Context(), sc.Auth, appID, serverID)
		if d.mcpOAuth.HasValidToken(r.Context(), userID, provider) {
			continue
		}
		entry := map[string]any{
			"server_id":      serverID,
			"provider":       provider,
			"requires_oauth": true,
		}
		if authURL, state, err := d.mcpOAuth.Authorize(r.Context(), sc.Auth, userID, appID, serverID); err == nil {
			d.setMCPOAuthCookie(w, r, state)
			entry["auth_url"] = authURL
		}
		pending = append(pending, entry)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pending": pending,
		"count":   len(pending),
	})
}

func writeOAuthHTML(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`<!doctype html><html><head><meta charset="utf-8">` +
		`<title>TideRT — Authorization</title></head>` +
		`<body style="font-family:system-ui,sans-serif;text-align:center;padding:3rem">` +
		`<p>` + html.EscapeString(message) + `</p>` +
		`<script>setTimeout(function(){try{window.close()}catch(e){}},1500)</script>` +
		`</body></html>`))
}
