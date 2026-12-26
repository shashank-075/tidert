package server

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
)

// v1Access says who may call a /v1 route at all, before its handler runs.
type v1Access int

const (
	// v1Public needs no credential.
	v1Public v1Access = iota + 1
	// v1AnyCaller: a project key, an end-user token or an account. The handler
	// still checks that the conversation, agent or file is the caller's.
	v1AnyCaller
	// v1ServerSide: a project key or an account, never an end-user token,
	// which lives in a browser or an app the end user controls.
	v1ServerSide
	// v1ProjectKey: only a project's secret key; users and plans belong to it.
	v1ProjectKey
	// v1LocalFolders: a caller allowed to open folders of the machine.
	v1LocalFolders
)

// v1NotDelegated marks a route a connected application (an OAuth delegated
// token) can never call, whatever its scopes.
const v1NotDelegated = "-"

// v1ScopedRoute is one rule of the rights table: the route as it is mounted,
// who may call it, and the scope a connected application needs ("" for none).
type v1ScopedRoute struct {
	method, pattern string
	access          v1Access
	scope           string
}

// v1Rights is the one table of who may call each /v1 route. Every mounted
// route has exactly one rule; a route without one is refused, and a test
// fails when a route and the table drift apart.
var v1Rights = []v1ScopedRoute{
	{http.MethodGet, "/v1/openapi.json", v1Public, ""},
	{http.MethodGet, "/v1/llms.txt", v1Public, ""},
	{http.MethodGet, "/v1/me", v1AnyCaller, ""},
	{http.MethodPatch, "/v1/me", v1AnyCaller, ""},

	{http.MethodGet, "/v1/agents", v1AnyCaller, "agents:read"},
	{http.MethodGet, "/v1/agents/lookup", v1AnyCaller, "agents:read"},
	{http.MethodGet, "/v1/agents/{agent}", v1AnyCaller, "agents:read"},
	{http.MethodGet, "/v1/agents/{agent}/icon", v1AnyCaller, "agents:read"},
	{http.MethodGet, "/v1/agents/{agent}/docs", v1AnyCaller, "agents:read"},
	{http.MethodGet, "/v1/agents/{agent}/docs/{page}", v1AnyCaller, "agents:read"},
	{http.MethodGet, "/v1/agents/{agent}/llms.txt", v1AnyCaller, "agents:read"},
	{http.MethodPost, "/v1/agents/{agent}/invoke", v1AnyCaller, "agents:run"},
	{http.MethodPost, "/v1/agents/{agent}/functions/{function}", v1AnyCaller, "agents:run"},
	{http.MethodGet, "/v1/agents/{agent}/skills", v1AnyCaller, "agents:read"},
	{http.MethodGet, "/v1/agents/{agent}/skills/{skill}", v1AnyCaller, "agents:read"},
	{http.MethodPut, "/v1/agents/{agent}/skills/{skill}", v1AnyCaller, "agents:run"},
	{http.MethodDelete, "/v1/agents/{agent}/skills/{skill}", v1AnyCaller, "agents:run"},
	{http.MethodGet, "/v1/agents/{agent}/snippets", v1AnyCaller, "agents:read"},
	{http.MethodPut, "/v1/agents/{agent}/snippets/{snippet}", v1AnyCaller, "agents:run"},
	{http.MethodDelete, "/v1/agents/{agent}/snippets/{snippet}", v1AnyCaller, "agents:run"},
	{http.MethodGet, "/v1/agents/{agent}/connectors", v1AnyCaller, "agents:read"},
	{http.MethodPost, "/v1/agents/{agent}/connectors/{connector}/connect", v1AnyCaller, "agents:run"},
	{http.MethodPost, "/v1/agents/{agent}/connectors/{connector}/complete", v1AnyCaller, "agents:run"},
	{http.MethodDelete, "/v1/agents/{agent}/connectors/{connector}", v1AnyCaller, "agents:run"},

	{http.MethodPost, "/v1/conversations", v1AnyCaller, "agents:run"},
	{http.MethodGet, "/v1/conversations", v1AnyCaller, "conversations:read"},
	{http.MethodGet, "/v1/conversations/{conversation}", v1AnyCaller, "conversations:read"},
	{http.MethodPatch, "/v1/conversations/{conversation}", v1AnyCaller, "agents:run"},
	{http.MethodDelete, "/v1/conversations/{conversation}", v1AnyCaller, "agents:run"},
	{http.MethodPost, "/v1/conversations/{conversation}/messages", v1AnyCaller, "agents:run"},
	{http.MethodGet, "/v1/conversations/{conversation}/messages", v1AnyCaller, "conversations:read"},
	{http.MethodGet, "/v1/conversations/{conversation}/events", v1AnyCaller, "conversations:read"},
	{http.MethodGet, "/v1/conversations/{conversation}/agents", v1AnyCaller, "conversations:read"},
	{http.MethodGet, "/v1/conversations/{conversation}/context", v1AnyCaller, "conversations:read"},
	{http.MethodGet, "/v1/conversations/{conversation}/queue", v1AnyCaller, "conversations:read"},
	{http.MethodDelete, "/v1/conversations/{conversation}/queue/{entry}", v1AnyCaller, "agents:run"},
	{http.MethodPost, "/v1/conversations/{conversation}/compact", v1AnyCaller, "agents:run"},
	{http.MethodPost, "/v1/conversations/{conversation}/fork", v1AnyCaller, "agents:run"},
	{http.MethodGet, "/v1/conversations/{conversation}/export", v1AnyCaller, "conversations:read"},
	{http.MethodGet, "/v1/conversations/{conversation}/tasks", v1AnyCaller, "conversations:read"},
	{http.MethodPost, "/v1/conversations/{conversation}/tasks/{task}/cancel", v1AnyCaller, "agents:run"},
	{http.MethodPost, "/v1/conversations/{conversation}/screens/{call}", v1AnyCaller, "agents:run"},
	{http.MethodGet, "/v1/conversations/{conversation}/memory", v1AnyCaller, "conversations:read"},
	{http.MethodPost, "/v1/conversations/{conversation}/feedback", v1AnyCaller, "agents:run"},
	{http.MethodGet, "/v1/conversations/{conversation}/pins", v1AnyCaller, "conversations:read"},
	{http.MethodPost, "/v1/conversations/{conversation}/pins", v1AnyCaller, "agents:run"},
	{http.MethodPost, "/v1/conversations/{conversation}/voice", v1AnyCaller, "agents:run"},
	{http.MethodPost, "/v1/conversations/{conversation}/cancel", v1AnyCaller, "agents:run"},
	{http.MethodPost, "/v1/conversations/{conversation}/approvals/{approval}", v1AnyCaller, "agents:run"},
	{http.MethodGet, "/v1/events", v1AnyCaller, "conversations:read"},

	{http.MethodPost, "/v1/conversations/{conversation}/replay", v1ServerSide, "agents:run"},
	{http.MethodPost, "/v1/conversations/{conversation}/replay/history", v1ServerSide, v1NotDelegated},
	{http.MethodGet, "/v1/conversations/{conversation}/replay", v1ServerSide, "conversations:read"},
	{http.MethodDelete, "/v1/conversations/{conversation}/replay", v1ServerSide, "agents:run"},

	{http.MethodGet, "/v1/conversations/{conversation}/files", v1AnyCaller, "conversations:read"},
	{http.MethodGet, "/v1/conversations/{conversation}/files/content", v1AnyCaller, "conversations:read"},
	{http.MethodPut, "/v1/conversations/{conversation}/files/content", v1AnyCaller, "agents:run"},
	{http.MethodPost, "/v1/conversations/{conversation}/files/ops", v1AnyCaller, "agents:run"},
	{http.MethodPost, "/v1/conversations/{conversation}/files/link", v1AnyCaller, "conversations:read"},
	{http.MethodGet, "/v1/conversations/{conversation}/files/diff", v1AnyCaller, "conversations:read"},
	{http.MethodGet, "/v1/conversations/{conversation}/files/history", v1AnyCaller, "conversations:read"},
	{http.MethodPost, "/v1/conversations/{conversation}/files/review", v1AnyCaller, "agents:run"},

	{http.MethodPost, "/v1/files", v1AnyCaller, "agents:run"},
	{http.MethodGet, "/v1/files/{hash}", v1AnyCaller, "conversations:read"},
	{http.MethodPost, "/v1/audio/transcriptions", v1AnyCaller, "agents:run"},

	{http.MethodGet, "/v1/knowledge", v1AnyCaller, v1ScopeKnowledgeRead},
	{http.MethodPost, "/v1/knowledge/{kb}/search", v1AnyCaller, v1ScopeKnowledgeRead},
	{http.MethodGet, "/v1/knowledge/{kb}/documents", v1AnyCaller, v1ScopeKnowledgeRead},
	{http.MethodPost, "/v1/knowledge/{kb}/documents", v1AnyCaller, v1ScopeKnowledgeWrite},
	{http.MethodDelete, "/v1/knowledge/{kb}/documents/{document}", v1AnyCaller, v1ScopeKnowledgeWrite},

	{http.MethodGet, "/v1/users", v1ProjectKey, v1NotDelegated},
	{http.MethodPut, "/v1/users/{user}", v1ProjectKey, v1NotDelegated},
	{http.MethodGet, "/v1/users/{user}", v1ProjectKey, v1NotDelegated},
	{http.MethodDelete, "/v1/users/{user}", v1ProjectKey, v1NotDelegated},
	{http.MethodPost, "/v1/users/{user}/sign-out", v1ProjectKey, v1NotDelegated},
	{http.MethodPost, "/v1/users/{user}/launch", v1ProjectKey, v1NotDelegated},
	{http.MethodPost, "/v1/users/{user}/token", v1ProjectKey, v1NotDelegated},
	{http.MethodPut, "/v1/users/{user}/plan", v1ProjectKey, v1NotDelegated},
	{http.MethodGet, "/v1/users/{user}/usage", v1ProjectKey, v1NotDelegated},
	{http.MethodGet, "/v1/channels/{channel}/links", v1ProjectKey, v1NotDelegated},
	{http.MethodPut, "/v1/channels/{channel}/links/{sender}", v1ProjectKey, v1NotDelegated},
	{http.MethodGet, "/v1/channels/{channel}/links/{sender}", v1ProjectKey, v1NotDelegated},
	{http.MethodDelete, "/v1/channels/{channel}/links/{sender}", v1ProjectKey, v1NotDelegated},
	{http.MethodPut, "/v1/channels/{channel}/links/{sender}/pause", v1ProjectKey, v1NotDelegated},
	{http.MethodDelete, "/v1/channels/{channel}/links/{sender}/pause", v1ProjectKey, v1NotDelegated},
	{http.MethodGet, "/v1/channels/{channel}/accounts", v1ProjectKey, v1NotDelegated},
	{http.MethodPost, "/v1/channels/{channel}/connect-links", v1ProjectKey, v1NotDelegated},
	{http.MethodPut, "/v1/channels/{channel}/accounts/{account}", v1ProjectKey, v1NotDelegated},
	{http.MethodGet, "/v1/channels/{channel}/accounts/{account}", v1ProjectKey, v1NotDelegated},
	{http.MethodDelete, "/v1/channels/{channel}/accounts/{account}", v1ProjectKey, v1NotDelegated},
	{http.MethodPost, "/v1/channels/{channel}/messages", v1ProjectKey, v1NotDelegated},
	{http.MethodPost, "/v1/channels/{channel}/turns", v1ProjectKey, v1NotDelegated},
	{http.MethodGet, "/v1/channels/{channel}/messages/{message}", v1ProjectKey, v1NotDelegated},
	{http.MethodPost, "/v1/channels/{channel}/link-codes", v1ProjectKey, v1NotDelegated},
	{http.MethodGet, "/v1/plans", v1ProjectKey, v1NotDelegated},
	{http.MethodPut, "/v1/plans/{plan}", v1ProjectKey, v1NotDelegated},
	{http.MethodDelete, "/v1/plans/{plan}", v1ProjectKey, v1NotDelegated},

	{http.MethodGet, "/v1/workspace", v1LocalFolders, v1NotDelegated},
	{http.MethodPost, "/v1/workspace/git-init", v1LocalFolders, v1NotDelegated},
	{http.MethodGet, "/v1/workspace/files", v1LocalFolders, v1NotDelegated},
	{http.MethodGet, "/v1/workspace/files/content", v1LocalFolders, v1NotDelegated},
}

func v1RuleFor(method, pattern string) (v1ScopedRoute, bool) {
	for _, rt := range v1Rights {
		if rt.method == method && rt.pattern == pattern {
			return rt, true
		}
	}
	return v1ScopedRoute{}, false
}

// v1Guard applies the rights table to every /v1 request, in one place. It
// finds the route the request will reach in routes, the /v1 router; a request
// that reaches no route goes on to the router's 404 or 405.
func (d *Daemon) v1Guard(routes chi.Routes) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			pattern := routes.Find(chi.NewRouteContext(), r.Method, strings.TrimPrefix(r.URL.Path, "/v1"))
			if pattern == "" {
				next.ServeHTTP(w, r)
				return
			}
			rule, ok := v1RuleFor(r.Method, "/v1"+pattern)
			if !ok {
				v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "forbidden", Message: "this endpoint has no access rule"})
				return
			}
			p := v1PrincipalOf(r.Context())
			if prob := d.v1AccessProblem(r, rule.access, p); prob != nil {
				v1Fail(w, r, *prob)
				return
			}
			if scopes, delegated := v1Scopes(p); delegated {
				if rule.scope == v1NotDelegated {
					v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "not_for_connected_apps", Message: "connected applications cannot use this endpoint"})
					return
				}
				if rule.scope != "" && !scopes[rule.scope] {
					w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="`+rule.scope+`"`)
					v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "insufficient_scope", Message: "this connection was not granted " + rule.scope})
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (d *Daemon) v1AccessProblem(r *http.Request, access v1Access, p *v1Principal) *v1Problem {
	switch access {
	case v1Public:
		return nil
	case v1AnyCaller:
		if p == nil || p.Kind == "" {
			return &v1Problem{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "a key or a token is required"}
		}
		return nil
	case v1ServerSide:
		if p == nil || p.Kind == "" {
			return &v1Problem{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "a key or a token is required"}
		}
		if p.ClientToken {
			return &v1Problem{Status: http.StatusForbidden, Code: "forbidden", Message: "this endpoint is for the project's server, not for an end user's token"}
		}
		return nil
	case v1ProjectKey:
		if p == nil || p.Kind != v1Project || p.ClientToken {
			return &v1Problem{Status: http.StatusForbidden, Code: "project_key_required", Message: "users belong to a project: use the project's secret key (sk_)"}
		}
		return nil
	case v1LocalFolders:
		if !d.v1PrincipalAllowsWorkdir(r.Context(), p) {
			return &v1Problem{Status: http.StatusForbidden, Code: "workdir_forbidden", Message: "working directories are managed by the server for project users"}
		}
		return nil
	}
	return &v1Problem{Status: http.StatusForbidden, Code: "forbidden", Message: "this endpoint has no access rule"}
}
