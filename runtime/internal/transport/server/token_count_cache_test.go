package server

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/contextsvc"
	"github.com/tidert/tidert/runtime/internal/application/tokencount"
	"github.com/tidert/tidert/runtime/internal/platform/config"
)

func TestTokenCount_AModelTheGatewayCannotCountIsNotAskedAgain(t *testing.T) {
	var calls atomic.Int32
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = w.Write([]byte(`{"error":"unsupported_compat"}`))
	}))
	defer gw.Close()
	h := &hybridCounter{gateway: tokencount.NewGatewayCounter(gw.Client()), gatewayURL: gw.URL}
	auth := contextsvc.Auth{UserJWT: "jwt"}
	for i := 0; i < 5; i++ {
		_, _ = h.CountEach(context.Background(), []string{"hello"}, "generic", "house-model", auth)
	}
	if calls.Load() != 1 {
		t.Fatalf("the gateway is asked once, then remembered as unable to count this model, got %d calls", calls.Load())
	}
	_, _ = h.CountEach(context.Background(), []string{"hello"}, "generic", "another-model", auth)
	if calls.Load() != 2 {
		t.Fatalf("another model is still asked, got %d calls", calls.Load())
	}
}

// The process counts a model with a public tokenizer by itself, under the name it is asked with or under the one the
// gateway gives for an alias, and never asks the gateway's count_tokens for it.
func TestTokenCount_APublicTokenizerIsNeverAskedOverTheNetwork(t *testing.T) {
	var gatewayCalls atomic.Int32
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayCalls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer gw.Close()
	h := &hybridCounter{gateway: tokencount.NewGatewayCounter(gw.Client()), gatewayURL: gw.URL,
		gatewayRealModel: func(_ context.Context, _, alias string) (string, bool) {
			return map[string]string{"house-fast": "deepseek-ai/DeepSeek-V4.1-Flash"}[alias], true
		}}
	for _, model := range []string{"deepseek/deepseek-v4.1-flash", "house-fast"} {
		got, err := h.CountEach(context.Background(), []string{"'Documents hello"}, "openai", model, contextsvc.Auth{UserJWT: "jwt"})
		want, _ := tokencount.OfflineExactCount("'Documents hello", "deepseek-chat")
		if err != nil || len(got) != 1 || got[0] != want {
			t.Fatalf("%s: %v, %v; want %d", model, got, err, want)
		}
	}
	if gatewayCalls.Load() != 0 {
		t.Fatalf("the gateway was asked %d times", gatewayCalls.Load())
	}
}

// A tokenizer named on the gateway after the runtime cached the alias is picked up once the catalog is stale.
func TestTokenCount_ACachedAliasIsRefreshedWithTheCatalog(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"deepseek/deepseek-v4.1-flash","kind":"chat","real_model_id":"deepseek/deepseek-v4.1-flash","tokenizer_hf_repo":"deepseek-ai/DeepSeek-V4.1-Flash"}]}`))
	}))
	defer gw.Close()
	gwCatalog.mu.Lock()
	gwCatalog.kinds = map[string]string{"deepseek/deepseek-v4.1-flash": "chat"}
	gwCatalog.realModelIDs = map[string]string{"deepseek/deepseek-v4.1-flash": "deepseek/deepseek-v4.1-flash"}
	gwCatalog.at = time.Now().Add(-gwCatalogTTL - time.Minute)
	gwCatalog.mu.Unlock()
	t.Cleanup(func() {
		gwCatalog.mu.Lock()
		gwCatalog.kinds, gwCatalog.realModelIDs, gwCatalog.at = nil, nil, time.Time{}
		gwCatalog.mu.Unlock()
	})
	d := &Daemon{cfg: &config.Config{}, logger: slog.Default()}
	d.cfg.Workers.LLM.GatewayURL = gw.URL
	if real, ok := d.gatewayRealModelID(context.Background(), "user-token", "deepseek/deepseek-v4.1-flash"); !ok || real != "deepseek-ai/DeepSeek-V4.1-Flash" {
		t.Fatalf("got %q %v, want the tokenizer named since", real, ok)
	}
}
