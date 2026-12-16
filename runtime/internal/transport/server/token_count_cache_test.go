package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/contextsvc"
	"github.com/tidert/tidert/runtime/internal/application/tokencount"
	"github.com/tidert/tidert/runtime/internal/infrastructure/tokenizer"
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
		_, _ = h.CountEach(context.Background(), []string{"hello"}, "generic", "mimo-v2.5-free", auth)
	}
	if calls.Load() != 1 {
		t.Fatalf("the gateway is asked once, then remembered as unable to count this model, got %d calls", calls.Load())
	}
	_, _ = h.CountEach(context.Background(), []string{"hello"}, "generic", "another-model", auth)
	if calls.Load() != 2 {
		t.Fatalf("another model is still asked, got %d calls", calls.Load())
	}
}

type recordingWorker struct{ asked []string }

func (w *recordingWorker) CountEach(_ context.Context, texts []string, _, model string) ([]int, error) {
	w.asked = append(w.asked, model)
	if model != "deepseek-ai/DeepSeek-V4.1-Flash" {
		return nil, errors.New("no tokenizer.json for " + model)
	}
	return make([]int, len(texts)), nil
}

func (w *recordingWorker) CountConversation(context.Context, string, []string, []string, []tokenizer.ChatMessage) (int, bool, error) {
	return 0, false, nil
}

// The gateway serves models under aliases no tokenizer is published under: the worker counts with the tokenizer the
// gateway names, at once, without a failed try on the alias nor a call to the gateway's count_tokens.
func TestTokenCount_TheTokenizerTheGatewayNamesIsUsedFirst(t *testing.T) {
	var gatewayCalls atomic.Int32
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayCalls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer gw.Close()
	worker := &recordingWorker{}
	h := &hybridCounter{worker: worker, gateway: tokencount.NewGatewayCounter(gw.Client()), gatewayURL: gw.URL,
		gatewayRealModel: func(_ context.Context, _, alias string) (string, bool) {
			return map[string]string{"deepseek/deepseek-v4.1-flash": "deepseek-ai/DeepSeek-V4.1-Flash"}[alias], true
		}}
	if _, err := h.CountEach(context.Background(), []string{"hello"}, "openai", "deepseek/deepseek-v4.1-flash", contextsvc.Auth{UserJWT: "jwt"}); err != nil {
		t.Fatal(err)
	}
	if len(worker.asked) != 1 || worker.asked[0] != "deepseek-ai/DeepSeek-V4.1-Flash" || gatewayCalls.Load() != 0 {
		t.Fatalf("worker asked %v, gateway called %d times; want one count with the named tokenizer", worker.asked, gatewayCalls.Load())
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
