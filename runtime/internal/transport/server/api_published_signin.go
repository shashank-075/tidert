package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/brand"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

// Sign-in of a project's end users (accounts of the apps built on TideRT):
// a code by e-mail, or Google. It proves who the person is and nothing more;
// what an account may do is the app's own business (its data, its functions).
func (d *Daemon) mountPublishedSignIn(r chi.Router) {
	r = r.With(d.panicRecoverer)
	r.Get("/api/public/projects/auth/config", d.signInConfig)
	r.Post("/api/public/projects/auth/email/start", d.signInEmailStart)
	r.Post("/api/public/projects/auth/email/verify", d.signInEmailVerify)
	r.Post("/api/public/projects/auth/refresh", d.signInRefresh)
	r.Post("/api/public/projects/auth/signout", d.signInSignOut)
	r.Post("/api/public/projects/auth/ticket", d.signInTicket)
	r.Get("/api/public/projects/auth/google/start", d.signInGoogleStart)
	r.Get("/api/public/projects/auth/google/callback", d.signInGoogleCallback)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (d *Daemon) signInKey() []byte {
	mac := hmac.New(sha256.New, d.signingKey())
	mac.Write([]byte("tide/public-api/sign-in/v1"))
	return mac.Sum(nil)
}

// signInLimiter: requests per client address and minute, bounded in memory.
type signInLimiter struct {
	mu     sync.Mutex
	window time.Time
	counts map[string]int
}

var signInLimits = &signInLimiter{counts: map[string]int{}}

func (l *signInLimiter) allow(key string, max int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Sub(l.window) > time.Minute || len(l.counts) > 50000 {
		l.window, l.counts = now, map[string]int{}
	}
	l.counts[key]++
	return l.counts[key] <= max
}

// signInClientIP: CF-Connecting-IP is believed only when a Cloudflare edge sent
// the request, which the HTTP adapter checks (a caller hitting the server
// directly could write any value).
func signInClientIP(r *http.Request) string { return clientIP(r) }

// signInProject resolves the project of a publishable key, from a browser on
// one of its sites (or from an app with no Origin, e.g. mobile).
func (d *Daemon) signInProject(w http.ResponseWriter, r *http.Request, rawKey string) (*models.PublicProject, *publicapi.Store, bool) {
	if d.cfg == nil || !d.cfg.PublicAPI.Enabled || d.gdb == nil {
		writeError(w, http.StatusNotFound, "not_found", "not available")
		return nil, nil, false
	}
	if !signInLimits.allow(signInClientIP(r), 30) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many attempts, wait a minute")
		return nil, nil, false
	}
	st := publicapi.New(d.gdb)
	p, kind, err := st.ResolveKey(r.Context(), strings.TrimSpace(rawKey))
	if err != nil || kind != publicapi.KeyPublic {
		if errors.Is(err, publicapi.ErrDisabled) {
			writeEndUserErr(w, err)
			return nil, nil, false
		}
		writeError(w, http.StatusUnauthorized, "unauthorized", "a valid pk_ key is required")
		return nil, nil, false
	}
	if o := r.Header.Get("Origin"); o != "" && !publicapi.AllowsOrigin(p, o) {
		writeError(w, http.StatusForbidden, "origin_not_allowed", "this site is not allowed for the project")
		return nil, nil, false
	}
	return p, st, true
}

func endUserView(u *models.PublicEndUser) map[string]any {
	return map[string]any{
		"id": publicapi.EndUserPrincipal(u), "email": u.Email, "name": u.Name, "picture": u.Picture,
		"provider": u.Provider, "claims": publicapi.ClaimsOf(u),
	}
}

// signedIn answers a sign-in: a short-lived token, the refresh token that keeps
// the person signed in, and who they are.
func (d *Daemon) signedIn(w http.ResponseWriter, r *http.Request, st *publicapi.Store, p *models.PublicProject, u *models.PublicEndUser, refresh string) {
	if refresh == "" {
		var err error
		if refresh, err = st.CreateSession(r.Context(), d.signInKey(), p.ID, u.ID); err != nil {
			writeEndUserErr(w, err)
			return
		}
	}
	exp := time.Now().Add(publicapi.TokenLifetime)
	tok := publicapi.MintEndUserToken(d.endUserTokenKey(), publicapi.EndUserClaims{ProjectID: p.ID, EndUserID: u.ID, Exp: exp.Unix(), Gen: u.TokenGen})
	writeJSON(w, http.StatusOK, map[string]any{
		"token": tok, "expires_at": rfc3339(exp), "refresh_token": refresh, "user": endUserView(u),
	})
}

// GET /api/public/projects/auth/config (X-Runtime-Key) — how people sign in here.
func (d *Daemon) signInConfig(w http.ResponseWriter, r *http.Request) {
	p, _, ok := d.signInProject(w, r, brand.Header(r.Header, "Key"))
	if !ok {
		return
	}
	methods := publicapi.SignInMethods(p)
	if methods == nil {
		methods = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"methods": methods, "guests": publicapi.SettingsOf(p).Guests, "name": p.Name})
}

// POST /api/public/projects/auth/email/start {email, locale?}
func (d *Daemon) signInEmailStart(w http.ResponseWriter, r *http.Request) {
	p, st, ok := d.signInProject(w, r, brand.Header(r.Header, "Key"))
	if !ok {
		return
	}
	if !publicapi.AllowsSignIn(p, publicapi.SignInEmail) {
		writeError(w, http.StatusForbidden, "method_disabled", "sign-in by e-mail is not enabled for this app")
		return
	}
	var req struct {
		Email  string `json:"email"`
		Locale string `json:"locale"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	email := publicapi.NormalizeEmail(req.Email)
	if email == "" {
		writeError(w, http.StatusBadRequest, "bad_email", "this e-mail address is not valid")
		return
	}
	code, err := st.StartCode(r.Context(), d.signInKey(), p.ID, publicapi.EmailExternalID(email))
	switch {
	case errors.Is(err, publicapi.ErrTooSoon):
		writeError(w, http.StatusTooManyRequests, "too_soon", "a code was just sent; wait 30 seconds before asking another")
		return
	case errors.Is(err, publicapi.ErrTooMany):
		writeError(w, http.StatusTooManyRequests, "too_many", "too many codes for this address; try again in an hour")
		return
	case err != nil:
		writeEndUserErr(w, err)
		return
	}
	if err := d.sendSignInCode(r.Context(), email, p.Name, code, req.Locale); err != nil {
		d.logger.Warn("sign-in: the code e-mail was not sent", "project", p.ID, "err", err)
		// 503, not 502: Cloudflare replaces an origin's 502 with its own page,
		// without the CORS headers, and the app would only see "Failed to fetch".
		writeError(w, http.StatusServiceUnavailable, "email_failed", "the code could not be sent; try again")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": true, "expires_in": int(publicapi.CodeLifetime.Seconds())})
}

// sendSignInCode e-mails the code through the platform's transactional e-mails.
func (d *Daemon) sendSignInCode(ctx context.Context, email, appName, code, locale string) error {
	authURL := strings.TrimRight(os.Getenv("TIDE_AUTH_URL"), "/")
	secret := strings.TrimSpace(os.Getenv("TIDE_INTERNAL_EVENTS_SECRET"))
	if authURL == "" || secret == "" {
		if os.Getenv("TIDE_DEV_LOG_SIGNIN_CODES") == "1" {
			d.logger.Info("sign-in code (development: e-mail not configured)", "email", email, "code", code)
			return nil
		}
		return errors.New("transactional e-mail is not configured")
	}
	if appName == "" {
		appName = brand.Name()
	}
	payload := map[string]any{
		"event_key": "app.sign_in_code", "to_email": email, "source": "daemon",
		"variables": map[string]any{"app_name": appName, "code": code, "minutes": int(publicapi.CodeLifetime.Minutes()), "display_name": email},
	}
	if locale = strings.TrimSpace(locale); locale != "" && len(locale) <= 10 {
		payload["locale"] = locale
	}
	body, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, authURL+"/internal/events/dispatch", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Runtime-Service-Token", secret)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var out struct {
		Sent bool `json:"sent"`
	}
	_ = json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&out)
	if res.StatusCode != http.StatusOK || !out.Sent {
		return fmt.Errorf("e-mail service: %s (sent=%v)", res.Status, out.Sent)
	}
	return nil
}

// POST /api/public/projects/auth/email/verify {email, code}
func (d *Daemon) signInEmailVerify(w http.ResponseWriter, r *http.Request) {
	p, st, ok := d.signInProject(w, r, brand.Header(r.Header, "Key"))
	if !ok {
		return
	}
	if !publicapi.AllowsSignIn(p, publicapi.SignInEmail) {
		writeError(w, http.StatusForbidden, "method_disabled", "sign-in by e-mail is not enabled for this app")
		return
	}
	var req struct {
		Email string `json:"email"`
		Code  string `json:"code"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	email := publicapi.NormalizeEmail(req.Email)
	if email == "" || !signInLimits.allow("verify:"+p.ID+":"+email, 10) {
		writeError(w, http.StatusUnauthorized, "bad_code", "wrong or expired code")
		return
	}
	if err := st.CheckCode(r.Context(), d.signInKey(), p.ID, publicapi.EmailExternalID(email), req.Code); err != nil {
		writeError(w, http.StatusUnauthorized, "bad_code", "wrong or expired code")
		return
	}
	u, err := st.EnsureEndUser(r.Context(), p.ID, publicapi.EmailExternalID(email), publicapi.UserManaged, email)
	if err != nil {
		writeEndUserErr(w, err)
		return
	}
	st.SetProfile(r.Context(), u.ID, publicapi.SignInEmail, "", "")
	u.Provider = publicapi.SignInEmail
	d.signedIn(w, r, st, p, u, "")
}

// POST /api/public/projects/auth/refresh {refresh_token} — stays signed in.
func (d *Daemon) signInRefresh(w http.ResponseWriter, r *http.Request) {
	p, st, ok := d.signInProject(w, r, brand.Header(r.Header, "Key"))
	if !ok {
		return
	}
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := readJSON(r, &req); err != nil || req.RefreshToken == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "refresh_token is required")
		return
	}
	uid, next, err := st.RotateSession(r.Context(), d.signInKey(), p.ID, req.RefreshToken)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "signed_out", "signed out; sign in again")
		return
	}
	u, err := st.EndUserByID(r.Context(), p.ID, uid)
	if err != nil {
		st.RevokeAll(r.Context(), p.ID, uid)
		writeError(w, http.StatusUnauthorized, "signed_out", "this account is disabled")
		return
	}
	d.signedIn(w, r, st, p, u, next)
}

// POST /api/public/projects/auth/signout {refresh_token}
func (d *Daemon) signInSignOut(w http.ResponseWriter, r *http.Request) {
	p, st, ok := d.signInProject(w, r, brand.Header(r.Header, "Key"))
	if !ok {
		return
	}
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	_ = readJSON(r, &req)
	if req.RefreshToken != "" {
		st.RevokeSession(r.Context(), d.signInKey(), p.ID, req.RefreshToken)
	}
	writeJSON(w, http.StatusOK, map[string]any{"signed_out": true})
}

// POST /api/public/projects/auth/ticket {ticket} — after a redirect sign-in.
func (d *Daemon) signInTicket(w http.ResponseWriter, r *http.Request) {
	p, st, ok := d.signInProject(w, r, brand.Header(r.Header, "Key"))
	if !ok {
		return
	}
	var req struct {
		Ticket string `json:"ticket"`
	}
	if err := readJSON(r, &req); err != nil || req.Ticket == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "ticket is required")
		return
	}
	uid, err := st.RedeemTicket(r.Context(), d.signInKey(), p.ID, req.Ticket)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "bad_ticket", "this sign-in link expired; sign in again")
		return
	}
	u, err := st.EndUserByID(r.Context(), p.ID, uid)
	if err != nil {
		writeEndUserErr(w, err)
		return
	}
	d.signedIn(w, r, st, p, u, "")
}

// ── Google ──────────────────────────────────────────────────────────────

type googleSignIn struct{ clientID, secret, callback string }

func (d *Daemon) googleSignInConfig() *googleSignIn {
	g := &googleSignIn{
		clientID: strings.TrimSpace(os.Getenv("TIDE_APP_GOOGLE_CLIENT_ID")),
		secret:   strings.TrimSpace(os.Getenv("TIDE_APP_GOOGLE_CLIENT_SECRET")),
	}
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("TIDE_PUBLIC_API_URL")), "/")
	if base == "" {
		base = d.publicAPIBase()
	}
	g.callback = base + "/api/public/projects/auth/google/callback"
	if g.clientID == "" || g.secret == "" {
		return nil
	}
	return g
}

const googleStateCookie = "dg_google_signin"

type googleState struct {
	Project  string `json:"p"`
	Redirect string `json:"r"`
	Nonce    string `json:"n"`
	Exp      int64  `json:"e"`
}

func (d *Daemon) signState(s googleState) string {
	raw, _ := json.Marshal(s)
	body := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, d.signInKey())
	mac.Write([]byte("google-state:" + body))
	return body + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (d *Daemon) readState(v string) (googleState, bool) {
	var s googleState
	body, sig, ok := strings.Cut(v, ".")
	if !ok {
		return s, false
	}
	mac := hmac.New(sha256.New, d.signInKey())
	mac.Write([]byte("google-state:" + body))
	got, err := base64.RawURLEncoding.Strict().DecodeString(sig)
	if err != nil || !hmac.Equal(got, mac.Sum(nil)) {
		return s, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(body)
	if err != nil || json.Unmarshal(raw, &s) != nil || time.Now().Unix() > s.Exp {
		return s, false
	}
	return s, true
}

func (d *Daemon) pkceVerifier(nonce string) string {
	mac := hmac.New(sha256.New, d.signInKey())
	mac.Write([]byte("pkce:" + nonce))
	return hex.EncodeToString(mac.Sum(nil))
}

// signInRedirect: where Google may send the person back — a page of one of the
// project's own sites, never anywhere else.
func signInRedirect(p *models.PublicProject, raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", false
	}
	if !publicapi.AllowsOrigin(p, u.Scheme+"://"+u.Host) {
		return "", false
	}
	u.Fragment = ""
	return u.String(), true
}

// GET /api/public/projects/auth/google/start?key=pk_…&redirect=<page of the app>
func (d *Daemon) signInGoogleStart(w http.ResponseWriter, r *http.Request) {
	p, _, ok := d.signInProject(w, r, r.URL.Query().Get("key"))
	if !ok {
		return
	}
	g := d.googleSignInConfig()
	if g == nil || !publicapi.AllowsSignIn(p, publicapi.SignInGoogle) {
		writeError(w, http.StatusForbidden, "method_disabled", "sign-in with Google is not enabled for this app")
		return
	}
	redirect, ok := signInRedirect(p, r.URL.Query().Get("redirect"))
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_redirect", "redirect must be a page of one of the project's sites")
		return
	}
	nonce := randomHex(16)
	state := d.signState(googleState{Project: p.ID, Redirect: redirect, Nonce: nonce, Exp: time.Now().Add(10 * time.Minute).Unix()})
	http.SetCookie(w, &http.Cookie{
		Name: googleStateCookie, Value: nonce, Path: "/api/public/projects/auth/google", MaxAge: 600,
		HttpOnly: true, Secure: strings.HasPrefix(g.callback, "https://"), SameSite: http.SameSiteLaxMode,
	})
	sum := sha256.Sum256([]byte(d.pkceVerifier(nonce)))
	q := url.Values{
		"client_id": {g.clientID}, "redirect_uri": {g.callback}, "response_type": {"code"},
		"scope": {"openid email profile"}, "state": {state}, "prompt": {"select_account"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
	}
	http.Redirect(w, r, "https://accounts.google.com/o/oauth2/v2/auth?"+q.Encode(), http.StatusFound)
}

// GET /api/public/projects/auth/google/callback — back to the app's page with
// a one-time ticket in the fragment (never sent to any server).
func (d *Daemon) signInGoogleCallback(w http.ResponseWriter, r *http.Request) {
	s, ok := d.readState(r.URL.Query().Get("state"))
	c, err := r.Cookie(googleStateCookie)
	if !ok || err != nil || !hmac.Equal([]byte(c.Value), []byte(s.Nonce)) {
		writeError(w, http.StatusBadRequest, "bad_state", "this sign-in expired or was not started here; try again")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: googleStateCookie, Value: "", Path: "/api/public/projects/auth/google", MaxAge: -1, HttpOnly: true, Secure: r.TLS != nil || strings.HasPrefix(d.publicAPIBase(), "https://"), SameSite: http.SameSiteLaxMode})
	back := func(key, val string) {
		http.Redirect(w, r, s.Redirect+"#"+key+"="+url.QueryEscape(val), http.StatusFound)
	}
	g := d.googleSignInConfig()
	if g == nil || d.gdb == nil {
		back("signin_error", "unavailable")
		return
	}
	if r.URL.Query().Get("error") != "" {
		back("signin_error", "cancelled")
		return
	}
	st := publicapi.New(d.gdb)
	p, err := st.ProjectByID(r.Context(), s.Project)
	if err != nil || !publicapi.AllowsSignIn(p, publicapi.SignInGoogle) {
		back("signin_error", "unavailable")
		return
	}
	if _, ok := signInRedirect(p, s.Redirect); !ok {
		writeError(w, http.StatusBadRequest, "bad_redirect", "this site is no longer allowed")
		return
	}
	who, err := googleIdentity(r.Context(), g, r.URL.Query().Get("code"), d.pkceVerifier(s.Nonce))
	if err != nil {
		d.logger.Warn("sign-in: Google refused", "project", p.ID, "err", err)
		back("signin_error", "google_failed")
		return
	}
	u, err := st.EnsureEndUser(r.Context(), p.ID, publicapi.EmailExternalID(who.Email), publicapi.UserManaged, who.Email)
	if err != nil {
		code := "failed"
		if errors.Is(err, publicapi.ErrDisabled) {
			code = "disabled"
		}
		back("signin_error", code)
		return
	}
	st.SetProfile(r.Context(), u.ID, publicapi.SignInGoogle, who.Name, who.Picture)
	ticket, err := st.CreateTicket(r.Context(), d.signInKey(), p.ID, u.ID)
	if err != nil {
		back("signin_error", "failed")
		return
	}
	back("signin", ticket)
}

type googleWho struct {
	Email, Name, Picture string
}

func googleIdentity(ctx context.Context, g *googleSignIn, code, verifier string) (googleWho, error) {
	var who googleWho
	if code == "" {
		return who, errors.New("no code")
	}
	form := url.Values{
		"code": {code}, "client_id": {g.clientID}, "client_secret": {g.secret},
		"redirect_uri": {g.callback}, "grant_type": {"authorization_code"}, "code_verifier": {verifier},
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth2.googleapis.com/token", strings.NewReader(form.Encode()))
	if err != nil {
		return who, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return who, err
	}
	defer res.Body.Close()
	var tok struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&tok); err != nil || tok.IDToken == "" {
		return who, fmt.Errorf("token exchange: %s %s", res.Status, tok.Error)
	}
	// Received straight from Google over TLS with our secret: its claims are
	// Google's own (no signature check needed), but they must be for us.
	parts := strings.Split(tok.IDToken, ".")
	if len(parts) != 3 {
		return who, errors.New("bad id_token")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return who, err
	}
	var c struct {
		Aud           string `json:"aud"`
		Iss           string `json:"iss"`
		Exp           int64  `json:"exp"`
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Name          string `json:"name"`
		Picture       string `json:"picture"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return who, err
	}
	if c.Aud != g.clientID || (c.Iss != "https://accounts.google.com" && c.Iss != "accounts.google.com") || time.Now().Unix() > c.Exp {
		return who, errors.New("id_token not for this client")
	}
	email := publicapi.NormalizeEmail(c.Email)
	if email == "" || !c.EmailVerified {
		return who, errors.New("google account without a verified e-mail")
	}
	return googleWho{Email: email, Name: c.Name, Picture: c.Picture}, nil
}

// runSignInPrune drops dead codes, tickets and sessions once a day.
func (d *Daemon) runSignInPrune(ctx context.Context) {
	if d.cfg == nil || !d.cfg.PublicAPI.Enabled || d.gdb == nil {
		return
	}
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if d.leads(ctx, "signin-prune", 72*time.Hour) {
				publicapi.New(d.gdb).PruneCodes(ctx)
			}
		}
	}
}
