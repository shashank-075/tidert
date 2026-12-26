package server

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/publicapi"
)

// The accounts of a channel: each user of the product connects their own number or bot, and the agent answers the people
// who write to it.

// v1PutChannelAccount connects an account of a user, who is created when they are new.
func (d *Daemon) v1PutChannelAccount(w http.ResponseWriter, r *http.Request) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return
	}
	var in struct {
		User     string         `json:"user"`
		Name     *string        `json:"name"`
		Email    *string        `json:"email"`
		Settings map[string]any `json:"settings"`
	}
	if !v1Decode(w, r, &in) || !v1LinkedUser(w, r, in.User) {
		return
	}
	if len(in.Settings) == 0 {
		v1Invalid(w, r, "settings", "required: what the channel needs to act for this account")
		return
	}
	if !d.v1AccountUser(w, r, p, in.User, in.Name, in.Email) {
		return
	}
	status, refusal, done := d.v1ChannelCall(w, r, p, http.MethodPut, "accounts/"+url.PathEscape(chi.URLParam(r, "account")), nil, map[string]any{"user": in.User, "settings": in.Settings})
	if done {
		return
	}
	switch {
	case status == http.StatusConflict && strings.Contains(refusal, "already connected"):
		v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "account_taken", Message: "this account is already connected under another id"})
	case status == http.StatusUnprocessableEntity && strings.Contains(refusal, "account's name"):
		v1Invalid(w, r, "account", "1 to 64 letters, digits, _ or -")
	case status == http.StatusUnprocessableEntity:
		v1Invalid(w, r, "settings", strings.TrimPrefix(refusal, "the account was refused: "))
	default:
		v1NoAccount(w, r, status, refusal)
	}
}

func (d *Daemon) v1ChannelAccount(w http.ResponseWriter, r *http.Request) {
	if p := v1ProjectOnly(w, r); p != nil {
		d.v1AccountOp(w, r, p, r.Method, "accounts/"+url.PathEscape(chi.URLParam(r, "account")), nil, nil)
	}
}

func (d *Daemon) v1ChannelAccounts(w http.ResponseWriter, r *http.Request) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return
	}
	in := r.URL.Query()
	limit := 50
	if v := in.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			v1Invalid(w, r, "limit", "1 to 100")
			return
		}
		limit = n
	}
	d.v1AccountOp(w, r, p, http.MethodGet, "accounts", url.Values{"user": {in.Get("user")}, "cursor": {in.Get("cursor")}, "limit": {strconv.Itoa(limit)}}, nil)
}

func (d *Daemon) v1AccountOp(w http.ResponseWriter, r *http.Request, p *v1Principal, method, path string, q url.Values, sent any) {
	if status, refusal, done := d.v1ChannelCall(w, r, p, method, path, q, sent); !done {
		v1NoAccount(w, r, status, refusal)
	}
}

func v1NoAccount(w http.ResponseWriter, r *http.Request, status int, refusal string) {
	switch {
	case status == http.StatusNotFound && strings.Contains(refusal, "no such account"):
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "account_not_found", Message: "no account with this id on this channel"})
	case status == http.StatusNotFound && strings.Contains(refusal, "has no accounts"):
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "channel_not_found", Message: "this channel has no accounts: set accounts: true on its provider"})
	case status == http.StatusNotFound:
		v1NoChannel(w, r)
	default:
		v1ChannelsDown(w, r)
	}
}

// v1AccountUser creates the user of an account when they are new, and keeps the name and email that came with it.
func (d *Daemon) v1AccountUser(w http.ResponseWriter, r *http.Request, p *v1Principal, user string, name, email *string) bool {
	st := publicapi.New(d.gdb)
	u, err := st.EnsureEndUser(r.Context(), p.Project.ID, user, publicapi.UserToken, "")
	if prob := v1UserErr(err); prob != nil {
		v1Fail(w, r, *prob)
		return false
	}
	switch err := st.SetEndUserProfile(r.Context(), p.Project.ID, u.ID, email, name); {
	case errors.Is(err, publicapi.ErrBadInput):
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: "email must be a valid address; name at most 200 characters", Fields: map[string]string{"email": "valid address", "name": "at most 200 characters"}})
		return false
	case err != nil:
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return false
	}
	return true
}

// v1ChannelConnectLink gives the address of the page on which a user connects their account.
func (d *Daemon) v1ChannelConnectLink(w http.ResponseWriter, r *http.Request) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return
	}
	var in struct {
		Account string  `json:"account"`
		User    string  `json:"user"`
		Name    *string `json:"name"`
		Email   *string `json:"email"`
		Return  string  `json:"return_url"`
		TTL     int     `json:"ttl"`
	}
	if !v1Decode(w, r, &in) || !v1LinkedUser(w, r, in.User) {
		return
	}
	if in.TTL < 0 || in.TTL > int(v1MaxLinkCodeLife.Seconds()) {
		v1Invalid(w, r, "ttl", "at most 86400 seconds")
		return
	}
	if in.Return != "" {
		if to, err := url.Parse(in.Return); err != nil || to.Host == "" || to.Scheme != "https" && to.Scheme != "http" {
			v1Invalid(w, r, "return_url", "an http(s) address")
			return
		}
	}
	if !d.v1AccountUser(w, r, p, in.User, in.Name, in.Email) {
		return
	}
	status, refusal, done := d.v1ChannelCall(w, r, p, http.MethodPost, "connect-links", nil,
		map[string]any{"account": in.Account, "user": in.User, "return_url": in.Return, "ttl": in.TTL})
	switch {
	case done:
	case status == http.StatusUnprocessableEntity:
		v1Invalid(w, r, "account", "1 to 64 letters, digits, _ or -")
	case status == http.StatusNotImplemented:
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "the runtime has no public address: set TIDE_BG_PUBLIC_URL"})
	case status == http.StatusNotFound && strings.Contains(refusal, "has no accounts"):
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "channel_not_found", Message: "this channel has no accounts: set accounts: true on its provider"})
	case status == http.StatusNotFound:
		v1NoChannel(w, r)
	default:
		v1ChannelsDown(w, r)
	}
}
