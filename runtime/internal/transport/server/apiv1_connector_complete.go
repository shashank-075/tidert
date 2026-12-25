package server

import (
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/publicapi"
)

func (d *Daemon) v1ReturnURLAllowed(p *v1Principal, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	origin := u.Scheme + "://" + u.Host
	if p != nil && p.Project != nil && publicapi.AllowsOrigin(p.Project, origin) {
		return true
	}
	return d.cfg != nil && slices.Contains(d.cfg.Server.CORSOrigins, origin)
}

func (d *Daemon) v1CompleteConnector(w http.ResponseWriter, r *http.Request) {
	if !v1NeedUser(w, r) {
		return
	}
	appID, _, ok := d.v1ResolveAgent(w, r)
	if !ok {
		return
	}
	connectorID := chi.URLParam(r, "connector")
	if d.mcpOAuth == nil {
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "oauth_unavailable", Message: "connector authentication is not configured on this server"})
		return
	}
	cfg, found := d.mcpServerAuth(appID, connectorID)
	if !found {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "connector_not_found", Message: "no user connector with this id on this agent"})
		return
	}
	var req struct {
		State string `json:"state"`
		Code  string `json:"code"`
	}
	if !v1Decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.State) == "" {
		v1Invalid(w, r, "state", "the connect_state your return_url received")
		return
	}
	if strings.TrimSpace(req.Code) == "" {
		v1Invalid(w, r, "code", "the connect_code your return_url received")
		return
	}
	p, err := d.mcpOAuth.TakeState(r.Context(), req.State)
	if err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
		return
	}
	caller := v1Caller(v1PrincipalOf(r.Context()))
	if p == nil || p.ReturnTo == "" || p.UserID != caller || p.AppID != appID || p.ServerID != connectorID {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "connect_not_found", Message: "no connection this user started on this connector waits under this state: it expired, was already finished, or was started by someone else. Start it again with connect"})
		return
	}
	if err := d.mcpOAuth.Exchange(r.Context(), cfg, p, req.Code); err != nil {
		v1Fail(w, r, v1Problem{Status: http.StatusBadGateway, Code: "authorize_failed", Message: "The service refused the code. Start the sign-in again with connect."})
		return
	}
	if d.mcpCatalog != nil {
		d.mcpCatalog.invalidate(appID)
	}
	recentOAuthCompletions.mark(req.State)
	v1OK(w, http.StatusOK, map[string]any{"id": connectorID, "status": "connected"})
}
