package config

import (
	"net/url"
	"runtime"
	"strings"
	"testing"

	modalconfig "github.com/tidert/tidert/gateway/internal/modal/config"
)

func TestDefaults_TheGatewayNeverProxiesMediaToItself(t *testing.T) {
	for _, k := range []string{"TIDE_GATEWAY_ADDR", "TIDE_GATEWAY_MODAL_PROXY_URL", "TIDE_MODAL_ADDR"} {
		t.Setenv(k, "")
	}
	c := Load()
	m := modalconfig.Load()
	u, err := url.Parse(c.ModalProxyURL)
	if err != nil {
		t.Fatal(err)
	}
	gw := c.ListenAddr[strings.LastIndex(c.ListenAddr, ":")+1:]
	if u.Port() == gw {
		t.Fatalf("the gateway listens on %s and sends media to %s: itself", c.ListenAddr, c.ModalProxyURL)
	}
	if u.Port() != m.ListenAddr[strings.LastIndex(m.ListenAddr, ":")+1:] {
		t.Fatalf("media goes to %s but the media service listens on %s", c.ModalProxyURL, m.ListenAddr)
	}
	if gw != "8002" {
		t.Fatalf("the image's healthcheck probes 8002, the gateway listens on %s", c.ListenAddr)
	}
}

func TestDefaults_GatewayConcurrencyAndUsageSettings(t *testing.T) {
	for _, k := range []string{
		"TIDE_GATEWAY_H2_MAX_CONCURRENT_STREAMS",
		"TIDE_GATEWAY_USAGE_WORKERS",
		"TIDE_GATEWAY_USAGE_QUEUE_SIZE",
	} {
		t.Setenv(k, "")
	}
	c := Load()
	if c.H2MaxConcurrentStreams != 4096 {
		t.Fatalf("H2MaxConcurrentStreams = %d, want 4096", c.H2MaxConcurrentStreams)
	}
	wantWorkers := max(8, runtime.NumCPU())
	if c.UsageWorkers != wantWorkers {
		t.Fatalf("UsageWorkers = %d, want %d", c.UsageWorkers, wantWorkers)
	}
	if c.UsageQueueSize != 65536 {
		t.Fatalf("UsageQueueSize = %d, want 65536", c.UsageQueueSize)
	}

	t.Setenv("TIDE_GATEWAY_H2_MAX_CONCURRENT_STREAMS", "8192")
	t.Setenv("TIDE_GATEWAY_USAGE_WORKERS", "16")
	t.Setenv("TIDE_GATEWAY_USAGE_QUEUE_SIZE", "131072")
	overridden := Load()
	if overridden.H2MaxConcurrentStreams != 8192 || overridden.UsageWorkers != 16 || overridden.UsageQueueSize != 131072 {
		t.Fatalf("env overrides ignored: %+v", overridden)
	}
}
