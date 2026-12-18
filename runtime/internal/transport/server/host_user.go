package server

import (
	"net/http"
	"slices"
	"strings"

	"github.com/tidert/tidert/runtime/internal/platform/config"
)

// hostIssuer is the host application a user comes from (auth.issuers), nil for
// the daemon's own users. The namespace tells, so it also works where there is
// no token: a background turn, a socket.
func (d *Daemon) hostIssuer(userID string) *config.TrustedIssuer {
	if d == nil || d.cfg == nil {
		return nil
	}
	for i := range d.cfg.Auth.Issuers {
		if strings.HasPrefix(userID, d.cfg.Auth.Issuers[i].SubjectPrefix) {
			return &d.cfg.Auth.Issuers[i]
		}
	}
	return nil
}

// hostUserGuard keeps a host application's user on the conversation API and the
// apps of that host. Everything else belongs to the daemon's own users.
func (d *Daemon) hostUserGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userID := userIDOf(r.Context())
		internal := false
		if p := v1PrincipalOf(r.Context()); p != nil {
			userID, internal = p.Account, true
		}
		if is := d.hostIssuer(userID); is != nil && !hostPathAllowed(is.Apps, r.Method, r.URL.Path, internal) {
			writeError(w, http.StatusForbidden, "host_scope", "a host application's user cannot do that")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// hostPathAllowed lists what a host user reaches. internal: the conversation
// API calling the app routes for them.
func hostPathAllowed(apps []string, method, path string, internal bool) bool {
	if path == "/v1/openapi.json" || path == "/v1/llms.txt" {
		return method == http.MethodGet
	}
	for _, p := range []string{"/v1/me", "/v1/agents", "/v1/conversations", "/v1/files", "/v1/events", "/v1/audio", "/v1/knowledge"} {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	if internal && path == "/api/apps" && method == http.MethodGet {
		return true
	}
	rest, ok := strings.CutPrefix(path, "/api/apps/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	if !slices.Contains(apps, parts[0]) {
		return false
	}
	if internal {
		return true
	}
	// Directly: deposit or remove the token the app's tools are called with.
	return len(parts) == 4 && parts[1] == "mcp" && parts[3] == "oauth-token" &&
		(method == http.MethodPost || method == http.MethodDelete)
}
