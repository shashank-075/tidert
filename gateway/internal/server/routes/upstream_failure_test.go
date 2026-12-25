package routes

import (
	"net"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/tidert/tidert/gateway/internal/categories"
	"github.com/tidert/tidert/gateway/internal/routehealth"
)

// WITH an alternate route (hasFailover=true): a timeout/network error must
// quarantine the credential on the FIRST failure so the next request routes
// around the dead upstream, whereas a 5xx (upstream up but erroring) stays
// count-based.
func TestMarkUpstreamFailure_TimeoutQuarantinesImmediately(t *testing.T) {
	policy := categories.Policy{FailsBeforeBlock: 3, DefaultCooldownS: 30}

	t.Run("network timeout (status 0) blocks on first failure", func(t *testing.T) {
		h := &ChatHandler{Health: routehealth.New()}
		h.markUpstreamFailure("cred-timeout", "network", "dial timeout", 0, policy, true)
		if !h.Health.IsBlocked("cred-timeout") {
			t.Fatal("a network timeout must quarantine the credential immediately")
		}
	})

	t.Run("504 gateway timeout blocks on first failure", func(t *testing.T) {
		h := &ChatHandler{Health: routehealth.New()}
		h.markUpstreamFailure("cred-504", "http", "gateway timeout", 504, policy, true)
		if !h.Health.IsBlocked("cred-504") {
			t.Fatal("a 504 must quarantine immediately")
		}
	})

	t.Run("single 500 does NOT block yet (transient, count-based)", func(t *testing.T) {
		h := &ChatHandler{Health: routehealth.New()}
		h.markUpstreamFailure("cred-500", "http", "internal error", 500, policy, true)
		if h.Health.IsBlocked("cred-500") {
			t.Fatal("a single 500 should not block before fails_before_block")
		}
		// ...but the third does.
		h.markUpstreamFailure("cred-500", "http", "internal error", 500, policy, true)
		h.markUpstreamFailure("cred-500", "http", "internal error", 500, policy, true)
		if !h.Health.IsBlocked("cred-500") {
			t.Fatal("3 consecutive 500s should block")
		}
	})

	t.Run("401 blocks immediately", func(t *testing.T) {
		h := &ChatHandler{Health: routehealth.New()}
		h.markUpstreamFailure("cred-auth", "auth", "invalid key", 401, policy, true)
		if !h.Health.IsBlocked("cred-auth") {
			t.Fatal("401 must block immediately")
		}
	})
}

// SOLE ROUTE (hasFailover=false): a TRANSIENT failure must NOT quarantine the
// credential — there is nowhere to fail over to, so blocking would only turn one
// transient failure into a run of misleading 403s. Genuine credential breakage
// (401/403/402) still blocks so the operator sees it and requests fail honestly.
func TestMarkUpstreamFailure_SoleRouteDoesNotQuarantineTransient(t *testing.T) {
	policy := categories.Policy{FailsBeforeBlock: 1, DefaultCooldownS: 30}

	t.Run("timeout (status 0) does NOT block a sole route", func(t *testing.T) {
		h := &ChatHandler{Health: routehealth.New()}
		h.markUpstreamFailure("cred-solo", "network", "deadline exceeded", 0, policy, false)
		if h.Health.IsBlocked("cred-solo") {
			t.Fatal("a sole-route timeout must NOT quarantine — nowhere to fail over to")
		}
	})

	t.Run("504 does NOT block a sole route", func(t *testing.T) {
		h := &ChatHandler{Health: routehealth.New()}
		h.markUpstreamFailure("cred-solo", "http", "gateway timeout", 504, policy, false)
		if h.Health.IsBlocked("cred-solo") {
			t.Fatal("a sole-route 504 must NOT quarantine")
		}
	})

	t.Run("429 does NOT block a sole route", func(t *testing.T) {
		h := &ChatHandler{Health: routehealth.New()}
		h.markUpstreamFailure("cred-solo", "rate_limit", "too many requests", 429, policy, false)
		if h.Health.IsBlocked("cred-solo") {
			t.Fatal("a sole-route 429 must NOT quarantine — let the caller retry")
		}
	})

	t.Run("500 does NOT block a sole route", func(t *testing.T) {
		h := &ChatHandler{Health: routehealth.New()}
		h.markUpstreamFailure("cred-solo", "http", "internal error", 500, policy, false)
		if h.Health.IsBlocked("cred-solo") {
			t.Fatal("a sole-route 5xx must NOT quarantine")
		}
	})

	t.Run("402 STILL blocks a sole route (genuine out-of-credit)", func(t *testing.T) {
		h := &ChatHandler{Health: routehealth.New()}
		h.markUpstreamFailure("cred-solo", "billing", "insufficient balance", 402, policy, false)
		if !h.Health.IsBlocked("cred-solo") {
			t.Fatal("402 out-of-credit must still block even without failover")
		}
	})

	t.Run("401 STILL blocks a sole route (genuine auth failure)", func(t *testing.T) {
		h := &ChatHandler{Health: routehealth.New()}
		h.markUpstreamFailure("cred-solo", "auth", "invalid key", 401, policy, false)
		if !h.Health.IsBlocked("cred-solo") {
			t.Fatal("401 auth failure must still block even without failover")
		}
	})
}

func TestMarkUpstreamFailure_ARefusedRequestIsNotABrokenRoute(t *testing.T) {
	policy := categories.Policy{FailsBeforeBlock: 3, DefaultCooldownS: 30}
	for _, status := range []int{400, 413, 422} {
		h := &ChatHandler{Health: routehealth.New()}
		for range 10 {
			h.markUpstreamFailure("cred", "bad_request", "prompt is too long", status, policy, true)
		}
		if h.Health.IsBlocked("cred") {
			t.Errorf("%d: conversations too long for the model must not block the route", status)
		}
	}
}

// Whoever runs the gateway reads why a provider could not be reached. Users read it too, so the address stays out.
func TestUpstreamFailure_SaysWhyWithoutTheAddress(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	_, refused := net.Dial("tcp", addr)
	unknown := &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "models.internal", Server: "10.0.0.2:53"}}

	for want, cause := range map[string]error{"connection refused": refused, "no such host": unknown} {
		got := errMessageBfChat(&schemas.BifrostError{Error: &schemas.ErrorField{Message: schemas.ErrProviderNetworkError, Error: cause}})
		if !strings.HasSuffix(got, want) || strings.Contains(got, addr) || strings.Contains(got, "internal") || strings.Contains(got, "10.0.0.2") {
			t.Errorf("%v: recorded as %q", cause, got)
		}
	}
}
