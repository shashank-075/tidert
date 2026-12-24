package server

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

// The users of a project, named by the creator's own ids. Project keys only.

func v1UserOf(u *models.PublicEndUser, created bool) map[string]any {
	out := map[string]any{
		"id": u.ExternalID, "email": u.Email, "name": u.Name, "disabled": u.Disabled,
		"created_at": v1Time(u.CreatedAt), "plan": u.PlanKey, "claims": publicapi.ClaimsOf(u),
	}
	if u.PlanUntil != nil {
		out["plan_until"] = v1Time(*u.PlanUntil)
	}
	if u.LastSeenAt != nil {
		out["last_seen_at"] = v1Time(*u.LastSeenAt)
	}
	if created {
		out["created"] = true
	}
	return out
}

func v1ProjectOnly(w http.ResponseWriter, r *http.Request) *v1Principal {
	p := v1PrincipalOf(r.Context())
	if p.Kind != v1Project || p.ClientToken {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "project_key_required", Message: "users belong to a project: use the project's secret key (sk_)"})
		return nil
	}
	return p
}

// v1PathUser loads the user named in the path; create makes it on first sight.
func (d *Daemon) v1PathUser(w http.ResponseWriter, r *http.Request, create bool) (*v1Principal, *models.PublicEndUser, bool) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return nil, nil, false
	}
	ext := chi.URLParam(r, "user")
	if !publicapi.ValidExternalID(ext) {
		v1Invalid(w, r, "user", "1 to 128 characters among letters, digits and . _ : @ + -")
		return nil, nil, false
	}
	st := publicapi.New(d.gdb)
	u, err := st.FindEndUser(r.Context(), p.Project.ID, ext)
	created := false
	if errors.Is(err, publicapi.ErrNotFound) && create {
		u, err = st.EnsureEndUser(r.Context(), p.Project.ID, ext, publicapi.UserToken, "")
		created = err == nil
	}
	if prob := v1UserErr(err); prob != nil && !(errors.Is(err, publicapi.ErrDisabled) && u != nil) {
		v1Fail(w, r, *prob)
		return nil, nil, false
	}
	if created {
		p.UserCreated = true
	}
	return p, u, true
}

func (d *Daemon) v1ListUsers(w http.ResponseWriter, r *http.Request) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return
	}
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			v1Invalid(w, r, "limit", "1 to 100")
			return
		}
		limit = n
	}
	cursor := r.URL.Query().Get("cursor")
	if len(cursor) > 64 {
		v1Invalid(w, r, "cursor", "use next_cursor from the previous page")
		return
	}
	users, more, err := publicapi.New(d.gdb).PageEndUsers(r.Context(), p.Project.ID, cursor, limit)
	if errors.Is(err, publicapi.ErrBadInput) {
		v1Invalid(w, r, "cursor", "use next_cursor from the previous page")
		return
	}
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	data := make([]map[string]any, 0, len(users))
	for i := range users {
		data = append(data, v1UserOf(&users[i], false))
	}
	var next any
	if more {
		next = users[len(users)-1].ID
	}
	v1OK(w, http.StatusOK, map[string]any{"data": data, "next_cursor": next})
}

type v1UserReq struct {
	Email    *string         `json:"email"`
	Name     *string         `json:"name"`
	Disabled *bool           `json:"disabled"`
	Claims   *map[string]any `json:"claims"`
}

// v1SetClaims replaces the user's labels: facts only the creator's server may
// state (a tier, a role, a company), which the agent and the app's code trust.
func v1SetClaims(w http.ResponseWriter, r *http.Request, st *publicapi.Store, projectID, userID string, claims *map[string]any) bool {
	if claims == nil {
		return true
	}
	err := st.SetClaims(r.Context(), projectID, userID, *claims)
	switch {
	case err == nil:
		return true
	case errors.Is(err, publicapi.ErrClaimsLarge), errors.Is(err, publicapi.ErrBadInput):
		v1Invalid(w, r, "claims", "a JSON object of at most 1000 bytes")
	default:
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
	}
	return false
}

func (d *Daemon) v1PutUser(w http.ResponseWriter, r *http.Request) {
	var req v1UserReq
	if !v1Decode(w, r, &req) {
		return
	}
	p, u, ok := d.v1PathUser(w, r, true)
	if !ok {
		return
	}
	if u.Kind != publicapi.UserToken {
		v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "user_conflict", Message: "this user signs in by themselves; their profile is theirs"})
		return
	}
	st := publicapi.New(d.gdb)
	if err := st.SetEndUserProfile(r.Context(), p.Project.ID, u.ID, req.Email, req.Name); err != nil {
		if errors.Is(err, publicapi.ErrBadInput) {
			v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "email must be a valid address; name at most 200 characters", Fields: map[string]string{"email": "valid address", "name": "at most 200 characters"}})
			return
		}
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	if !v1SetClaims(w, r, st, p.Project.ID, u.ID, req.Claims) {
		return
	}
	if req.Disabled != nil {
		if err := st.SetEndUserDisabled(r.Context(), p.Project.OwnerScope, p.Project.ID, u.ID, *req.Disabled); err != nil {
			v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
			return
		}
	}
	fresh, err := st.FindEndUser(r.Context(), p.Project.ID, u.ExternalID)
	if err != nil && !(errors.Is(err, publicapi.ErrDisabled) && fresh != nil) {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	status := http.StatusOK
	if p.UserCreated {
		status = http.StatusCreated
	}
	v1OK(w, status, v1UserOf(fresh, p.UserCreated))
}

func (d *Daemon) v1GetUser(w http.ResponseWriter, r *http.Request) {
	_, u, ok := d.v1PathUser(w, r, false)
	if !ok {
		return
	}
	v1OK(w, http.StatusOK, v1UserOf(u, false))
}

// v1SignOutUser ends at once every token and conversation access of the user.
func (d *Daemon) v1SignOutUser(w http.ResponseWriter, r *http.Request) {
	p, u, ok := d.v1PathUser(w, r, false)
	if !ok {
		return
	}
	if err := publicapi.New(d.gdb).EndTokens(r.Context(), p.Project.OwnerScope, p.Project.ID, u.ID); err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	v1OK(w, http.StatusOK, map[string]any{"id": u.ExternalID, "signed_out": true})
}

// v1DeleteUser removes the user with its sign-ins, plan and counters; its
// tokens stop working at once. The same id used again later is a new user.
func (d *Daemon) v1DeleteUser(w http.ResponseWriter, r *http.Request) {
	p, u, ok := d.v1PathUser(w, r, false)
	if !ok {
		return
	}
	st := publicapi.New(d.gdb)
	if err := st.SetEndUserDisabled(r.Context(), p.Project.OwnerScope, p.Project.ID, u.ID, true); err != nil {
		if prob := v1UserErr(err); prob != nil {
			v1Fail(w, r, *prob)
			return
		}
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	if err := d.eraseUserSessions(r.Context(), publicapi.EndUserPrincipal(u)); err != nil {
		d.logger.Warn("users: conversations not erased yet; the delete can be sent again", slog.String("user", u.ExternalID), slog.String("err", err.Error()))
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "delete_incomplete", Message: "the user is disabled but some of their conversations are not erased yet; send the same delete again"})
		return
	}
	if err := d.forgetChannelUser(r.Context(), p.Project.ID, u.ExternalID); err != nil {
		d.logger.Warn("users: channel links not erased yet; the delete can be sent again", slog.String("user", u.ExternalID), slog.String("err", err.Error()))
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "delete_incomplete", Message: "the user is disabled but their channel links are not erased yet; send the same delete again"})
		return
	}
	if d.userSkills != nil {
		if err := d.userSkills.DeleteUser(r.Context(), publicapi.EndUserPrincipal(u)); err != nil {
			d.logger.Warn("users: skills not erased yet; the delete can be sent again", slog.String("user", u.ExternalID), slog.String("err", err.Error()))
			v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "delete_incomplete", Message: "the user is disabled but their skills are not erased yet; send the same delete again"})
			return
		}
	}
	if err := st.DeleteEndUser(r.Context(), p.Project.OwnerScope, p.Project.ID, u.ID); err != nil {
		if prob := v1UserErr(err); prob != nil {
			v1Fail(w, r, *prob)
			return
		}
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	forgetEndUserAccounts([]string{u.ID})
	v1OK(w, http.StatusOK, map[string]any{"id": u.ExternalID, "deleted": true})
}

type v1LaunchReq struct {
	Email  *string         `json:"email"`
	Name   *string         `json:"name"`
	Claims *map[string]any `json:"claims"`
	AppURL string          `json:"app_url"`
}

// v1LaunchUser: the creator's server opens its app already signed in as one of
// its users. It gets a one-time ticket (2 minutes) for the app's address, in the
// fragment so no server or log ever sees it; the app turns it into a lasting
// session. The user is the same everywhere their id is: conversations, plan and
// connected accounts follow them from one device to another.
func (d *Daemon) v1LaunchUser(w http.ResponseWriter, r *http.Request) {
	var req v1LaunchReq
	if requestHasBody(r) && !v1Decode(w, r, &req) {
		return
	}
	p, u, ok := d.v1PathUser(w, r, true)
	if !ok {
		return
	}
	if u.Kind != publicapi.UserToken {
		v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "user_conflict", Message: "this user signs in by themselves; the API can only open the app for users it names"})
		return
	}
	if u.Disabled {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "user_disabled", Message: "this user is disabled"})
		return
	}
	base, prob := v1AppURL(p.Project, req.AppURL)
	if prob != nil {
		v1Fail(w, r, *prob)
		return
	}
	if !withinLimit("v1-launch:"+p.Project.ID, envLimit("TIDE_LAUNCHES_PER_PROJECT_MIN", 0), time.Minute) {
		v1Fail(w, r, v1Problem{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "too many launches for this project", RetryAfter: 60})
		return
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
	ticket, err := st.CreateTicket(r.Context(), d.signInKey(), p.Project.ID, u.ID)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	fresh, _ := st.EndUserByID(r.Context(), p.Project.ID, u.ID)
	if fresh == nil {
		fresh = u
	}
	fragment := "#signin=" + url.QueryEscape(ticket)
	out := map[string]any{
		"user": v1UserOf(fresh, p.UserCreated), "fragment": fragment,
		"expires_at": v1Time(time.Now().Add(publicapi.TicketLifetime)),
	}
	if base != "" {
		out["url"] = base + fragment
	}
	v1OK(w, http.StatusCreated, out)
}

// v1AppURL is where the launch opens: the address the caller names, which must
// be one of the project's allowed sites, or the project's only allowed site.
func v1AppURL(p *models.PublicProject, raw string) (string, *v1Problem) {
	if raw == "" {
		if origins := publicapi.OriginsOf(p); len(origins) == 1 && origins[0] != "*" {
			return origins[0] + "/", nil
		}
		return "", nil
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || len(raw) > 2000 {
		return "", &v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "app_url: the address of your published app", Fields: map[string]string{"app_url": "invalid"}}
	}
	if !publicapi.AllowsOrigin(p, u.Scheme+"://"+u.Host) {
		return "", &v1Problem{Status: http.StatusUnprocessableEntity, Code: "app_url_not_allowed", Message: "app_url must be on one of the project's allowed sites", Fields: map[string]string{"app_url": "not an allowed site"}}
	}
	u.Fragment, u.RawFragment = "", ""
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String(), nil
}

type v1PlanReq struct {
	Plan  *string    `json:"plan"`
	Until *time.Time `json:"until"`
}

func (d *Daemon) v1SetUserPlan(w http.ResponseWriter, r *http.Request) {
	var req v1PlanReq
	if !v1Decode(w, r, &req) {
		return
	}
	if req.Until != nil && (req.Until.Before(time.Now()) || req.Until.After(time.Now().AddDate(10, 0, 0))) {
		v1Invalid(w, r, "until", "a date in the next 10 years")
		return
	}
	p, u, ok := d.v1PathUser(w, r, false)
	if !ok {
		return
	}
	key := ""
	if req.Plan != nil {
		key = *req.Plan
	}
	st := publicapi.New(d.gdb)
	if err := st.SetEndUserPlan(r.Context(), p.Project.ID, u.ID, key, req.Until); err != nil {
		if errors.Is(err, publicapi.ErrPlanNotFound) {
			v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "plan_not_found", Message: "the project has no plan with this key", Fields: map[string]string{"plan": "unknown"}})
			return
		}
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	d.v1Usage(w, r, p, u.ID)
}

func (d *Daemon) v1UserUsage(w http.ResponseWriter, r *http.Request) {
	p, u, ok := d.v1PathUser(w, r, false)
	if !ok {
		return
	}
	d.v1Usage(w, r, p, u.ID)
}

func (d *Daemon) v1Usage(w http.ResponseWriter, r *http.Request, p *v1Principal, id string) {
	st := publicapi.New(d.gdb)
	u, err := st.EndUserByID(r.Context(), p.Project.ID, id)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	view, err := st.UserPlan(r.Context(), p.Project, u, time.Now())
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	v1OK(w, http.StatusOK, map[string]any{"user": u.ExternalID, "plan": view.Plan, "plan_name": view.Name, "plan_until": view.Until, "features": view.Features, "usage": view.Usage})
}
