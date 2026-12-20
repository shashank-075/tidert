package tokencount

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The gateway address is configured with or without /v1: both reach the same count_tokens route.
func TestGatewayCounter_ReachesTheRouteWhateverTheAddressEndsWith(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/count_tokens" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"tokens":7}`))
	}))
	defer gw.Close()
	for _, suffix := range []string{"", "/", "/v1", "/v1/"} {
		counts, err := NewGatewayCounter(gw.Client()).CountEach(context.Background(), []string{"hello"}, "anthropic", "a-model", gw.URL+suffix, "jwt")
		if err != nil || len(counts) != 1 || counts[0] != 7 {
			t.Errorf("address ending with %q: counts %v, err %v", suffix, counts, err)
		}
	}
}
