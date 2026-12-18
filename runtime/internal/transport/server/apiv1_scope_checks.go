package server

import (
	"net/http"
	"slices"
	"strings"
)

func v1Scopes(p *v1Principal) (map[string]bool, bool) {
	if p == nil || p.Claims == nil || p.Claims.Raw == nil {
		return nil, false
	}
	if _, delegated := p.Claims.Raw["act"]; !delegated {
		return nil, false
	}
	out := map[string]bool{}
	if s, ok := p.Claims.Raw["scope"].(string); ok {
		for _, x := range strings.Fields(s) {
			out[x] = true
		}
	}
	return out, true
}

func (d *Daemon) v1Allow(w http.ResponseWriter, r *http.Request, scope string) bool {
	p := v1PrincipalOf(r.Context())
	if p == nil || p.Kind != v1Account {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "account_only", Message: "this endpoint is only reachable with an account key or a connected application"})
		return false
	}
	if scopes, delegated := v1Scopes(p); delegated && !scopes[scope] {
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="`+scope+`"`)
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "insufficient_scope", Message: "this connection was not granted " + scope})
		return false
	}
	return true
}

func v1AgentAllowed(r *http.Request, agent string) bool {
	if agent == "" {
		return true
	}
	p := v1PrincipalOf(r.Context())
	if p != nil && len(p.AllowedAgents) > 0 && !slices.Contains(p.AllowedAgents, agent) {
		return false
	}
	var claims *VerifierClaims
	if p != nil {
		claims = p.Claims
	}
	allowed, delegated := delegatedAgents(claims)
	return !delegated || allowed[agent]
}
