package middleware

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tidert/tidert/gateway/internal/auth"
)

// RequireScope returns a middleware that enforces ONE specific scope on
// the caller's principal. Designed for the API-key auth path only:
//
//   - JWT-authenticated principals (TokenType="access" or default) BYPASS
//     scope enforcement. A JWT carries no scope concept — it's a session
//     credential and the auth service decides what the user can do via
//     its own role/permission system before issuing the token. Adding
//     scope enforcement on the gateway side would be redundant for
//     web/dashboard users and would surprise existing clients.
//
//   - API-key principals (TokenType="api_key") MUST carry the required
//     scope in principal.Roles (where APIKeyVerifier stores them per
//     row in gateway_api_keys.scopes). Missing scope → 403 Forbidden.
//
// This mirrors how every major LLM provider gates API keys: OpenAI
// project-scoped keys, Anthropic admin keys, etc. The web dashboard
// (JWT) sees everything; programmatic clients see what they were
// granted at key creation time.
//
// Stack order: RequireScope MUST run after RequireAuth (it reads the
// principal from ctx). Wire it via `chain.With(mw.RequireScope("chat:write"))`.
func RequireScope(required string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := auth.FromContext(r.Context())
			if !ok || p == nil {
				// No principal in context. Two paths land here:
				//   - Auth is disabled (TIDE_GATEWAY_AUTH_DISABLED=1)
				//     used in tests + local dev. RequireScope must be
				//     permissive in this mode, otherwise the auth-off
				//     escape hatch is unusable.
				//   - Auth is on but the route wasn't fronted by
				//     RequireAuth. That's the wiring bug we want to catch.
				// We disambiguate by checking the request had any token
				// at all: if Authorization is empty, treat as auth-off.
				if r.Header.Get("Authorization") == "" && strings.TrimSpace(r.Header.Get("X-Api-Key")) == "" {
					next.ServeHTTP(w, r)
					return
				}
				rejectScope(w, "missing principal — RequireScope must follow RequireAuth")
				return
			}
			// JWT path bypass: a session credential is implicitly
			// permission-full (the auth service issued it after its own
			// checks). Scope gating only kicks in for programmatic keys.
			if p.TokenType != "api_key" {
				next.ServeHTTP(w, r)
				return
			}
			// API key path: enforce.
			for _, s := range p.Roles {
				if s == required {
					next.ServeHTTP(w, r)
					return
				}
			}
			rejectScope(w, "missing required scope: "+required)
		})
	}
}

// RequireAnyScope is the OR variant — caller needs at least one of the
// scopes. Useful when several scopes can authorise the same operation
// (e.g. "models:read" OR "chat:write" both allow listing models).
func RequireAnyScope(required ...string) func(http.Handler) http.Handler {
	if len(required) == 0 {
		// Empty list = always allow — caller logic bug, but failing
		// closed here would silently break routes mid-deploy. Pass
		// through and let the route's other checks decide.
		return func(next http.Handler) http.Handler { return next }
	}
	want := make(map[string]struct{}, len(required))
	for _, s := range required {
		want[s] = struct{}{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := auth.FromContext(r.Context())
			if !ok || p == nil {
				// Same auth-off escape hatch as RequireScope.
				if r.Header.Get("Authorization") == "" && strings.TrimSpace(r.Header.Get("X-Api-Key")) == "" {
					next.ServeHTTP(w, r)
					return
				}
				rejectScope(w, "missing principal — RequireAnyScope must follow RequireAuth")
				return
			}
			if p.TokenType != "api_key" {
				next.ServeHTTP(w, r)
				return
			}
			for _, s := range p.Roles {
				if _, hit := want[s]; hit {
					next.ServeHTTP(w, r)
					return
				}
			}
			rejectScope(w, "missing required scope (any of)")
		})
	}
}

func rejectScope(w http.ResponseWriter, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    "permission_error",
			"code":    "forbidden_scope",
			"message": detail,
		},
		"detail": map[string]any{
			"code":   "forbidden_scope",
			"reason": detail,
		},
	})
}
