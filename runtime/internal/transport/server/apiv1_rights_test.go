package server

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestV1Rights_EveryRouteHasExactlyOneRuleAndEveryRuleARoute(t *testing.T) {
	x := newV1Harness(t)
	router := chi.NewRouter()
	x.d.mountAPIv1(router)
	mounted := map[string]bool{}
	_ = chi.Walk(router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		mounted[method+" "+strings.TrimSuffix(route, "/")] = true
		return nil
	})
	seen := map[string]bool{}
	for _, rt := range v1Rights {
		key := rt.method + " " + rt.pattern
		if seen[key] {
			t.Errorf("%s has two rules", key)
		}
		seen[key] = true
		if !mounted[key] {
			t.Errorf("%s has a rule but no route", key)
		}
		if rt.access < v1Public || rt.access > v1LocalFolders {
			t.Errorf("%s has no access level", key)
		}
	}
	for key := range mounted {
		if !seen[key] {
			t.Errorf("%s is mounted without a rule in v1Rights", key)
		}
	}
}

var v1PathParam = regexp.MustCompile(`\{[^}]+\}`)

func TestV1Rights_TheGuardRefusesWhoTheTableExcludesOnEveryRoute(t *testing.T) {
	x := newV1Harness(t)
	_, sk, _ := x.project(t, `{"enabled":true}`)
	rec, minted := x.do(t, "POST", "/v1/users/rights-check/token", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint: %d %v", rec.Code, minted)
	}
	endUser := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}
	for _, rt := range v1Rights {
		path := v1PathParam.ReplaceAllString(rt.pattern, "x1")
		if rt.access != v1Public {
			if rec, _ := x.do(t, rt.method, path, nil, `{}`); rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s answered %d without a credential", rt.method, rt.pattern, rec.Code)
			}
		}
		if rt.access == v1ServerSide || rt.access == v1ProjectKey || rt.access == v1LocalFolders {
			if rec, _ := x.do(t, rt.method, path, endUser, `{}`); rec.Code != http.StatusForbidden {
				t.Errorf("%s %s answered %d to an end user's token", rt.method, rt.pattern, rec.Code)
			}
		}
	}
}

func TestV1Rights_ARouteMountedWithoutARuleIsRefused(t *testing.T) {
	x := newV1Harness(t)
	_, sk, _ := x.project(t, `{"enabled":true}`)
	router := chi.NewRouter()
	router.Route("/v1", func(r chi.Router) {
		r.Use(x.d.v1Auth, x.d.v1Guard(r))
		r.Get("/forgotten", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	})
	req, _ := http.NewRequest(http.MethodGet, "/v1/forgotten", nil)
	req.Header.Set("Authorization", "Bearer "+sk)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a route without a rule answered %d", rec.Code)
	}
}
