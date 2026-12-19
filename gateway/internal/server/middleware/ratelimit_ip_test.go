package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tidert/tidert/gateway/internal/ratelimit"
)

func TestRateLimitByIP_TrustProxyHeadersOff(t *testing.T) {
	rl := ratelimit.New(1000, 1000)
	h := RateLimitByIP(rl, false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	cases := []struct {
		name   string
		remote string
		xff    string
		wantIP string
	}{
		{"plain IPv4", "1.2.3.4:54321", "9.9.9.9", "1.2.3.4"},
		{"plain IPv6", "[::1]:54321", "9.9.9.9", "::1"},
		{"no port falls through to raw", "1.2.3.4", "", "1.2.3.4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
			r.RemoteAddr = tc.remote
			if tc.xff != "" {
				r.Header.Set("X-Forwarded-For", tc.xff)
			}
			got := clientIP(r, false)
			if got != tc.wantIP {
				t.Fatalf("clientIP=%q want=%q", got, tc.wantIP)
			}
			h.ServeHTTP(httptest.NewRecorder(), r)
		})
	}
}

func TestRateLimitByIP_HonoursXFFWhenTrusted(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r.RemoteAddr = "10.0.0.1:54321" // the proxy
	r.Header.Set("X-Forwarded-For", "203.0.113.42, 10.0.0.1")
	if got := clientIP(r, true); got != "203.0.113.42" {
		t.Fatalf("clientIP with proxy trust=%q want %q", got, "203.0.113.42")
	}
}

func TestRateLimitByIP_IgnoresXFFWhenNotTrusted(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r.RemoteAddr = "10.0.0.1:54321"
	r.Header.Set("X-Forwarded-For", "203.0.113.42")
	if got := clientIP(r, false); got != "10.0.0.1" {
		t.Fatalf("clientIP without proxy trust=%q want %q", got, "10.0.0.1")
	}
}

func TestRateLimitByIP_FloodReturns429(t *testing.T) {
	// Very tight bucket — 1 req then everything else 429.
	rl := ratelimit.New(0.1, 1)
	called := 0
	h := RateLimitByIP(rl, false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(200)
	}))

	first := httptest.NewRecorder()
	r1 := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r1.RemoteAddr = "203.0.113.7:1234"
	h.ServeHTTP(first, r1)
	if first.Code != 200 {
		t.Fatalf("first request must pass, got %d", first.Code)
	}

	second := httptest.NewRecorder()
	r2 := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r2.RemoteAddr = "203.0.113.7:1234"
	h.ServeHTTP(second, r2)
	if second.Code != 429 {
		t.Fatalf("second back-to-back request must be 429, got %d", second.Code)
	}
	if second.Header().Get("Retry-After") == "" {
		t.Fatal("429 response must carry Retry-After header")
	}
	if called != 1 {
		t.Fatalf("handler must have been called exactly once, got %d", called)
	}
}

func TestRateLimitByIP_DifferentIPsIndependent(t *testing.T) {
	rl := ratelimit.New(0.1, 1)
	called := 0
	h := RateLimitByIP(rl, false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(200)
	}))
	for i, ip := range []string{"1.1.1.1", "2.2.2.2", "3.3.3.3"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		r.RemoteAddr = ip + ":1234"
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("ip %d (%s) must pass, got %d", i, ip, w.Code)
		}
	}
	if called != 3 {
		t.Fatalf("handler must be called once per distinct IP, got %d", called)
	}
}

func TestRateLimitByIP_NilLimiterIsPassThrough(t *testing.T) {
	called := false
	h := RateLimitByIP(nil, false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	r := httptest.NewRequest("POST", "/", nil)
	r.RemoteAddr = "1.2.3.4:1"
	h.ServeHTTP(httptest.NewRecorder(), r)
	if !called {
		t.Fatal("nil limiter must pass through to next handler")
	}
}

func TestRateLimitByIPWithServiceProof_RuntimeServiceHeaderBypassesIPCap(t *testing.T) {
	const secret = "runtime-gateway-shared-secret"
	cases := []struct {
		name       string
		headerName string
		headerVal  string
		reqs       int
		wantLast   int
	}{
		{name: "valid X-Runtime-Service bypasses IP cap", headerName: "X-Runtime-Service", headerVal: secret, reqs: 10, wantLast: http.StatusOK},
		{name: "valid X-TideRT-Service bypasses IP cap", headerName: "X-TideRT-Service", headerVal: secret, reqs: 10, wantLast: http.StatusOK},
		{name: "wrong service secret is throttled", headerName: "X-Runtime-Service", headerVal: "wrong-secret", reqs: 2, wantLast: http.StatusTooManyRequests},
		{name: "missing service header is throttled", headerName: "", headerVal: "", reqs: 2, wantLast: http.StatusTooManyRequests},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rl := ratelimit.New(0.1, 1)
			h := RateLimitByIPWithServiceProof(rl, false, secret)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			var lastCode int
			for range tc.reqs {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
				req.RemoteAddr = "198.51.100.42:9000"
				if tc.headerName != "" {
					req.Header.Set(tc.headerName, tc.headerVal)
				}
				h.ServeHTTP(rec, req)
				lastCode = rec.Code
			}
			if lastCode != tc.wantLast {
				t.Fatalf("last status = %d, want %d", lastCode, tc.wantLast)
			}
		})
	}
}
