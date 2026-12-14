package safehttp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

var ErrBlockedHost = errors.New("blocked by SSRF guard")

func BlockedIP(ip net.IP) bool {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified() ||
		cgnat(ip) ||
		ownAddress(ip)
}

var (
	ownOnce  sync.Once
	ownAddrs []net.IP
)

func ownAddress(ip net.IP) bool {
	ownOnce.Do(func() {
		addrs, _ := net.InterfaceAddrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok {
				ownAddrs = append(ownAddrs, n.IP)
			}
		}
	})
	for _, own := range ownAddrs {
		if own.Equal(ip) {
			return true
		}
	}
	return false
}

func cgnat(ip net.IP) bool {
	v4 := ip.To4()
	return v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127
}

func guardedDial(resolver *net.Resolver, named map[string]bool) func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := resolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		var lastErr error
		for _, ipa := range ips {
			if BlockedIP(ipa.IP) && !privateHostPermitted(named, host, ipa.IP) {
				lastErr = fmt.Errorf("%w: %s resolves to forbidden address %s", ErrBlockedHost, host, ipa.IP)
				continue
			}
			conn, derr := d.DialContext(ctx, network, net.JoinHostPort(ipa.IP.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("%w: %s did not resolve to any address", ErrBlockedHost, host)
		}
		return nil, lastErr
	}
}

// Transport returns a new transport, for a caller that changes its settings.
// Every transport keeps its own connections: a caller that does not change
// them uses Shared, or each request opens a new connection.
func Transport(allowPrivate bool) *http.Transport {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
	if allowPrivate {
		tr.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	} else {
		tr.DialContext = guardedDial(net.DefaultResolver, nil)
	}
	return tr
}

var (
	sharedOnce [2]sync.Once
	shared     [2]*http.Transport
)

// Shared returns the process-wide transport for allowPrivate, so requests
// reuse their connections. A connection opened where private addresses are
// allowed is never lent to a request where they are not: each setting has its
// own pool.
func Shared(allowPrivate bool) *http.Transport {
	i := 0
	if allowPrivate {
		i = 1
	}
	sharedOnce[i].Do(func() { shared[i] = Transport(allowPrivate) })
	return shared[i]
}

// Client returns a client over the shared transport for allowPrivate. It is
// cheap: build one per call when the timeout or the redirect policy differs.
func Client(timeout time.Duration, allowPrivate bool, checkRedirect func(*http.Request, []*http.Request) error) *http.Client {
	return &http.Client{Timeout: timeout, Transport: Shared(allowPrivate), CheckRedirect: checkRedirect}
}

const EgressGuardEnv = "TIDE_EGRESS_GUARD"

const PrivateHostsEnv = "TIDE_MCP_PRIVATE_HOSTS"

func EgressGuarded() bool { return os.Getenv(EgressGuardEnv) == "1" }

func privateHosts() map[string]bool {
	named := map[string]bool{}
	for _, h := range strings.Split(os.Getenv(PrivateHostsEnv), ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			named[h] = true
		}
	}
	return named
}

func privateHostPermitted(named map[string]bool, host string, ip net.IP) bool {
	if !named[strings.ToLower(host)] {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	return !(ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || ownAddress(ip))
}

func DialContext() func(ctx context.Context, network, addr string) (net.Conn, error) {
	if EgressGuarded() {
		return guardedDial(net.DefaultResolver, privateHosts())
	}
	return (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
}
