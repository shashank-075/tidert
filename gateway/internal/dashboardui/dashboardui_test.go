package dashboardui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func get(h http.Handler, method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w
}

func TestHandler_ServesTheAppItsAssetsAndItsConfigSafely(t *testing.T) {
	files := fstest.MapFS{
		"index.html":           {Data: []byte("<html>app</html>")},
		"assets/index-abc.js":  {Data: []byte("console.log(1)")},
		"robots.txt":           {Data: []byte("User-agent: *")},
		".keep":                {Data: []byte("placeholder")},
		"assets/nested/x.json": {Data: []byte("{}")},
	}
	h := Handler(Options{Files: files})

	if w := get(h, http.MethodGet, "/dashboard"); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/dashboard/" {
		t.Fatalf("/dashboard redirects to /dashboard/: %d %q", w.Code, w.Header().Get("Location"))
	}
	for _, p := range []string{"/dashboard/", "/dashboard/providers", "/dashboard/users/u1", "/dashboard/auth/callback"} {
		w := get(h, http.MethodGet, p)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "app") {
			t.Errorf("%s serves the app: %d %q", p, w.Code, w.Body.String())
		}
		if w.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: the app page is never cached as immutable: %q", p, w.Header().Get("Cache-Control"))
		}
	}
	w := get(h, http.MethodGet, "/dashboard/assets/index-abc.js")
	if w.Code != 200 || w.Body.String() != "console.log(1)" || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("an asset is served and cached: %d %q", w.Code, w.Header().Get("Cache-Control"))
	}
	if w := get(h, http.MethodGet, "/dashboard/assets/missing.js"); w.Code != http.StatusNotFound {
		t.Errorf("a missing asset is a 404, never the app page: %d", w.Code)
	}
	if w := get(h, http.MethodGet, "/dashboard/.keep"); strings.Contains(w.Body.String(), "placeholder") {
		t.Error("the placeholder file is never served")
	}
	for _, p := range []string{"/dashboard/../../etc/passwd", "/dashboard/assets/../../../go.mod", "/dashboard/%2e%2e/%2e%2e/go.mod"} {
		if w := get(h, http.MethodGet, p); strings.Contains(w.Body.String(), "module ") || strings.Contains(w.Body.String(), "root:") {
			t.Errorf("%s left the embedded files", p)
		}
	}
	if w := get(h, http.MethodPost, "/dashboard/"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("only GET and HEAD: %d", w.Code)
	}

	for _, p := range []string{"/dashboard/", "/dashboard/assets/index-abc.js", "/dashboard/config.json"} {
		hd := get(h, http.MethodGet, p).Header()
		c := hd.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'self'", "script-src 'self'", "frame-ancestors 'none'", "object-src 'none'"} {
			if !strings.Contains(c, want) {
				t.Errorf("%s: the CSP holds %q: %q", p, want, c)
			}
		}
		if strings.Contains(c, "unsafe-eval") || strings.Contains(c, "script-src 'self' 'unsafe-inline'") {
			t.Errorf("%s: no script may run from outside the bundle: %q", p, c)
		}
		if hd.Get("X-Frame-Options") != "DENY" || hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: framing, sniffing and referrer are locked: %v", p, hd)
		}
	}

	w = get(h, http.MethodGet, "/dashboard/config.json")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"gateway_url":""`) || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("the default config points at this gateway and is never cached: %d %q", w.Code, w.Body.String())
	}
	cfgFile := filepath.Join(t.TempDir(), "dashboard.json")
	if err := os.WriteFile(cfgFile, []byte(`{"brand":{"name":"Acme"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := get(Handler(Options{Files: files, ConfigFile: cfgFile}), http.MethodGet, "/dashboard/config.json"); !strings.Contains(w.Body.String(), "Acme") {
		t.Errorf("the operator's config file is served: %q", w.Body.String())
	}
	if w := get(Handler(Options{Files: files, ConfigFile: cfgFile + ".missing"}), http.MethodGet, "/dashboard/config.json"); w.Code != http.StatusInternalServerError {
		t.Errorf("a config file that cannot be read is an error, not the defaults: %d", w.Code)
	}
}

func TestHandler_AGatewayBuiltWithoutTheDashboardSaysSo(t *testing.T) {
	w := get(Handler(Options{Files: fstest.MapFS{".keep": {Data: []byte("x")}}}), http.MethodGet, "/dashboard/")
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "without its dashboard") {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
}
