package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/brand"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

// mountPublishedPublic registers the two token desks of TideRT-as-a-backend.
// They sit outside the TideRT-JWT group: a project key authenticates them.
// Called only when public_api.enabled is on.
func (d *Daemon) mountPublishedPublic(r chi.Router) {
	r.With(d.panicRecoverer).Post("/api/public/projects/token", d.publishedTokenExchange)
	r.With(d.panicRecoverer).Post("/api/public/projects/guest", d.publishedGuestToken)
	r.With(d.panicRecoverer).Get("/api/public/projects/me/plan", d.publicMyPlan)
	d.mountPublishedSignIn(r)
}

func (d *Daemon) endUserTokenKey() []byte { return publicapi.DeriveTokenKey(d.signingKey()) }

// exchangeCredential is the bearer exchanger of the authenticated API: dk_ keys
// exactly as before, plus end-user tokens when public_api is on.
func (d *Daemon) exchangeCredential(ctx context.Context, raw string) (*apiKeyIdentity, error) {
	if strings.HasPrefix(raw, publicapi.TokenPrefix) {
		if d.cfg == nil || !d.cfg.PublicAPI.Enabled || d.gdb == nil {
			return nil, publicapi.ErrBadToken
		}
		return d.exchangeEndUserToken(ctx, raw)
	}
	return d.exchangeAPIKey(ctx, raw)
}

// exchangeEndUserToken turns an end-user token into the visitor identity the
// embed guard already enforces, widened to the project's agents. No gateway
// token: until the project has its own prepaid account, a turn fails closed
// instead of billing the creator.
func (d *Daemon) exchangeEndUserToken(ctx context.Context, raw string) (*apiKeyIdentity, error) {
	c, err := publicapi.VerifyEndUserToken(d.endUserTokenKey(), raw, time.Now())
	if err != nil {
		return nil, err
	}
	st := publicapi.New(d.gdb)
	p, err := st.ProjectByID(ctx, c.ProjectID)
	if err != nil {
		return nil, err
	}
	u, err := st.EndUserByID(ctx, p.ID, c.EndUserID)
	if err != nil {
		return nil, err
	}
	if c.Gen != u.TokenGen {
		return nil, publicapi.ErrExpiredToken
	}
	owner := strings.TrimPrefix(p.OwnerScope, "user:")
	apps := publicapi.AgentsOf(p)
	if narrowed := c.Agents(); len(narrowed) > 0 {
		filtered := make([]string, 0, len(narrowed))
		for _, a := range narrowed {
			for _, allowed := range apps {
				if a == allowed {
					filtered = append(filtered, a)
					break
				}
			}
		}
		apps = filtered
	}
	if p.OwnerScope == publicapi.OperatorScope {
		owner = d.operatorOwner(ctx, apps)
	}
	if owner == "" || owner == p.OwnerScope || len(apps) == 0 {
		return nil, publicapi.ErrDisabled
	}
	claims := &VerifierClaims{
		UserID:    publicapi.EndUserPrincipal(u),
		Email:     u.Email,
		Name:      u.Name,
		ExpiresAt: time.Unix(c.Exp, 0),
		Raw: map[string]any{
			"token_use": "embed_user", "owner": owner, "project": p.ID,
			"apps": apps, "connectors": publicapi.SettingsOf(p).Connectors,
		},
	}
	if u.BilledTo != "" {
		// Nobody pays for the messages of a user who is disabled or gone.
		payer, err := st.EndUserByID(ctx, p.ID, u.BilledTo)
		if err != nil {
			return nil, err
		}
		claims.Billed = &billedUser{ID: publicapi.EndUserPrincipal(payer), Email: payer.Email, Name: payer.Name}
	}
	return &apiKeyIdentity{Claims: claims}, nil
}

func (d *Daemon) operatorOwner(ctx context.Context, apps []string) string {
	if d.appMgr == nil {
		return ""
	}
	installed := false
	for _, id := range apps {
		if ra, err := d.appMgr.Get(ctx, id); err == nil && ra != nil && ra.Meta != nil {
			installed = true
			if ra.Meta.PublisherUserID != "" {
				return ra.Meta.PublisherUserID
			}
			if ra.Meta.OwnerUserID != "" {
				return ra.Meta.OwnerUserID
			}
		}
	}
	if installed && (d.cfg == nil || !d.cfg.Auth.Enabled) {
		return "local"
	}
	return ""
}

func (d *Daemon) issueEndUserToken(w http.ResponseWriter, p *models.PublicProject, u *models.PublicEndUser) {
	exp := time.Now().Add(publicapi.TokenLifetime)
	tok := publicapi.MintEndUserToken(d.endUserTokenKey(), publicapi.EndUserClaims{
		ProjectID: p.ID, EndUserID: u.ID, Exp: exp.Unix(), Gen: u.TokenGen,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"token": tok, "expires_at": rfc3339(exp), "end_user_id": u.ID,
	})
}

func bearerOf(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func writeEndUserErr(w http.ResponseWriter, err error) {
	if errors.Is(err, publicapi.ErrDisabled) {
		writeError(w, http.StatusForbidden, "disabled", "this project or user is disabled")
		return
	}
	if errors.Is(err, publicapi.ErrBadInput) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid value")
		return
	}
	writeInternalErr(w, err)
}

// publishedTokenExchange: the creator's SERVER trades its sk_ and one of its own
// user ids for a short-lived end-user token. Refused from a browser.
func (d *Daemon) publishedTokenExchange(w http.ResponseWriter, r *http.Request) {
	if d.gdb == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "database not ready")
		return
	}
	if r.Header.Get("Origin") != "" {
		writeError(w, http.StatusForbidden, "server_only", "secret keys are server-side only; never call this from a browser")
		return
	}
	st := publicapi.New(d.gdb)
	p, kind, err := st.ResolveKey(r.Context(), bearerOf(r))
	if err != nil || kind != publicapi.KeySecret {
		if errors.Is(err, publicapi.ErrDisabled) {
			writeEndUserErr(w, err)
			return
		}
		writeError(w, http.StatusUnauthorized, "unauthorized", "a valid sk_ key is required")
		return
	}
	var req struct {
		UserID string `json:"user_id"`
		Email  string `json:"email"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if !publicapi.ValidExternalID(strings.TrimSpace(req.UserID)) {
		writeError(w, http.StatusBadRequest, "bad_request", "user_id: 1 to 128 characters among letters, digits and . _ : @ + -")
		return
	}
	if !withinLimit("sk-exchange:"+p.ID, envLimit("TIDE_TOKEN_EXCHANGES_PER_PROJECT_MIN", 0), time.Minute) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many token requests for this project; retry in a minute")
		return
	}
	u, err := st.EnsureEndUser(r.Context(), p.ID, req.UserID, publicapi.UserToken, req.Email)
	if err != nil {
		writeEndUserErr(w, err)
		return
	}
	d.issueEndUserToken(w, p, u)
}

// publishedGuestToken: a browser on an allowed origin gets a guest token with
// the project's pk_, when the project allows guests.
func (d *Daemon) publishedGuestToken(w http.ResponseWriter, r *http.Request) {
	if d.gdb == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "database not ready")
		return
	}
	st := publicapi.New(d.gdb)
	p, kind, err := st.ResolveKey(r.Context(), strings.TrimSpace(brand.Header(r.Header, "Key")))
	if err != nil || kind != publicapi.KeyPublic {
		if errors.Is(err, publicapi.ErrDisabled) {
			writeEndUserErr(w, err)
			return
		}
		writeError(w, http.StatusUnauthorized, "unauthorized", "a valid pk_ key is required")
		return
	}
	if !publicapi.AllowsOrigin(p, r.Header.Get("Origin")) {
		writeError(w, http.StatusForbidden, "origin_not_allowed", "this site is not allowed for the project")
		return
	}
	if !publicapi.SettingsOf(p).Guests {
		writeError(w, http.StatusForbidden, "guests_disabled", "this project does not allow guests")
		return
	}
	var req struct {
		DeviceID string `json:"device_id"`
	}
	secret := ""
	if err := readJSON(r, &req); err == nil {
		secret = strings.TrimSpace(req.DeviceID)
	}
	// The device secret is a bearer secret (a random UUID kept by the browser):
	// short or guessable values are refused.
	if len(secret) < 32 || len(secret) > 128 {
		writeError(w, http.StatusBadRequest, "bad_request", "device_id must be a random value of 32 to 128 characters")
		return
	}
	ip := clientIP(r)
	if !publicFormLimiter.allow("guest-ip:"+p.ID+":"+ip, envLimit("TIDE_GUEST_TOKENS_PER_IP_10MIN", 120), 10*time.Minute) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests, wait a few minutes")
		return
	}
	extID := publicapi.GuestExternalID(secret)
	if _, err := st.FindEndUser(r.Context(), p.ID, extID); errors.Is(err, publicapi.ErrNotFound) {
		// Guests made before the device secret was hashed: moved to the hash on sight.
		if old, err := st.FindEndUser(r.Context(), p.ID, "guest:"+secret); err == nil && old.Kind == publicapi.UserGuest {
			if err := st.RenameEndUser(r.Context(), old.ID, extID); err != nil {
				writeInternalErr(w, err)
				return
			}
		} else if !publicFormLimiter.allow("guest-new-ip:"+p.ID+":"+ip, envLimit("TIDE_NEW_GUESTS_PER_IP_HOUR", 30), time.Hour) ||
			!publicFormLimiter.allow("guest-new:"+p.ID, envLimit("TIDE_NEW_GUESTS_PER_PROJECT_HOUR", 500), time.Hour) {
			writeError(w, http.StatusTooManyRequests, "rate_limited", "too many new visitors right now, try again later")
			return
		}
	}
	u, err := st.EnsureEndUser(r.Context(), p.ID, extID, publicapi.UserGuest, "")
	if err != nil {
		writeEndUserErr(w, err)
		return
	}
	d.issueEndUserToken(w, p, u)
}
