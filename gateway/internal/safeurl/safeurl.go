package safeurl

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	AllowedPrivateHostsEnv = "TIDE_GATEWAY_ALLOWED_PRIVATE_HOSTS"
	AllowLoopbackEnv       = "TIDE_GATEWAY_ALLOW_LOOPBACK"
)

var (
	cgnatPrefix     = netip.MustParsePrefix("100.64.0.0/10")
	benchmarkPrefix = netip.MustParsePrefix("198.18.0.0/15")
	ietfProtoPrefix = netip.MustParsePrefix("192.0.0.0/24")
	broadcastPrefix = netip.MustParsePrefix("255.255.255.255/32")
	nat64WellKnown  = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local      = netip.MustParsePrefix("64:ff9b:1::/48")
	discardV6Prefix = netip.MustParsePrefix("100::/64")
	docV6Prefix     = netip.MustParsePrefix("2001:db8::/32")
)

type allowSpec struct {
	hosts    map[string]bool
	addrs    map[netip.Addr]bool
	prefixes []netip.Prefix
}

func loadAllowSpec() allowSpec {
	spec := allowSpec{
		hosts: make(map[string]bool),
		addrs: make(map[netip.Addr]bool),
	}
	raw := strings.TrimSpace(os.Getenv(AllowedPrivateHostsEnv))
	if raw == "" {
		return spec
	}
	for _, entry := range strings.Split(raw, ",") {
		e := strings.ToLower(strings.TrimSpace(entry))
		if e == "" {
			continue
		}
		if p, err := netip.ParsePrefix(e); err == nil {
			spec.prefixes = append(spec.prefixes, p.Masked())
			continue
		}
		if a, err := netip.ParseAddr(e); err == nil {
			spec.addrs[a.Unmap()] = true
			continue
		}
		spec.hosts[e] = true
	}
	return spec
}

func (s allowSpec) allowsHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return false
	}
	if s.hosts[h] {
		return true
	}
	if a, err := netip.ParseAddr(h); err == nil {
		return s.allowsAddr(a)
	}
	return false
}

func (s allowSpec) allowsAddr(a netip.Addr) bool {
	u := a.Unmap()
	if s.addrs[u] {
		return true
	}
	for _, p := range s.prefixes {
		if p.Contains(u) {
			return true
		}
	}
	return false
}

func loopbackAllowed() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(AllowLoopbackEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func isBlockedHostname(host string, allowLoop bool, spec allowSpec) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" {
		return true
	}
	if spec.allowsHost(h) {
		return false
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return !allowLoop
	}
	if h == "instance-data" || h == "metadata" || h == "metadata.google.internal" ||
		strings.HasSuffix(h, ".internal") || strings.HasSuffix(h, ".local") {
		return true
	}
	return false
}

func IsBlockedAddr(addr netip.Addr) bool {
	return isBlockedAddr(addr, loopbackAllowed(), loadAllowSpec())
}

func isBlockedAddr(addr netip.Addr, allowLoop bool, spec allowSpec) bool {
	if !addr.IsValid() {
		return true
	}
	ip := addr.Unmap()
	if spec.allowsAddr(ip) {
		return false
	}
	if ip.Is6() && (nat64WellKnown.Contains(ip) || nat64Local.Contains(ip)) {
		b := ip.As16()
		v4 := netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		return isBlockedAddr(v4, allowLoop, spec)
	}
	if ip.IsLoopback() {
		return !allowLoop
	}
	if ip.IsUnspecified() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return true
	}
	if ip.Is4() {
		if cgnatPrefix.Contains(ip) || benchmarkPrefix.Contains(ip) || ietfProtoPrefix.Contains(ip) || broadcastPrefix.Contains(ip) {
			return true
		}
	} else {
		if discardV6Prefix.Contains(ip) || docV6Prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func ValidateEndpoint(rawURL string, requireHTTPS bool) error {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		return errors.New("safeurl: empty url")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("safeurl: invalid url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("safeurl: unsupported scheme %q", u.Scheme)
	}
	if u.User != nil {
		return errors.New("safeurl: userinfo is not allowed in endpoint url")
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("safeurl: missing host")
	}
	spec := loadAllowSpec()
	allowLoop := loopbackAllowed()
	if requireHTTPS && scheme != "https" {
		isLoopHost := strings.EqualFold(host, "localhost")
		if a, perr := netip.ParseAddr(host); perr == nil && a.Unmap().IsLoopback() {
			isLoopHost = true
		}
		if !spec.allowsHost(host) && !(allowLoop && isLoopHost) {
			return errors.New("safeurl: https scheme is required")
		}
	}
	if isBlockedHostname(host, allowLoop, spec) {
		return fmt.Errorf("safeurl: blocked host %q", host)
	}
	if a, perr := netip.ParseAddr(host); perr == nil {
		if !spec.allowsHost(host) && isBlockedAddr(a, allowLoop, spec) {
			return fmt.Errorf("safeurl: blocked address %s", a.String())
		}
	}
	return nil
}

func NewTransport() *http.Transport {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, fmt.Errorf("safeurl: invalid address %q: %w", address, err)
			}
			spec := loadAllowSpec()
			allowLoop := loopbackAllowed()
			if isBlockedHostname(host, allowLoop, spec) {
				return nil, fmt.Errorf("safeurl: blocked host %q", host)
			}
			explicitHostAllowed := spec.allowsHost(host)
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("safeurl: no addresses resolved for %q", host)
			}
			for _, ip := range ips {
				if !explicitHostAllowed && isBlockedAddr(ip, allowLoop, spec) {
					return nil, fmt.Errorf("safeurl: blocked resolved address %s for %q", ip.String(), host)
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].Unmap().String(), port))
		},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

func NewClient(timeout time.Duration, requireHTTPS bool) *http.Client {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: NewTransport(),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("safeurl: too many redirects")
			}
			if err := ValidateEndpoint(req.URL.String(), requireHTTPS); err != nil {
				return err
			}
			if len(via) > 0 && !strings.EqualFold(via[0].URL.Host, req.URL.Host) {
				req.Header.Del("Authorization")
				req.Header.Del("X-Api-Key")
				req.Header.Del("x-api-key")
			}
			return nil
		},
	}
}

func SameEndpointOrigin(oldURL, newURL string) bool {
	oldTrim := strings.TrimSpace(oldURL)
	newTrim := strings.TrimSpace(newURL)
	if oldTrim == newTrim {
		return true
	}
	if oldTrim == "" || newTrim == "" {
		return false
	}
	uo, err1 := url.Parse(oldTrim)
	un, err2 := url.Parse(newTrim)
	if err1 != nil || err2 != nil {
		return false
	}
	so := strings.ToLower(uo.Scheme)
	sn := strings.ToLower(un.Scheme)
	if so == "https" && sn != "https" {
		return false
	}
	return strings.EqualFold(uo.Hostname(), un.Hostname()) && effectivePort(uo) == effectivePort(un)
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}
