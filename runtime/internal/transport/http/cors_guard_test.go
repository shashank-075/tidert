package http

import (
	nethttp "net/http"
	"net/http/httptest"
	"testing"
)

// Non-regression guard for the public API work: the static CORS allowlist must
// keep accepting its origins (with credentials) and refusing unknown ones.
func corsGuardServer() *Server {
	s := New(Options{CORSOrigins: []string{"https://tidert.dev", "http://localhost:3000"}}, nil)
	s.Router().Get("/ping", func(w nethttp.ResponseWriter, _ *nethttp.Request) { w.WriteHeader(nethttp.StatusOK) })
	return s
}

func corsRequest(s *Server, method, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/ping", nil)
	req.Header.Set("Origin", origin)
	if method == nethttp.MethodOptions {
		req.Header.Set("Access-Control-Request-Method", "GET")
	}
	rec := httptest.NewRecorder()
	s.Router().ServeHTTP(rec, req)
	return rec
}

func TestCORSGuard_AllowedOriginsKeepWorking(t *testing.T) {
	s := corsGuardServer()
	for _, origin := range []string{"https://tidert.dev", "http://localhost:3000"} {
		for _, method := range []string{nethttp.MethodGet, nethttp.MethodOptions} {
			rec := corsRequest(s, method, origin)
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != origin {
				t.Errorf("%s from %s: Allow-Origin=%q want %q", method, origin, got, origin)
			}
			if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
				t.Errorf("%s from %s: Allow-Credentials=%q want true", method, origin, got)
			}
		}
	}
}

func TestCORSGuard_UnknownOriginRefused(t *testing.T) {
	s := corsGuardServer()
	for _, method := range []string{nethttp.MethodGet, nethttp.MethodOptions} {
		rec := corsRequest(s, method, "https://evil.example")
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("%s from an unknown origin got Allow-Origin=%q, want none", method, got)
		}
	}
}

func TestDriveByGuard_BlocksCrossOriginPostAndPNAFromUntrustedOrigin(t *testing.T) {
	s := New(Options{}, nil)
	reached := false
	s.Router().Post("/api/mcp/probe", func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		reached = true
		w.WriteHeader(nethttp.StatusOK)
	})

	req := httptest.NewRequest(nethttp.MethodPost, "/api/mcp/probe", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	s.Router().ServeHTTP(rec, req)
	if rec.Code != nethttp.StatusForbidden || reached {
		t.Fatalf("cross-origin POST reached local daemon: code=%d reached=%v", rec.Code, reached)
	}

	pna := httptest.NewRequest(nethttp.MethodOptions, "/api/mcp/probe", nil)
	pna.Header.Set("Origin", "https://evil.example")
	pna.Header.Set("Access-Control-Request-Method", "POST")
	pna.Header.Set("Access-Control-Request-Private-Network", "true")
	pnaRec := httptest.NewRecorder()
	s.Router().ServeHTTP(pnaRec, pna)
	if got := pnaRec.Header().Get("Access-Control-Allow-Private-Network"); got != "" {
		t.Fatalf("untrusted origin received Private-Network opt-in: %q", got)
	}

	cliReq := httptest.NewRequest(nethttp.MethodPost, "/api/mcp/probe", nil)
	cliRec := httptest.NewRecorder()
	s.Router().ServeHTTP(cliRec, cliReq)
	if cliRec.Code != nethttp.StatusOK || !reached {
		t.Fatalf("non-browser CLI request without Origin must pass: code=%d", cliRec.Code)
	}
}
