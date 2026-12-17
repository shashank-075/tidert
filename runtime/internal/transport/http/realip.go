package http

import (
	"net"
	"net/http"
	"os"
	"strings"
)

func trustPrivateProxy() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("TIDE_TRUST_PRIVATE_PROXY")))
	return v != "0" && v != "false" && v != "no"
}

func proxiedClientIP(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ip := forwardedClientIP(r); ip != "" {
			r.RemoteAddr = ip
		}
		h.ServeHTTP(w, r)
	})
}

// forwardedClientIP: behind our own proxy (a local peer), the last
// X-Forwarded-For hop — the one that proxy added; and when that hop is a
// Cloudflare edge, the CF-Connecting-IP it sets. A client-written header is
// never believed: only a hop we trust may name the address before it.
func forwardedClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip != nil && (ip.IsLoopback() || (ip.IsPrivate() && trustPrivateProxy())) {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			if hop := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); hop != nil {
				ip = hop
			}
		}
	}
	if ip != nil && isCloudflare(ip) {
		if cf := net.ParseIP(strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))); cf != nil {
			ip = cf
		}
	}
	if ip == nil || ip.String() == host {
		return ""
	}
	return ip.String()
}

// https://www.cloudflare.com/ips/
var cloudflareNets = func() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range []string{
		"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22",
		"141.101.64.0/18", "108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20",
		"197.234.240.0/22", "198.41.128.0/17", "162.158.0.0/15", "104.16.0.0/13",
		"104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
		"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32",
		"2405:8100::/32", "2a06:98c0::/29", "2c0f:f248::/32",
	} {
		if _, n, err := net.ParseCIDR(c); err == nil {
			out = append(out, n)
		}
	}
	return out
}()

func isCloudflare(ip net.IP) bool {
	for _, n := range cloudflareNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}
