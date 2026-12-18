package server

import (
	"net/http"
	"strings"
)

type v1ScopedRoute struct {
	method, pattern, scope string
}

var v1DelegatedRoutes = []v1ScopedRoute{
	{http.MethodGet, "/v1/openapi.json", ""},
	{http.MethodGet, "/v1/llms.txt", ""},
	{http.MethodGet, "/v1/me", ""},
	{http.MethodPatch, "/v1/me", ""},
	{http.MethodGet, "/v1/agents", "agents:read"},
	{http.MethodGet, "/v1/agents/lookup", "agents:read"},
	{http.MethodGet, "/v1/agents/*", "agents:read"},
	{http.MethodGet, "/v1/agents/*/icon", "agents:read"},
	{http.MethodGet, "/v1/agents/*/docs", "agents:read"},
	{http.MethodGet, "/v1/agents/*/docs/*", "agents:read"},
	{http.MethodGet, "/v1/agents/*/llms.txt", "agents:read"},
	{http.MethodPost, "/v1/agents/*/invoke", "agents:run"},
	{http.MethodPost, "/v1/agents/*/functions/*", "agents:run"},
	{http.MethodGet, "/v1/agents/*/skills", "agents:read"},
	{http.MethodGet, "/v1/agents/*/skills/*", "agents:read"},
	{http.MethodPut, "/v1/agents/*/skills/*", "agents:run"},
	{http.MethodDelete, "/v1/agents/*/skills/*", "agents:run"},
	{http.MethodGet, "/v1/agents/*/snippets", "agents:read"},
	{http.MethodPut, "/v1/agents/*/snippets/*", "agents:run"},
	{http.MethodDelete, "/v1/agents/*/snippets/*", "agents:run"},
	{http.MethodGet, "/v1/agents/*/connectors", "agents:read"},
	{http.MethodPost, "/v1/agents/*/connectors/*/connect", "agents:run"},
	{http.MethodDelete, "/v1/agents/*/connectors/*", "agents:run"},
	{http.MethodPost, "/v1/conversations", "agents:run"},
	{http.MethodPost, "/v1/conversations/*/messages", "agents:run"},
	{http.MethodPost, "/v1/files", "agents:run"},
	{http.MethodGet, "/v1/files/*", "conversations:read"},
	{http.MethodPost, "/v1/audio/transcriptions", "agents:run"},
	{http.MethodPost, "/v1/conversations/*/cancel", "agents:run"},
	{http.MethodPost, "/v1/conversations/*/approvals/*", "agents:run"},
	{http.MethodPatch, "/v1/conversations/*", "agents:run"},
	{http.MethodDelete, "/v1/conversations/*", "agents:run"},
	{http.MethodPost, "/v1/conversations/*/compact", "agents:run"},
	{http.MethodPost, "/v1/conversations/*/fork", "agents:run"},
	{http.MethodGet, "/v1/conversations/*/export", "conversations:read"},
	{http.MethodGet, "/v1/conversations/*/queue", "conversations:read"},
	{http.MethodDelete, "/v1/conversations/*/queue/*", "agents:run"},
	{http.MethodGet, "/v1/conversations/*/tasks", "conversations:read"},
	{http.MethodPost, "/v1/conversations/*/tasks/*/cancel", "agents:run"},
	{http.MethodGet, "/v1/conversations/*/memory", "conversations:read"},
	{http.MethodPost, "/v1/conversations/*/feedback", "agents:run"},
	{http.MethodGet, "/v1/conversations/*/pins", "conversations:read"},
	{http.MethodPost, "/v1/conversations/*/pins", "agents:run"},
	{http.MethodPost, "/v1/conversations/*/voice", "agents:run"},
	{http.MethodPost, "/v1/conversations/*/replay", "agents:run"},
	{http.MethodGet, "/v1/conversations/*/replay", "conversations:read"},
	{http.MethodDelete, "/v1/conversations/*/replay", "agents:run"},
	{http.MethodGet, "/v1/conversations", "conversations:read"},
	{http.MethodGet, "/v1/conversations/*", "conversations:read"},
	{http.MethodGet, "/v1/conversations/*/messages", "conversations:read"},
	{http.MethodGet, "/v1/conversations/*/events", "conversations:read"},
	{http.MethodGet, "/v1/conversations/*/agents", "conversations:read"},
	{http.MethodGet, "/v1/conversations/*/context", "conversations:read"},
	{http.MethodGet, "/v1/events", "conversations:read"},
	{http.MethodGet, "/v1/conversations/*/files", "conversations:read"},
	{http.MethodGet, "/v1/conversations/*/files/content", "conversations:read"},
	{http.MethodPut, "/v1/conversations/*/files/content", "agents:run"},
	{http.MethodPost, "/v1/conversations/*/files/ops", "agents:run"},
	{http.MethodPost, "/v1/conversations/*/files/link", "conversations:read"},
	{http.MethodGet, "/v1/conversations/*/files/diff", "conversations:read"},
	{http.MethodPost, "/v1/conversations/*/files/review", "agents:run"},
	{http.MethodGet, "/v1/knowledge", v1ScopeKnowledgeRead},
	{http.MethodPost, "/v1/knowledge/*/search", v1ScopeKnowledgeRead},
	{http.MethodGet, "/v1/knowledge/*/documents", v1ScopeKnowledgeRead},
	{http.MethodPost, "/v1/knowledge/*/documents", v1ScopeKnowledgeWrite},
	{http.MethodDelete, "/v1/knowledge/*/documents/*", v1ScopeKnowledgeWrite},
}

func v1PatternMatches(pattern, path string) bool {
	want := strings.Split(strings.Trim(pattern, "/"), "/")
	got := strings.Split(strings.Trim(path, "/"), "/")
	if len(want) != len(got) {
		return false
	}
	for i := range want {
		if got[i] == "" || (want[i] != "*" && want[i] != got[i]) {
			return false
		}
	}
	return true
}

func v1DelegatedScopeFor(method, path string) (string, bool) {
	for _, rt := range v1DelegatedRoutes {
		if rt.method == method && v1PatternMatches(rt.pattern, path) {
			return rt.scope, true
		}
	}
	return "", false
}

func (d *Daemon) v1DelegatedScope(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scopes, delegated := v1Scopes(v1PrincipalOf(r.Context()))
		if !delegated {
			next.ServeHTTP(w, r)
			return
		}
		need, known := v1DelegatedScopeFor(r.Method, r.URL.Path)
		if !known {
			v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "not_for_connected_apps", Message: "connected applications cannot use this endpoint"})
			return
		}
		if need != "" && !scopes[need] {
			w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="`+need+`"`)
			v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "insufficient_scope", Message: "this connection was not granted " + need})
			return
		}
		next.ServeHTTP(w, r)
	})
}
