package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	"github.com/tidert/tidert/runtime/internal/platform/brand"
	"github.com/tidert/tidert/runtime/internal/transport/server/mcpoauth"
)

const (
	v1TokenDefaultTTL = 3600
	v1TokenMinTTL     = 60
	v1TokenMaxTTL     = 86400
)

type v1MCPTokenInput struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresAt    int64  `json:"expires_at"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

type v1MintTokenReq struct {
	Email        *string                    `json:"email"`
	Name         *string                    `json:"name"`
	Claims       *map[string]any            `json:"claims"`
	TTL          int                        `json:"ttl"`
	Agents       []string                   `json:"agents"`
	AllowWorkdir bool                       `json:"allow_workdir"`
	MCPTokens    map[string]v1MCPTokenInput `json:"mcp_tokens"`
}

func (d *Daemon) v1EndUserPrincipal(r *http.Request, tok string) (*v1Principal, *v1Problem) {
	if brand.User(r.Header) != "" {
		return nil, &v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: v1UserHeader + " is only for project keys (sk_)", Fields: map[string]string{v1UserHeader: "not allowed"}}
	}
	claims, err := publicapi.VerifyEndUserToken(d.endUserTokenKey(), tok, time.Now())
	if err != nil {
		return nil, &v1Problem{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "invalid, expired or revoked token"}
	}
	if d.cfg == nil || !d.cfg.PublicAPI.Enabled || d.gdb == nil {
		return nil, &v1Problem{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "projects are not available on this server", RetryAfter: 30}
	}
	st := publicapi.New(d.gdb)
	proj, err := st.ProjectByID(r.Context(), claims.ProjectID)
	if errors.Is(err, publicapi.ErrDisabled) {
		return nil, &v1Problem{Status: http.StatusForbidden, Code: "project_disabled", Message: "this project is disabled"}
	}
	if err != nil || proj == nil {
		return nil, &v1Problem{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "invalid, expired or revoked token"}
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if !publicapi.AllowsOrigin(proj, origin) {
			return nil, &v1Problem{Status: http.StatusForbidden, Code: "origin_not_allowed", Message: "this origin is not allowed for this project"}
		}
	}
	u, err := st.EndUserByID(r.Context(), proj.ID, claims.EndUserID)
	if errors.Is(err, publicapi.ErrDisabled) {
		return nil, &v1Problem{Status: http.StatusForbidden, Code: "user_disabled", Message: "this user is disabled"}
	}
	if err != nil || u == nil || claims.Gen != u.TokenGen {
		return nil, &v1Problem{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "invalid, expired or revoked token"}
	}
	return &v1Principal{
		Kind:          v1Project,
		ClientToken:   true,
		AllowWorkdir:  claims.AllowWorkdir && !d.isolatesAgents() && proj.OwnerScope == publicapi.OperatorScope,
		AllowedAgents: claims.Agents(),
		Scope:         "u:" + proj.ID + ":" + u.ID,
		Project:       proj,
		User:          u,
		bearer:        tok,
	}, nil
}

func (d *Daemon) v1MintUserToken(w http.ResponseWriter, r *http.Request) {
	var req v1MintTokenReq
	if r.ContentLength > 0 && !v1Decode(w, r, &req) {
		return
	}
	ttl := req.TTL
	if ttl == 0 {
		ttl = v1TokenDefaultTTL
	}
	if ttl < v1TokenMinTTL || ttl > v1TokenMaxTTL {
		v1Invalid(w, r, "ttl", "60 to 86400 seconds")
		return
	}
	p, u, ok := d.v1PathUser(w, r, true)
	if !ok {
		return
	}
	if u.Kind != publicapi.UserToken {
		v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "user_conflict", Message: "this user signs in by themselves; the API mints tokens only for users it names"})
		return
	}
	if u.Disabled {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "user_disabled", Message: "this user is disabled"})
		return
	}
	if req.AllowWorkdir && (d.isolatesAgents() || p.Project == nil || p.Project.OwnerScope != publicapi.OperatorScope) {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "workdir_forbidden", Message: "allow_workdir is only available for local operator keys on a single-user daemon"})
		return
	}
	projectAgents := publicapi.AgentsOf(p.Project)
	var narrowed []string
	if len(req.Agents) > 0 {
		if len(req.Agents) > 100 {
			v1Invalid(w, r, "agents", "at most 100 agent ids")
			return
		}
		for _, a := range req.Agents {
			a = strings.TrimSpace(a)
			if !v1AgentRe.MatchString(a) || !slices.Contains(projectAgents, a) {
				v1Invalid(w, r, "agents", "each agent must be exposed by this project")
				return
			}
			if !slices.Contains(narrowed, a) {
				narrowed = append(narrowed, a)
			}
		}
	}
	st := publicapi.New(d.gdb)
	if req.Email != nil || req.Name != nil {
		if err := st.SetEndUserProfile(r.Context(), p.Project.ID, u.ID, req.Email, req.Name); err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "email must be a valid address; name at most 200 characters", Fields: map[string]string{"email": "valid address", "name": "at most 200 characters"}})
			return
		}
	}
	if !v1SetClaims(w, r, st, p.Project.ID, u.ID, req.Claims) {
		return
	}
	targetAgents := projectAgents
	if len(narrowed) > 0 {
		targetAgents = narrowed
	}
	if len(req.MCPTokens) > 0 {
		if err := d.depositUserMCPTokens(r.Context(), publicapi.EndUserPrincipal(u), targetAgents, req.MCPTokens); err != nil {
			v1Invalid(w, r, "mcp_tokens", err.Error())
			return
		}
	}
	fresh, _ := st.EndUserByID(r.Context(), p.Project.ID, u.ID)
	if fresh == nil {
		fresh = u
	}
	exp := time.Now().Add(time.Duration(ttl) * time.Second)
	tok := publicapi.MintEndUserToken(d.endUserTokenKey(), publicapi.EndUserClaims{
		ProjectID:    p.Project.ID,
		EndUserID:    fresh.ID,
		Exp:          exp.Unix(),
		Gen:          fresh.TokenGen,
		AgentsCSV:    strings.Join(narrowed, ","),
		AllowWorkdir: req.AllowWorkdir,
	})
	out := map[string]any{
		"token":      tok,
		"token_type": "Bearer",
		"expires_in": ttl,
		"expires_at": v1Time(exp),
		"user":       v1UserOf(fresh, p.UserCreated),
	}
	if len(narrowed) > 0 {
		out["agents"] = narrowed
	}
	if req.AllowWorkdir {
		out["allow_workdir"] = true
	}
	v1OK(w, http.StatusCreated, out)
}

func (d *Daemon) prepareExchangedMCPTokens(ctx context.Context, userID, raw string) (func(context.Context) error, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var tokens map[string]v1MCPTokenInput
	if err := dec.Decode(&tokens); err != nil {
		return nil, errors.New("mcp_tokens must be a JSON object mapping server or agent/server to token details")
	}
	is := d.hostIssuer(userID)
	if is == nil || len(is.Apps) == 0 {
		return nil, errors.New("mcp_tokens are accepted only for users of an identity provider whose agents are configured")
	}
	plan, err := d.planUserMCPTokens(ctx, is.Apps, tokens)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) error { return d.storeUserMCPTokens(ctx, userID, plan) }, nil
}

type mcpDeposit struct {
	key      string
	appID    string
	provider string
	tok      *mcpoauth.Token
}

func (d *Daemon) depositUserMCPTokens(ctx context.Context, userID string, defaultAgents []string, tokens map[string]v1MCPTokenInput) error {
	plan, err := d.planUserMCPTokens(ctx, defaultAgents, tokens)
	if err != nil {
		return err
	}
	return d.storeUserMCPTokens(ctx, userID, plan)
}

// planUserMCPTokens checks every token before any is stored, so a request
// with one bad entry writes nothing.
func (d *Daemon) planUserMCPTokens(ctx context.Context, defaultAgents []string, tokens map[string]v1MCPTokenInput) ([]mcpDeposit, error) {
	if len(tokens) == 0 {
		return nil, nil
	}
	if len(tokens) > 32 {
		return nil, errors.New("at most 32 MCP server tokens per request")
	}
	var plan []mcpDeposit
	for key, in := range tokens {
		if strings.TrimSpace(in.AccessToken) == "" {
			return nil, fmt.Errorf("%s: access_token is required", key)
		}
		if in.ExpiresIn < 0 || in.ExpiresIn > 365*86400 {
			return nil, fmt.Errorf("%s: invalid expires_in", key)
		}
		var apps []string
		serverID := strings.TrimSpace(key)
		if appPart, srvPart, hasSlash := strings.Cut(serverID, "/"); hasSlash {
			if appPart == "" || srvPart == "" {
				return nil, fmt.Errorf("%s: expected server or agent/server", key)
			}
			if len(defaultAgents) > 0 && !slices.Contains(defaultAgents, appPart) {
				return nil, fmt.Errorf("%s: agent %s is not allowed", key, appPart)
			}
			apps = []string{appPart}
			serverID = srvPart
		} else {
			apps = defaultAgents
		}
		if len(apps) == 0 {
			return nil, fmt.Errorf("%s: specify agent/server", key)
		}
		matched := 0
		for _, appID := range apps {
			cfg, ok := d.mcpServerAuth(appID, serverID)
			if !ok {
				continue
			}
			if d.mcpOAuth == nil {
				return nil, errors.New("MCP OAuth storage is not configured on this runtime")
			}
			tok := &mcpoauth.Token{
				AccessToken:  in.AccessToken,
				RefreshToken: in.RefreshToken,
				TokenType:    in.TokenType,
				ExpiresAt:    in.ExpiresAt,
				Scope:        in.Scope,
			}
			if tok.ExpiresAt == 0 && in.ExpiresIn > 0 {
				tok.ExpiresAt = time.Now().UTC().Unix() + in.ExpiresIn
			}
			plan = append(plan, mcpDeposit{key: key, appID: appID, provider: d.mcpOAuth.ProviderKeyResolved(ctx, cfg, appID, serverID), tok: tok})
			matched++
		}
		if matched == 0 {
			return nil, fmt.Errorf("%s: no matching MCP server accepts user tokens", key)
		}
	}
	return plan, nil
}

func (d *Daemon) storeUserMCPTokens(ctx context.Context, userID string, plan []mcpDeposit) error {
	for _, dep := range plan {
		if err := d.mcpOAuth.SetManual(ctx, userID, dep.provider, dep.tok); err != nil {
			return fmt.Errorf("%s: could not store token", dep.key)
		}
		if d.mcpCatalog != nil {
			d.mcpCatalog.invalidate(dep.appID)
		}
	}
	return nil
}

func (d *Daemon) v1MePayload(r *http.Request) map[string]any {
	p := v1PrincipalOf(r.Context())
	out := map[string]any{"kind": p.Kind}
	if p.ClientToken {
		out["client_token"] = true
	}
	if d.v1PrincipalAllowsWorkdir(r.Context(), p) {
		out["allow_workdir"] = true
	}
	if len(p.AllowedAgents) > 0 {
		out["agents"] = p.AllowedAgents
	}
	if p.Project != nil {
		out["project"] = map[string]any{"id": p.Project.ID, "name": p.Project.Name}
	}
	if p.Account != "" {
		out["account"] = map[string]any{"id": p.Account}
	}
	if p.User != nil {
		out["user"] = v1UserOf(p.User, p.UserCreated)
	}
	if caller := v1Caller(p); caller != "" {
		if tz := d.userTimezone(r.Context(), caller); tz != "" {
			out["timezone"] = tz
		}
		if loc := d.storedUserLocale(caller); loc != "" {
			out["locale"] = loc
		}
	}
	if p.Project != nil && p.User != nil && d.gdb != nil {
		if view, err := publicapi.New(d.gdb).UserPlan(r.Context(), p.Project, p.User, time.Now()); err == nil {
			out["plan"] = map[string]any{
				"key":      view.Plan,
				"name":     view.Name,
				"until":    view.Until,
				"features": view.Features,
				"usage":    view.Usage,
			}
		}
	}
	return out
}

func (d *Daemon) v1PatchMe(w http.ResponseWriter, r *http.Request) {
	if !v1NeedUser(w, r) {
		return
	}
	var req struct {
		Timezone *string `json:"timezone"`
		Locale   *string `json:"locale"`
	}
	if !v1Decode(w, r, &req) {
		return
	}
	caller := v1Caller(v1PrincipalOf(r.Context()))
	if req.Timezone != nil {
		tz := strings.TrimSpace(*req.Timezone)
		if tz != "" {
			if _, err := time.LoadLocation(tz); err != nil {
				v1Invalid(w, r, "timezone", "an IANA time zone name such as Europe/Paris or UTC")
				return
			}
		}
		if err := d.storeUserTZ(r.Context(), caller, tz, tz != ""); err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
			return
		}
	}
	if req.Locale != nil {
		loc := strings.TrimSpace(*req.Locale)
		if loc != "" && !validLocaleTag(loc) {
			v1Invalid(w, r, "locale", "a BCP 47 language tag such as en, fr or fr-FR")
			return
		}
		if loc != "" {
			d.rememberUserLocale(caller, loc)
		} else {
			d.clearUserLocale(r.Context(), caller)
		}
	}
	v1OK(w, http.StatusOK, d.v1MePayload(r))
}
