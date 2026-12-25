package app

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/gateway/internal/config"
)

func TestAccess_NoAdminRouteAnswersANonAdmin(t *testing.T) {
	id := newIssuer(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	user := bearer(id.token(t, "mallory"))
	anon := []string{}
	param := regexp.MustCompile(`\{[^}]+\}`)
	var checked int
	_ = chi.Walk(g.app.Server.Routes(), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.HasPrefix(route, "/admin") {
			return nil
		}
		path := param.ReplaceAllString(strings.TrimSuffix(route, "/*"), "x")
		for _, who := range [][]string{user, anon} {
			code, out := g.do(method, path, map[string]any{}, who...)
			if code != 401 && code != 403 {
				t.Errorf("%s %s answered %d to a non-admin: %.200s", method, route, code, out)
			}
		}
		checked++
		return nil
	})
	if checked < 50 {
		t.Fatalf("only %d admin routes walked", checked)
	}
}

var publicRoutes = map[string]bool{
	"GET /healthz": true, "GET /readyz": true, "GET /v1/billing/plans": true,
	"GET /v1/billing/products/{product}/plans": true, "POST /webhooks/stripe": true,
	"GET /dashboard": true, "HEAD /dashboard": true, "GET /dashboard/*": true, "HEAD /dashboard/*": true,
}

func TestAccess_OnlyTheKnownPublicRoutesAnswerWithoutAToken(t *testing.T) {
	id := newIssuer(t)
	g := newGateway(t, func(c *config.Config) { id.trust(c) })
	param := regexp.MustCompile(`\{[^}]+\}`)
	_ = chi.Walk(g.app.Server.Routes(), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		path := param.ReplaceAllString(strings.TrimSuffix(route, "/*"), "x")
		code, out := g.do(method, path, map[string]any{})
		if code != 401 && code != 403 && code != 404 && code != 405 && !publicRoutes[method+" "+route] {
			t.Errorf("%s %s answers %d without a token: %.120s", method, route, code, out)
		}
		return nil
	})
}
