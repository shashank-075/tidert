package server

import (
	"net"
	nethttp "net/http"
	"net/url"
	"strings"

	"github.com/tidert/tidert/runtime/internal/platform/config"
)

// localHostGuard refuses other host names while auth is off. Only /channels/ keeps answering them, because a platform
// posts there through a public name: each channel checks who calls.
func localHostGuard(cfg *config.Config) func(nethttp.Handler) nethttp.Handler {
	if cfg == nil || (cfg.Auth.Enabled && !cfg.Auth.DevMode) {
		return nil
	}
	allowed := map[string]bool{}
	if u, err := url.Parse(strings.TrimSpace(cfg.Server.PublicBaseURL)); err == nil && u.Hostname() != "" {
		allowed[strings.ToLower(u.Hostname())] = true
	}
	return func(next nethttp.Handler) nethttp.Handler {
		return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
			if !localRequestHost(r.Host, allowed) && !underChannels(r.URL.Path) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(nethttp.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"code":"host_not_local","message":"authentication is off, so this runtime only answers requests addressed to 127.0.0.1, ::1 or localhost; turn auth on to serve another host name"}}`))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func localRequestHost(hostport string, allowed map[string]bool) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if host == "" {
		return false
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || allowed[host] {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
