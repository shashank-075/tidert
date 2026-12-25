package app

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/config"
)

// The provider holds every call until all of them have arrived, so a call that
// waits inside the gateway makes the test fail.
func TestCallsToOneProviderDoNotWaitForEachOther(t *testing.T) {
	const calls = 1500
	var arrived atomic.Int64
	all := make(chan struct{})
	up := newUpstream(t)
	up.reply = func(w http.ResponseWriter, _ map[string]any) {
		if arrived.Add(1) == calls {
			close(all)
		}
		select {
		case <-all:
		case <-time.After(20 * time.Second):
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","created":1730000000,"model":"up-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}
	g := newGateway(t, func(c *config.Config) { c.PreAuthIPRPS = 0 })
	g.route(up, "m1", "gpt-4o")

	client := &http.Client{Timeout: 60 * time.Second}
	status := make(chan int, calls)
	for range calls {
		go func() {
			resp, err := client.Post(g.url+"/v1/chat/completions", "application/json",
				strings.NewReader(`{"model":"m1","messages":[{"role":"user","content":"hi"}]}`))
			if err != nil {
				status <- 0
				return
			}
			_ = resp.Body.Close()
			status <- resp.StatusCode
		}()
	}
	select {
	case <-all:
	case <-time.After(20 * time.Second):
		t.Errorf("%d of %d calls reached the provider at the same time", arrived.Load(), calls)
	}
	failed := 0
	for range calls {
		if s := <-status; s != http.StatusOK {
			failed++
		}
	}
	if failed > 0 {
		t.Errorf("%d of %d calls failed", failed, calls)
	}
}
