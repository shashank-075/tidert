package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/config"
)

func TestConfig_DefaultsAreApplied(t *testing.T) {
	clearTideRTEnv(t)

	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Host != "127.0.0.1" {
		t.Errorf("Server.Host = %q, want 127.0.0.1", cfg.Server.Host)
	}
	if cfg.Server.Port != 8000 {
		t.Errorf("Server.Port = %d, want 8000", cfg.Server.Port)
	}
	if cfg.Database.Driver != "sqlite" {
		t.Errorf("Database.Driver = %q, want sqlite", cfg.Database.Driver)
	}
	if cfg.Sessions.NumShards != 32 {
		t.Errorf("Sessions.NumShards = %d, want 32", cfg.Sessions.NumShards)
	}
	if !cfg.Sessions.Fsync {
		t.Error("Sessions.Fsync default must be true (event sourcing durability)")
	}
	if cfg.Sessions.FlushInterval != 25*time.Millisecond {
		t.Errorf("Sessions.FlushInterval = %v, want 25ms", cfg.Sessions.FlushInterval)
	}
	if cfg.Workers.LLM.Count != 1 {
		t.Errorf("Workers.LLM.Count = %d, want 1", cfg.Workers.LLM.Count)
	}
	if cfg.Auth.UserIDClaim != "sub" {
		t.Errorf("Auth.UserIDClaim = %q, want sub", cfg.Auth.UserIDClaim)
	}
	for _, o := range cfg.Server.CORSOrigins {
		if strings.Contains(o, "tauri") {
			t.Errorf("the Tauri origins are shared by every Tauri app on the machine and must not be allowed by default: %q", o)
		}
	}
	if len(cfg.Server.CORSOrigins) == 0 {
		t.Error("Server.CORSOrigins default must include localhost dev origins")
	}
}

func TestConfig_YAMLFileOverridesDefaults(t *testing.T) {
	clearTideRTEnv(t)
	path := writeTempYAML(t, `
server:
  host: 0.0.0.0
  port: 9090
  read_timeout: 45s
sessions:
  num_shards: 64
  fsync: false
auth:
  enabled: true
  issuer: https://auth.tidert.dev
  dev_mode: false
`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Server.Host != "0.0.0.0" {
		t.Errorf("Server.Host = %q, want 0.0.0.0", cfg.Server.Host)
	}
	if cfg.Server.Port != 9090 {
		t.Errorf("Server.Port = %d, want 9090", cfg.Server.Port)
	}
	if cfg.Server.ReadTimeout != 45*time.Second {
		t.Errorf("Server.ReadTimeout = %v, want 45s", cfg.Server.ReadTimeout)
	}
	if cfg.Sessions.NumShards != 64 {
		t.Errorf("Sessions.NumShards = %d, want 64", cfg.Sessions.NumShards)
	}
	if cfg.Sessions.Fsync {
		t.Error("Sessions.Fsync should be false after YAML override")
	}
	if !cfg.Auth.Enabled {
		t.Error("Auth.Enabled should be true after YAML override")
	}
	if cfg.Auth.Issuer != "https://auth.tidert.dev" {
		t.Errorf("Auth.Issuer = %q", cfg.Auth.Issuer)
	}
	if cfg.Auth.DevMode {
		t.Error("Auth.DevMode should be false after YAML override")
	}
	if cfg.Server.WriteTimeout != 30*time.Second {
		t.Errorf("WriteTimeout should keep default, got %v", cfg.Server.WriteTimeout)
	}
	if cfg.Workers.LLM.Count != 1 {
		t.Errorf("Workers.LLM.Count should keep default, got %d", cfg.Workers.LLM.Count)
	}
}

func TestConfig_EnvVarOverridesYAML(t *testing.T) {
	clearTideRTEnv(t)
	path := writeTempYAML(t, `
server:
  port: 9090
sessions:
  num_shards: 64
`)
	t.Setenv("TIDE_SERVER__PORT", "12345")
	t.Setenv("TIDE_SESSIONS__NUM_SHARDS", "128")
	t.Setenv("TIDE_AUTH__ENABLED", "true")
	t.Setenv("TIDE_AUTH__JWKS_URL", "https://auth.example.com/.well-known/jwks.json")

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Port != 12345 {
		t.Errorf("env override failed : Server.Port = %d, want 12345", cfg.Server.Port)
	}
	if cfg.Sessions.NumShards != 128 {
		t.Errorf("env override failed : NumShards = %d, want 128", cfg.Sessions.NumShards)
	}
	if !cfg.Auth.Enabled {
		t.Error("env override failed : Auth.Enabled should be true")
	}
}

func TestConfig_EnvVarFormat(t *testing.T) {
	clearTideRTEnv(t)
	t.Setenv("TIDE_DATABASE__DSN", "postgres://prod-db:5432/tide")
	t.Setenv("TIDE_LOGGING__LEVEL", "debug")
	t.Setenv("TIDE_WORKERS__LLM__COUNT", "8")

	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Database.DSN != "postgres://prod-db:5432/tide" {
		t.Errorf("DSN = %q", cfg.Database.DSN)
	}
	if cfg.Logging.Level != "debug" {
		t.Errorf("Logging.Level = %q", cfg.Logging.Level)
	}
	if cfg.Workers.LLM.Count != 8 {
		t.Errorf("Workers.LLM.Count = %d, want 8", cfg.Workers.LLM.Count)
	}
}

func TestConfig_MissingFileIsNotFatal(t *testing.T) {
	clearTideRTEnv(t)
	cfg, err := config.Load(filepath.Join(t.TempDir(), "does-not-exist.yaml"))
	if err != nil {
		t.Fatalf("missing file returned error: %v", err)
	}
	if cfg.Server.Port != 8000 {
		t.Errorf("defaults not applied : Port = %d", cfg.Server.Port)
	}
}

func TestConfig_InvalidYAMLErrors(t *testing.T) {
	clearTideRTEnv(t)
	path := writeTempYAML(t, "server:\n  port: \"unterminated string\n")
	_, err := config.Load(path)
	if err == nil {
		t.Fatal("expected error on malformed YAML")
	}
	if !strings.Contains(err.Error(), "config") {
		t.Errorf("error should mention 'config' context, got: %v", err)
	}
}

func TestConfig_DurationTypeCoercion(t *testing.T) {
	clearTideRTEnv(t)
	path := writeTempYAML(t, `
server:
  read_timeout: 90s
  shutdown_timeout: 5m
sessions:
  flush_interval: 100ms
  state_idle_evict_after: 1h
`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.ReadTimeout != 90*time.Second {
		t.Errorf("ReadTimeout = %v", cfg.Server.ReadTimeout)
	}
	if cfg.Server.ShutdownTimeout != 5*time.Minute {
		t.Errorf("ShutdownTimeout = %v", cfg.Server.ShutdownTimeout)
	}
	if cfg.Sessions.FlushInterval != 100*time.Millisecond {
		t.Errorf("FlushInterval = %v", cfg.Sessions.FlushInterval)
	}
	if cfg.Sessions.StateIdleEvictAfter != time.Hour {
		t.Errorf("StateIdleEvictAfter = %v", cfg.Sessions.StateIdleEvictAfter)
	}
}

func TestConfig_DurationFromEnvVar(t *testing.T) {
	clearTideRTEnv(t)
	t.Setenv("TIDE_SERVER__READ_TIMEOUT", "120s")
	t.Setenv("TIDE_SESSIONS__FLUSH_INTERVAL", "5ms")

	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.ReadTimeout != 120*time.Second {
		t.Errorf("ReadTimeout = %v", cfg.Server.ReadTimeout)
	}
	if cfg.Sessions.FlushInterval != 5*time.Millisecond {
		t.Errorf("FlushInterval = %v", cfg.Sessions.FlushInterval)
	}
}

func TestConfig_SliceFields(t *testing.T) {
	clearTideRTEnv(t)
	path := writeTempYAML(t, `
server:
  cors_origins:
    - https://app.tidert.dev
    - https://staging.example.com
modules:
  enabled:
    - llm_provider
    - filesystem
    - shell
`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Server.CORSOrigins) != 2 {
		t.Fatalf("CORSOrigins len = %d", len(cfg.Server.CORSOrigins))
	}
	if cfg.Server.CORSOrigins[0] != "https://app.tidert.dev" {
		t.Errorf("CORSOrigins[0] = %q", cfg.Server.CORSOrigins[0])
	}
	if len(cfg.Modules.Enabled) != 3 {
		t.Errorf("Modules.Enabled len = %d", len(cfg.Modules.Enabled))
	}
}

func TestConfig_BoolCoercion(t *testing.T) {
	clearTideRTEnv(t)

	t.Run("yaml_true_false", func(t *testing.T) {
		path := writeTempYAML(t, `
sessions:
  fsync: false
auth:
  enabled: true
  dev_mode: false
  jwks_url: https://auth.example.test/.well-known/jwks.json
`)
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.Sessions.Fsync {
			t.Error("Sessions.Fsync")
		}
		if !cfg.Auth.Enabled {
			t.Error("Auth.Enabled")
		}
		if cfg.Auth.DevMode {
			t.Error("Auth.DevMode")
		}
	})

	t.Run("env_true_false", func(t *testing.T) {
		t.Setenv("TIDE_SESSIONS__FSYNC", "false")
		t.Setenv("TIDE_AUTH__ENABLED", "true")
		t.Setenv("TIDE_AUTH__JWKS_URL", "https://auth.example.com/.well-known/jwks.json")
		cfg, err := config.Load("")
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.Sessions.Fsync {
			t.Error("Sessions.Fsync via env")
		}
		if !cfg.Auth.Enabled {
			t.Error("Auth.Enabled via env")
		}
	})
}

func TestConfig_NumericRanges(t *testing.T) {
	clearTideRTEnv(t)
	path := writeTempYAML(t, `
sessions:
  queue_cap_per_shard: 1048576
  max_states_in_memory: 1000000
  subscriber_max_slow_drops: 18446744073709551614
runtime:
`)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Sessions.QueueCapPerShard != 1_048_576 {
		t.Errorf("QueueCapPerShard = %d", cfg.Sessions.QueueCapPerShard)
	}
	if cfg.Sessions.MaxStatesInMemory != 1_000_000 {
		t.Errorf("MaxStatesInMemory = %d", cfg.Sessions.MaxStatesInMemory)
	}
	if cfg.Sessions.SubscriberMaxSlowDrops != 18_446_744_073_709_551_614 {
		t.Errorf("SubscriberMaxSlowDrops = %d", cfg.Sessions.SubscriberMaxSlowDrops)
	}
}

func TestConfig_MultiEnvironmentLayering(t *testing.T) {
	clearTideRTEnv(t)
	base := writeTempYAML(t, `
server:
  port: 8000
auth:
  enabled: false
  dev_mode: true
database:
  driver: sqlite
  dsn: tide.db
`)
	t.Setenv("TIDE_AUTH__ENABLED", "true")
	t.Setenv("TIDE_AUTH__DEV_MODE", "false")
	t.Setenv("TIDE_AUTH__JWKS_URL", "https://auth.example.test/.well-known/jwks.json")
	t.Setenv("TIDE_DATABASE__DRIVER", "postgres")
	t.Setenv("TIDE_DATABASE__DSN", "postgres://prod/tide?sslmode=require")

	cfg, err := config.Load(base)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Port != 8000 {
		t.Errorf("Server.Port should keep base = 8000, got %d", cfg.Server.Port)
	}
	if !cfg.Auth.Enabled || cfg.Auth.DevMode {
		t.Errorf("Auth overlay failed : Enabled=%v DevMode=%v", cfg.Auth.Enabled, cfg.Auth.DevMode)
	}
	if cfg.Database.Driver != "postgres" {
		t.Errorf("Database.Driver = %q, want postgres", cfg.Database.Driver)
	}
	if !strings.HasPrefix(cfg.Database.DSN, "postgres://") {
		t.Errorf("DSN should be postgres, got %q", cfg.Database.DSN)
	}
}

func TestConfig_EmptyYAMLFileUsesDefaults(t *testing.T) {
	clearTideRTEnv(t)
	path := writeTempYAML(t, "")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load empty file: %v", err)
	}
	if cfg.Server.Port != 8000 {
		t.Errorf("Server.Port = %d, want 8000", cfg.Server.Port)
	}
	if cfg.Workers.LLM.Count != 1 {
		t.Errorf("Workers.LLM.Count = %d, want 1", cfg.Workers.LLM.Count)
	}
}

func writeTempYAML(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func clearTideRTEnv(t *testing.T) {
	t.Helper()
	saved := map[string]string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TIDE_") {
			continue
		}
		eq := strings.IndexByte(kv, '=')
		if eq < 0 {
			continue
		}
		k := kv[:eq]
		v := kv[eq+1:]
		saved[k] = v
		os.Unsetenv(k)
	}
	t.Cleanup(func() {
		for k, v := range saved {
			os.Setenv(k, v)
		}
	})
}

func TestLoad_TheProductScopesSettingDoesNotCollideWithAConfigKey(t *testing.T) {
	clearTideRTEnv(t)
	scopes := `{"ava":{"hosts":["app.example.com"],"apps":["ava"],"tables":["shop_*"]},"workspace":{"hosts":["tidert.dev"]}}`
	t.Setenv("TIDE_PRODUCT_SCOPES", scopes)
	t.Setenv("TIDE_ADMIN_REQUIRE_MFA", "true")
	t.Setenv("TIDE_SUPPORT_TELEGRAM_TOKEN", "x")
	t.Setenv("TIDE_SUPPORT_TELEGRAM_CHAT", "1")
	t.Setenv("TIDE_LAUNCH_SINCE", "2026-10-20")
	t.Setenv("TIDE_LAUNCH_SUMMARY_HOUR", "19")
	if _, err := config.Load(""); err != nil {
		t.Fatalf("the daemon starts with its product scopes set: %v", err)
	}
	t.Setenv("TIDE_MODULES", scopes)
	if _, err := config.Load(""); err == nil {
		t.Fatal("TIDE_MODULES lands on the modules config key and stops the daemon (outage of 14/10): it must never be used for this")
	}
}

func TestConfig_LocalVsSelfHostedServerProfileDefaults(t *testing.T) {
	tests := []struct {
		name            string
		yaml            string
		wantLocal       bool
		wantConcurrency int
		wantBuffer      int
		wantMaxStates   int
		wantEvictAfter  time.Duration
		wantQueueCap    int
	}{
		{
			name:            "single_user_local_daemon",
			yaml:            "server:\n  host: 127.0.0.1\nauth:\n  enabled: false\n",
			wantLocal:       true,
			wantConcurrency: 32,
			wantBuffer:      256,
			wantMaxStates:   256,
			wantEvictAfter:  3 * time.Minute,
			wantQueueCap:    1024,
		},
		{
			name: "self_hosted_team_server_is_not_throttled",
			yaml: `
server:
  host: 0.0.0.0
  cloud: false
auth:
  enabled: true
  jwks_url: https://auth.company.example/.well-known/jwks.json
`,
			wantLocal:       false,
			wantConcurrency: 4096,
			wantBuffer:      16384,
			wantMaxStates:   100_000,
			wantEvictAfter:  30 * time.Minute,
			wantQueueCap:    16384,
		},
		{
			name: "cloud_server_keeps_server_defaults",
			yaml: `
server:
  host: 0.0.0.0
  cloud: true
auth:
  enabled: true
  jwks_url: https://auth.tidert.example/.well-known/jwks.json
`,
			wantLocal:       false,
			wantConcurrency: 4096,
			wantBuffer:      16384,
			wantMaxStates:   100_000,
			wantEvictAfter:  30 * time.Minute,
			wantQueueCap:    16384,
		},
		{
			name: "explicit_server_profile_on_loopback_without_auth",
			yaml: `
server:
  host: 127.0.0.1
  profile: server
auth:
  enabled: false
`,
			wantLocal:       false,
			wantConcurrency: 4096,
			wantBuffer:      16384,
			wantMaxStates:   100_000,
			wantEvictAfter:  30 * time.Minute,
			wantQueueCap:    16384,
		},
		{
			name: "local_daemon_preserves_explicit_server_sized_values",
			yaml: `
server:
  host: 127.0.0.1
auth:
  enabled: false
workers:
  llm:
    concurrency: 4096
    buffer_size: 16384
sessions:
  max_states_in_memory: 100000
  state_idle_evict_after: 30m
  queue_cap_per_shard: 16384
`,
			wantLocal:       true,
			wantConcurrency: 4096,
			wantBuffer:      16384,
			wantMaxStates:   100_000,
			wantEvictAfter:  30 * time.Minute,
			wantQueueCap:    16384,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clearTideRTEnv(t)
			path := writeTempYAML(t, tc.yaml)
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.IsLocal() != tc.wantLocal {
				t.Fatalf("IsLocal() = %v, want %v", cfg.IsLocal(), tc.wantLocal)
			}
			if cfg.Workers.LLM.Concurrency != tc.wantConcurrency {
				t.Errorf("Workers.LLM.Concurrency = %d, want %d", cfg.Workers.LLM.Concurrency, tc.wantConcurrency)
			}
			if cfg.Workers.LLM.BufferSize != tc.wantBuffer {
				t.Errorf("Workers.LLM.BufferSize = %d, want %d", cfg.Workers.LLM.BufferSize, tc.wantBuffer)
			}
			if cfg.Sessions.MaxStatesInMemory != tc.wantMaxStates {
				t.Errorf("Sessions.MaxStatesInMemory = %d, want %d", cfg.Sessions.MaxStatesInMemory, tc.wantMaxStates)
			}
			if cfg.Sessions.StateIdleEvictAfter != tc.wantEvictAfter {
				t.Errorf("Sessions.StateIdleEvictAfter = %v, want %v", cfg.Sessions.StateIdleEvictAfter, tc.wantEvictAfter)
			}
			if cfg.Sessions.QueueCapPerShard != tc.wantQueueCap {
				t.Errorf("Sessions.QueueCapPerShard = %d, want %d", cfg.Sessions.QueueCapPerShard, tc.wantQueueCap)
			}
		})
	}
}
