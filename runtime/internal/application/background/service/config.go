package service

import (
	"crypto/rand"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	DBDriver string
	DBDSN    string
	HTTPAddr string
	Workers  int
	LeaseTTL time.Duration

	DaemonURL  string
	ServiceJWT string

	AuthURL string

	AppsDir   string
	RescanSec int

	OpsToken string

	// PublicURL is the address platforms reach this service at. ChannelTurns and ChannelSends bound what the channel
	// plugins do at once; 0 keeps the host's defaults.
	PublicURL    string
	ChannelTurns int
	ChannelSends int

	PauseAfterFailures int
	TestTriggerTTL     time.Duration
}

func FromEnv() Config {
	opsToken := os.Getenv("TIDE_BG_OPS_TOKEN")
	if opsToken == "" {
		if tok, err := loadOrCreateOpsToken(defaultOpsTokenPath()); err == nil {
			opsToken = tok
		}
	}
	return Config{
		DBDriver:   env("TIDE_BG_DB_DRIVER", "sqlite"),
		DBDSN:      env("TIDE_BG_DB_DSN", "tide-background.db?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"),
		HTTPAddr:   env("TIDE_BG_HTTP_ADDR", "127.0.0.1:8090"),
		Workers:    envInt("TIDE_BG_WORKERS", 16),
		LeaseTTL:   time.Duration(envInt("TIDE_BG_LEASE_TTL_SEC", 120)) * time.Second,
		DaemonURL:  env("TIDE_BG_DAEMON_URL", "http://127.0.0.1:8000"),
		ServiceJWT: os.Getenv("TIDE_BG_SERVICE_JWT"),
		AuthURL:    env("TIDE_BG_AUTH_URL", ""),
		AppsDir:    env("TIDE_BG_APPS_DIR", defaultAppsDir()),
		RescanSec:  envInt("TIDE_BG_RESCAN_SEC", 60),
		OpsToken:   opsToken,

		PublicURL:    env("TIDE_BG_PUBLIC_URL", ""),
		ChannelTurns: envInt("TIDE_BG_CHANNEL_TURNS", 0),
		ChannelSends: envInt("TIDE_BG_CHANNEL_SENDS", 0),

		PauseAfterFailures: envInt("TIDE_BG_PAUSE_AFTER_FAILURES", 5),
		TestTriggerTTL:     time.Duration(envInt("TIDE_BG_TEST_TRIGGER_TTL_SEC", 3600)) * time.Second,
	}
}

func defaultOpsTokenPath() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".tide", "bg-ops.token")
	}
	return filepath.Join(".tide", "bg-ops.token")
}

func loadOrCreateOpsToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		if tok := strings.TrimSpace(string(b)); tok != "" {
			return tok, nil
		}
	}
	raw := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		return "", err
	}
	tok := base64.RawURLEncoding.EncodeToString(raw)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return loadOrCreateOpsToken(path)
		}
		return "", err
	}
	defer f.Close()
	if _, err := f.WriteString(tok); err != nil {
		return "", err
	}
	return tok, nil
}

func defaultAppsDir() string {
	if dir := os.Getenv("TIDE_DATA_DIR"); dir != "" {
		return filepath.Join(dir, "apps")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "apps"
	}
	return filepath.Join(home, ".tide", "apps")
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
