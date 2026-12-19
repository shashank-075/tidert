package middleware

import (
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"

	"github.com/tidert/tidert/gateway/internal/ratelimit"
)

const TrustedProxiesEnv = "TIDE_GATEWAY_TRUSTED_PROXIES"

func RateLimitByIP(rl *ratelimit.Limiter, trustProxyHeaders bool) func(http.Handler) http.Handler {
	return RateLimitByIPWithServiceProof(rl, trustProxyHeaders, "")
}

func RateLimitByIPWithServiceProof(rl *ratelimit.Limiter, trustProxyHeaders bool, serviceProof string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if rl == nil {
				next.ServeHTTP(w, r)
				return
			}
			if serviceProof != "" && serviceProofValid(r, serviceProof) {
				next.ServeHTTP(w, r)
				return
			}
			ip := clientIP(r, trustProxyHeaders)
			if ip == "" {
				next.ServeHTTP(w, r)
				return
			}
			if !rl.Allow(ip) {
				_, _, resetSec := rl.Snapshot(ip)
				if resetSec < 1 {
					resetSec = 1
				}
				retry := strconv.Itoa(resetSec)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", retry)
				w.WriteHeader(http.StatusTooManyRequests)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"detail": map[string]any{
						"code":                "ip_rate_limit_exceeded",
						"retry_after_seconds": resetSec,
					},
				})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func isTrustedProxyAddr(raw string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	ip := addr.Unmap()
	if spec := strings.TrimSpace(os.Getenv(TrustedProxiesEnv)); spec != "" {
		for _, entry := range strings.Split(spec, ",") {
			e := strings.TrimSpace(entry)
			if e == "" {
				continue
			}
			if p, perr := netip.ParsePrefix(e); perr == nil && p.Contains(ip) {
				return true
			}
			if a, aerr := netip.ParseAddr(e); aerr == nil && a.Unmap() == ip {
				return true
			}
		}
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

func remoteHost(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return strings.TrimSpace(remoteAddr)
	}
	return host
}

func clientIP(r *http.Request, trustProxyHeaders bool) string {
	peer := remoteHost(r.RemoteAddr)
	if trustProxyHeaders && isTrustedProxyAddr(peer) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			var lastValid string
			for i := len(parts) - 1; i >= 0; i-- {
				p := strings.TrimSpace(parts[i])
				if p == "" {
					continue
				}
				addr, err := netip.ParseAddr(p)
				if err != nil {
					continue
				}
				norm := addr.Unmap().String()
				lastValid = norm
				if !isTrustedProxyAddr(norm) {
					return norm
				}
			}
			if lastValid != "" {
				return lastValid
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			if addr, err := netip.ParseAddr(xri); err == nil {
				return addr.Unmap().String()
			}
		}
	}
	return peer
}
