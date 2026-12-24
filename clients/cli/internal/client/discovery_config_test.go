package client

import (
	"os"
	"path/filepath"
	"strconv"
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

func TestDiscover_FindsTheRunningDaemonByTheFileItWrites(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(EnvDaemonURL, "")
	t.Setenv("TIDE_SERVER__PORT", "")
	t.Setenv("TIDE_SERVER__HOST", "")
	dir := filepath.Join(home, ".tide")
	_ = os.MkdirAll(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("server:\n  port: 8000\n"), 0o600)
	write := func(s string) {
		if err := os.WriteFile(filepath.Join(dir, "daemon.json"), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"host":"0.0.0.0","port":8100,"pid":` + strconv.Itoa(os.Getpid()) + `}`)
	if got := Discover(); got != "http://127.0.0.1:8100" {
		t.Fatalf("a daemon started with TIDE_SERVER__PORT=8100 is found: %s", got)
	}
	write(`{"port":8100,"pid":999999999}`)
	if got := Discover(); got != "http://127.0.0.1:8000" {
		t.Fatalf("the file of a daemon that is gone is not trusted: %s", got)
	}
	t.Setenv(EnvDaemonURL, "http://10.0.0.2:9000")
	if got := Discover(); got != "http://10.0.0.2:9000" {
		t.Fatalf("TIDE_URL still wins: %s", got)
	}
}
