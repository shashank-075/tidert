package mcpoauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/tidert/tidert/runtime/internal/platform/safehttp"
)

func TestFlow_OnASharedDaemonTheEndpointsAnMCPServerGivesNeverReachItsPrivateNetwork(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"t","token_type":"bearer","client_id":"c"}`))
	}))
	defer srv.Close()
	ra := resolvedAuth{ClientID: "c", TokenURL: srv.URL + "/token", RevokeURL: srv.URL + "/revoke"}
	ctx := context.Background()

	t.Setenv(safehttp.EgressGuardEnv, "1")
	f := NewFlow()
	if _, err := f.exchange(ctx, ra, "code", "https://app/cb", ""); err == nil {
		t.Error("the token exchange reached a private address")
	}
	if err := f.revoke(ctx, ra, "t"); err == nil {
		t.Error("the revocation reached a private address")
	}
	if _, err := registerClient(ctx, newClientStore(nil, nil).http, srv.URL+"/register", "tide", "https://app/cb", ""); err == nil {
		t.Error("the client registration reached a private address")
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("%d requests reached the private network", n)
	}

	t.Setenv(safehttp.EgressGuardEnv, "")
	if _, err := NewFlow().exchange(ctx, ra, "code", "https://app/cb", ""); err != nil {
		t.Fatalf("on a daemon of one user the server on its own machine is reached: %v", err)
	}
}
