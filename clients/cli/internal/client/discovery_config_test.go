package client

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiscover_FindsTheDaemonOnThePortItsConfigNames(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(EnvDaemonURL, "")
	t.Setenv("TIDE_SERVER__PORT", "")
	t.Setenv("TIDE_SERVER__HOST", "")
	if got := Discover(); got != DefaultDaemonURL {
		t.Fatalf("no config: %s", got)
	}
	write := func(s string) {
		_ = os.MkdirAll(filepath.Join(home, ".tide"), 0o700)
		if err := os.WriteFile(filepath.Join(home, ".tide", "config.yaml"), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("server:\n  host: \"127.0.0.1\"\n  port: 8953\n")
	if got := Discover(); got != "http://127.0.0.1:8953" {
		t.Fatalf("the config's port: %s", got)
	}
	write("server:\n  host: 0.0.0.0\n  port: \"${TIDE_TEST_PORT:-9100}\"\n")
	if got := Discover(); got != "http://127.0.0.1:9100" {
		t.Fatalf("a default in the config: %s", got)
	}
	t.Setenv("TIDE_TEST_PORT", "9200")
	if got := Discover(); got != "http://127.0.0.1:9200" {
		t.Fatalf("a variable in the config: %s", got)
	}
	t.Setenv("TIDE_SERVER__PORT", "9300")
	if got := Discover(); got != "http://127.0.0.1:9300" {
		t.Fatalf("the variable that overrides the port: %s", got)
	}
	write("server:\n  host: \"::1\"\n  port: 8953\n")
	t.Setenv("TIDE_SERVER__PORT", "")
	if got := Discover(); got != "http://[::1]:8953" {
		t.Fatalf("an IPv6 host: %s", got)
	}
	t.Setenv(EnvDaemonURL, "http://example.test:1")
	if got := Discover(); got != "http://example.test:1" {
		t.Fatalf("TIDE_URL wins: %s", got)
	}
}
