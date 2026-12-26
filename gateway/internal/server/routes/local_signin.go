package routes

import (
	"encoding/json"
	"errors"
	"github.com/rs/zerolog/log"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/tidert/tidert/gateway/internal/auth"
)

const localSignInBodyLimit = 1 << 10

type LocalSignInHandler struct {
	Store *auth.LocalSignIn
}

func (h *LocalSignInHandler) CreateCode(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.FromContext(r.Context())
	if !ok || p == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": "authentication_required"})
		return
	}
	if !p.IsAdmin() {
		writeJSON(w, http.StatusForbidden, map[string]any{"detail": "admin_role_required"})
		return
	}
	code, exp, err := h.Store.NewCode()
	if errors.Is(err, auth.ErrTooManyLocalCodes) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"detail": map[string]any{"code": "too_many_codes", "message": err.Error()}})
		return
	}
	if err != nil {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("request failed")
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": "code_not_created"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{
		"code":       code,
		"expires_at": exp.UTC().Format(time.RFC3339),
		"expires_in": int(auth.LocalCodeTTL.Seconds()),
	})
}

func (h *LocalSignInHandler) Exchange(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if reason := notFromThisMachine(r); reason != "" {
		writeJSON(w, http.StatusForbidden, map[string]any{"detail": map[string]any{"code": "not_local", "message": reason}})
		return
	}
	if mt := strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]); !strings.EqualFold(mt, "application/json") {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"detail": "json_required"})
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, localSignInBodyLimit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid_body"})
		return
	}
	token, exp, ok := h.Store.Exchange(strings.TrimSpace(body.Code))
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": map[string]any{"code": "invalid_code", "message": "this sign-in code is unknown, already used or expired; ask for a new one with tide dashboard"}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      token,
		"expires_at": exp.UTC().Format(time.RFC3339),
		"expires_in": int(auth.LocalSessionTTL.Seconds()),
	})
}

func notFromThisMachine(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return "a sign-in code is only accepted from this machine"
	}
	for _, h := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Real-Ip"} {
		if r.Header.Get(h) != "" {
			return "a sign-in code is not accepted through a proxy"
		}
	}
	if !localHostName(r.Host) {
		return "a sign-in code is only accepted for a local address such as 127.0.0.1 or localhost"
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if origin := r.Header.Get("Origin"); origin == "" || !strings.EqualFold(origin, scheme+"://"+r.Host) {
		return "a sign-in code is only accepted from the gateway's own page"
	}
	return ""
}

func localHostName(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if host == "" {
		return false
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
