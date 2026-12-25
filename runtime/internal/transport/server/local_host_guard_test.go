package server

import (
	nethttp "net/http"
	"net/http/httptest"
	"testing"

	"github.com/tidert/tidert/runtime/internal/platform/config"
)

func TestLocalHostGuard_AWebsiteCannotReachALocalRuntimeThroughDNSRebinding(t *testing.T) {
	ok := nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) { w.WriteHeader(nethttp.StatusOK) })
	cfg := &config.Config{}
	cfg.Server.PublicBaseURL = "https://agents.example.com"
	guard := localHostGuard(cfg)
	if guard == nil {
		t.Fatal("a runtime with auth off must check the host every request is addressed to")
	}
	h := guard(ok)
	for host, want := range map[string]int{
		"127.0.0.1:8000":          200,
		"[::1]:8000":              200,
		"localhost:8000":          200,
		"LocalHost.:8000":         200,
		"app.localhost:8000":      200,
		"127.0.0.5":               200,
		"agents.example.com":      200,
		"evil.example.com:8000":   403,
		"127.0.0.1.evil.com:8000": 403,
		"localhost.evil.com":      403,
		"192.168.1.10:8000":       403,
		"0.0.0.0:8000":            403,
		"":                        403,
	} {
		r := httptest.NewRequest(nethttp.MethodGet, "/api/apps", nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("Host %q: got %d, want %d", host, w.Code, want)
		}
	}

	// A platform reaches a channel through a public name, and nothing else that way.
	for target, want := range map[string]int{
		"/channels/support.phone":             200,
		"/channels/support.phone/media/a.pdf": 200,
		"/channels":                           403,
		"/channels/":                          403,
		"/channelsx":                          403,
		"/channels/../api/apps":               403,
		"/channels/%2e%2e/api/apps":           403,
		"/channels//support.phone":            403,
		"/api/apps":                           403,
		"/v1/conversations":                   403,
		"/health":                             403,
	} {
		r := httptest.NewRequest(nethttp.MethodPost, target, nil)
		r.Host = "demo.trycloudflare.com"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s through a public name: got %d, want %d", target, w.Code, want)
		}
	}

	cfg.Auth.Enabled = true
	if localHostGuard(cfg) != nil {
		t.Error("with auth on, any host name may serve the runtime")
	}
	cfg.Auth.DevMode = true
	if localHostGuard(cfg) == nil {
		t.Error("dev mode accepts anyone, so it must check the host too")
	}
}
