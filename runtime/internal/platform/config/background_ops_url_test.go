package config_test

import (
	"testing"

	"github.com/tidert/tidert/runtime/internal/platform/config"
)

func TestLoad_AManagedBackgroundGetsTheAddressItListensOn(t *testing.T) {
	clearTideRTEnv(t)
	cfg, err := config.Load(writeTempYAML(t, "background:\n  manage: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Background.OpsURL != config.DefaultBackgroundOpsURL {
		t.Fatalf("OpsURL = %q, want %q", cfg.Background.OpsURL, config.DefaultBackgroundOpsURL)
	}
}

func TestLoad_AnUnmanagedBackgroundGetsNoAddress(t *testing.T) {
	clearTideRTEnv(t)
	cfg, err := config.Load(writeTempYAML(t, "server:\n  port: 8000\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Background.OpsURL != "" {
		t.Fatalf("OpsURL = %q, want empty", cfg.Background.OpsURL)
	}
}

func TestLoad_AGivenBackgroundAddressIsKept(t *testing.T) {
	clearTideRTEnv(t)
	cfg, err := config.Load(writeTempYAML(t, "background:\n  manage: true\n  ops_url: http://127.0.0.1:9191\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Background.OpsURL != "http://127.0.0.1:9191" {
		t.Fatalf("OpsURL = %q", cfg.Background.OpsURL)
	}
}
