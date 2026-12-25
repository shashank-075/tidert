package routes

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidert/tidert/gateway/internal/auth"
)

func localExchange(h *LocalSignInHandler, code string, edit func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8002/admin/local-sign-in", strings.NewReader(`{"code":"`+code+`"}`))
	req.RemoteAddr = "127.0.0.1:51000"
	req.Host = "127.0.0.1:8002"
	req.Header.Set("Origin", "http://127.0.0.1:8002")
	req.Header.Set("Content-Type", "application/json")
	if edit != nil {
		edit(req)
	}
	rec := httptest.NewRecorder()
	h.Exchange(rec, req)
	return rec
}

func TestLocalSignIn_ACodeIsExchangedOnlyByThePageOfAGatewayOnThisMachine(t *testing.T) {
	h := &LocalSignInHandler{Store: auth.NewLocalSignIn()}
	refused := []struct {
		name string
		edit func(*http.Request)
		want int
	}{
		{"another machine", func(r *http.Request) { r.RemoteAddr = "192.168.1.20:51000" }, http.StatusForbidden},
		{"a local proxy relaying another machine", func(r *http.Request) { r.Header.Set("X-Forwarded-For", "203.0.113.9") }, http.StatusForbidden},
		{"a standard Forwarded header", func(r *http.Request) { r.Header.Set("Forwarded", "for=203.0.113.9") }, http.StatusForbidden},
		{"a website rebinding its name to 127.0.0.1", func(r *http.Request) {
			r.Host = "evil.example.com:8002"
			r.Header.Set("Origin", "http://evil.example.com:8002")
		}, http.StatusForbidden},
		{"a page of another origin", func(r *http.Request) { r.Header.Set("Origin", "http://localhost:3000") }, http.StatusForbidden},
		{"no origin", func(r *http.Request) { r.Header.Del("Origin") }, http.StatusForbidden},
		{"an origin of the right host over the wrong scheme", func(r *http.Request) { r.Header.Set("Origin", "https://127.0.0.1:8002") }, http.StatusForbidden},
		{"a form post", func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }, http.StatusUnsupportedMediaType},
	}
	code, _, err := h.Store.NewCode()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range refused {
		if rec := localExchange(h, code, c.edit); rec.Code != c.want || strings.Contains(rec.Body.String(), auth.LocalSessionPrefix) {
			t.Fatalf("%s: %d %s", c.name, rec.Code, rec.Body.String())
		}
	}

	rec := localExchange(h, code, nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("the gateway's own page: %d %q %s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
	}
	var out struct {
		Token     string `json:"token"`
		ExpiresIn int    `json:"expires_in"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !strings.HasPrefix(out.Token, auth.LocalSessionPrefix) || out.ExpiresIn <= 0 {
		t.Fatalf("answer: %s", rec.Body.String())
	}
	if rec := localExchange(h, code, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a used code: %d %s", rec.Code, rec.Body.String())
	}

	for _, host := range []string{"localhost:8002", "[::1]:8002", "dev.localhost:8002"} {
		c, _, _ := h.Store.NewCode()
		rec := localExchange(h, c, func(r *http.Request) {
			r.Host = host
			r.Header.Set("Origin", "http://"+host)
			if host == "[::1]:8002" {
				r.RemoteAddr = "[::1]:51000"
			}
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", host, rec.Code, rec.Body.String())
		}
	}
	c, _, _ := h.Store.NewCode()
	if rec := localExchange(h, c, func(r *http.Request) {
		r.TLS = &tls.ConnectionState{}
		r.Header.Set("Origin", "https://127.0.0.1:8002")
	}); rec.Code != http.StatusOK {
		t.Fatalf("https on this machine: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLocalSignIn_OnlyAnAdministratorCreatesACode(t *testing.T) {
	h := &LocalSignInHandler{Store: auth.NewLocalSignIn()}
	create := func(p *auth.Principal) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/admin/local-sign-in/codes", nil)
		if p != nil {
			req = req.WithContext(auth.WithPrincipal(req.Context(), p))
		}
		rec := httptest.NewRecorder()
		h.CreateCode(rec, req)
		return rec
	}
	if rec := create(nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("nobody: %d", rec.Code)
	}
	if rec := create(&auth.Principal{UserID: "u1", Roles: []string{"user"}}); rec.Code != http.StatusForbidden {
		t.Fatalf("a user: %d", rec.Code)
	}
	rec := create(&auth.Principal{UserID: "admin", Roles: []string{"admin"}, TokenType: "admin_key"})
	var out struct {
		Code      string `json:"code"`
		ExpiresIn int    `json:"expires_in"`
	}
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Code == "" || out.ExpiresIn != 120 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("the administrator: %d %s", rec.Code, rec.Body.String())
	}
	if ex := localExchange(h, out.Code, nil); ex.Code != http.StatusOK {
		t.Fatalf("the created code: %d %s", ex.Code, ex.Body.String())
	}
}
