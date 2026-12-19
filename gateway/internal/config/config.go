package config

import (
	"encoding/json"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	AnalyticsMaxDays       int
	ListenAddr             string
	LogLevel               string
	ShutdownGracePeriod    time.Duration
	ReadHeaderTimeout      time.Duration
	ReadTimeout            time.Duration
	WriteTimeout           time.Duration
	IdleTimeout            time.Duration
	RequestIdleTimeout     time.Duration
	MaxRequestBytes        int64
	BifrostPoolSize        int
	H2MaxConcurrentStreams int
	UsageWorkers           int
	UsageQueueSize         int
	JWKSURL                string
	JWTIssuer              string
	JWTAcceptIssuers       []string
	AuthIssuers            string
	// AdminKey is a secret of the operator that signs in as an
	// administrator: the dashboard\'s first sign-in, scripts. 32+ characters.
	AdminKey     string
	AuthDisabled bool
	// APIKeysEnabled toggles the personal-API-key auth path. When false
	// (default), Authorization: Bearer is JWT-only — exactly like the
	// gateway has always behaved. When true, tokens with the
	// "sk-tide-" prefix are dispatched to the APIKeyVerifier
	// instead of the JWT verifier; everything else (JWT path) is
	// unchanged. Designed as a strict additive feature flag.
	APIKeysEnabled       bool
	DatabaseURL          string
	MasterKey            string
	CredentialTTLSeconds int
	CORSAllowOrigins     []string

	// Per-user rate limiter (post-auth). Sized for legitimate dashboard
	// polling + concurrent chats. Defaults are deliberately permissive
	// because the hard quota engine handles cross-window enforcement.
	UserRPS   float64
	UserBurst int

	// TLS: when both files are set and readable the gateway serves
	// HTTPS, otherwise it falls back to plain HTTP. Production Linux
	// deploy: certs from /etc/tide/tls/ via Let's Encrypt + a
	// systemd reload-hook on cert rotation.
	TLSCertFile string
	TLSKeyFile  string
	AppURL      string
	AppName     string
	// MetricsToken is the bearer Prometheus must send to read /metrics.
	// Without it /metrics is closed unless MetricsPublic opens it to all.
	MetricsToken  string
	MetricsPublic bool

	// PProf debug endpoints (off by default).
	PProfEnabled bool

	// Per-IP pre-auth rate limit. Kicks BEFORE JWT verification so a
	// bot flooding /v1/chat/completions can't exhaust JWKS lookups.
	// Zero disables the limiter entirely.
	PreAuthIPRPS   float64
	PreAuthIPBurst int
	// Trust X-Forwarded-For when behind a reverse proxy (Caddy / nginx
	// / Cloudflare). Off by default — turning it on without a proxy
	// lets clients spoof IPs and bypass the limit.
	TrustProxyHeaders bool

	// Global org-wide cost ceiling. When the running monthly spend
	// reaches CapUSD, every NEW request 402s with
	// `code: "global_cap_reached"` until the period rolls. Period is
	// either "daily" or "monthly". Zero cap = unlimited (default).
	GlobalCostCapUSD float64
	GlobalCostPeriod string

	PriceCatalogs      string
	PriceCheckInterval time.Duration
	PriceDriftPercent  float64

	// ModalProxyURL is the base URL of gateway-modal-go (the sibling
	// binary serving audio/image/video/realtime). When non-empty,
	// gateway-go transparently forwards /v1/audio/{speech,
	// translations}, /v1/images/*, /v1/videos/*, /v1/realtime to it
	// so SDK clients only know about ONE base URL. Empty = those
	// paths return 404 (use case: gateway-go-only deployment).
	ModalProxyURL string

	// Stripe billing. When StripeSecretKey is empty the billing
	// endpoints (/v1/billing/*) and the webhook (/webhooks/stripe) are
	// still registered but answer 503 (billing_disabled) — the gateway
	// runs perfectly fine without Stripe configured. StripeWebhookSecret
	// is the signing secret of the configured webhook endpoint; it MUST
	// be set for the webhook to accept events (signature verification).
	StripeSecretKey      string
	Products             string
	GatewayServiceSecret string
	StripeWebhookSecret  string
	// StripeReconcileInterval is how often the billing reconciler polls Stripe
	// to repair any plan/mirror desync left by a missed webhook. 0 disables it
	// (webhooks alone). Default 15 min.
	StripeReconcileInterval time.Duration

	Traces   TracesConfig
	Alerts   AlertsConfig
	Datasets DatasetsConfig
}

// AlertsConfig controls how often the gateway checks the alert rules set in
// the dashboard (0 stops checking), the dashboard address its messages link
// to, and the Telegram API address.
type AlertsConfig struct {
	Interval     time.Duration
	DashboardURL string
	TelegramAPI  string
}

// TracesConfig turns on the trace store: spans the runtime sends to
// /v1/traces and the gateway's own model calls, kept for RetentionDays
// and shown in the dashboard. Off unless Enabled.
// DatasetsConfig sets how datasets of frozen conversations are kept.
type DatasetsConfig struct {
	MaxEventsBytes int
}

type TracesConfig struct {
	Enabled          bool
	RetentionDays    int
	QueueSize        int
	Workers          int
	BatchSize        int
	MaxBodyBytes     int64
	MaxAttributes    int
	MaxValueBytes    int
	MaxEvents        int
	MaxSpansPerTrace int
	Content          bool
	ContentQueue     int
	ContentMaxBytes  int
	// FailureVerifyDays is how many days a resolved failure cause must not fail again to read as verified.
	FailureVerifyDays int
}

func Load() Config {
	return Config{
		ListenAddr:          getString("TIDE_GATEWAY_ADDR", ":8002"),
		LogLevel:            getString("TIDE_GATEWAY_LOG_LEVEL", "info"),
		ShutdownGracePeriod: getDuration("TIDE_GATEWAY_SHUTDOWN_GRACE_S", 15),
		ReadHeaderTimeout:   getDuration("TIDE_GATEWAY_READ_HEADER_S", 10),
		ReadTimeout:         getDuration("TIDE_GATEWAY_READ_S", 60),
		WriteTimeout:        getDuration("TIDE_GATEWAY_WRITE_S", 600),
		IdleTimeout:         getDuration("TIDE_GATEWAY_IDLE_S", 300),
		RequestIdleTimeout:  getDuration("TIDE_GATEWAY_REQUEST_IDLE_S", 120),
		// 20 MB: a single vision turn carries a base64 screenshot (Craft desktop
		// preview, ~1.3x inflation) on top of the full conversation, which blew
		// past the old 4 MB cap → "failed to read body: request body too large".
		MaxRequestBytes: getInt64("TIDE_GATEWAY_MAX_REQUEST_BYTES", 20*1024*1024),
		// Pre-allocated sync.Pool for hot Bifrost objects. NOT a concurrency
		// cap (Bifrost grows the pool on demand) — sizing it large just
		// reduces GC pressure under sustained load. 5000 covers a comfortable
		// 5K req/s working set on a single instance.
		BifrostPoolSize:        getInt("TIDE_GATEWAY_BIFROST_POOL_SIZE", 5000),
		H2MaxConcurrentStreams: getInt("TIDE_GATEWAY_H2_MAX_CONCURRENT_STREAMS", 4096),
		UsageWorkers:           getInt("TIDE_GATEWAY_USAGE_WORKERS", max(8, runtime.NumCPU())),
		UsageQueueSize:         getInt("TIDE_GATEWAY_USAGE_QUEUE_SIZE", 65536),
		UserRPS:                getFloat("TIDE_GATEWAY_USER_RPS", 5000),
		UserBurst:              getInt("TIDE_GATEWAY_USER_BURST", 10000),
		JWKSURL:                getString("TIDE_GATEWAY_AUTH_JWKS_URL", ""),
		JWTIssuer:              getString("TIDE_GATEWAY_AUTH_ISSUER", "tide"),
		JWTAcceptIssuers:       parseJSONStringList(getString("TIDE_GATEWAY_AUTH_ACCEPT_ISSUERS", "")),
		AuthIssuers:            getString("TIDE_GATEWAY_AUTH_ISSUERS", ""),
		AdminKey:               getString("TIDE_GATEWAY_ADMIN_KEY", ""),
		AuthDisabled:           getString("TIDE_GATEWAY_AUTH_DISABLED", "") == "1",
		// Off by default — additive feature flag, opt-in. Set to "1" to
		// turn on personal API keys (sk-tide-* tokens).
		APIKeysEnabled:       getString("TIDE_GATEWAY_API_KEYS_ENABLED", "") == "1",
		DatabaseURL:          getString("TIDE_GATEWAY_DATABASE_URL", ""),
		MasterKey:            getString("TIDE_GATEWAY_MASTER_KEY", ""),
		CredentialTTLSeconds: getInt("TIDE_GATEWAY_CREDENTIAL_CACHE_TTL_S", 60),
		CORSAllowOrigins: parseJSONStringList(getString(
			"TIDE_GATEWAY_CORS_ALLOW_ORIGINS",
			"http://localhost:5173,http://localhost:3000,http://localhost:8080,"+
				"http://localhost:8081,http://localhost:8082,"+
				"http://127.0.0.1:5173,http://127.0.0.1:8080,"+
				"http://127.0.0.1:8081,http://127.0.0.1:8082",
		)),
		AppURL:        getString("TIDE_GATEWAY_APP_URL", ""),
		MetricsToken:  getString("TIDE_GATEWAY_METRICS_TOKEN", ""),
		MetricsPublic: getString("TIDE_GATEWAY_METRICS_PUBLIC", "") == "1",
		AppName:       getString("TIDE_GATEWAY_APP_NAME", ""),

		TLSCertFile: getString("TIDE_GATEWAY_TLS_CERT_FILE", ""),
		TLSKeyFile:  getString("TIDE_GATEWAY_TLS_KEY_FILE", ""),

		// PProf endpoints exposed under /debug/pprof/* for capturing CPU
		// profiles to feed into Profile-Guided Optimization. Off by
		// default — never leave on in prod (information disclosure +
		// DoS surface).
		PProfEnabled: getString("TIDE_GATEWAY_PPROF", "") == "1",

		PreAuthIPRPS:      getFloat("TIDE_GATEWAY_PREAUTH_IP_RPS", 200),
		PreAuthIPBurst:    getInt("TIDE_GATEWAY_PREAUTH_IP_BURST", 400),
		TrustProxyHeaders: getString("TIDE_GATEWAY_TRUST_PROXY_HEADERS", "") == "1",

		GlobalCostCapUSD: getFloat("TIDE_GATEWAY_GLOBAL_COST_CAP_USD", 0),
		GlobalCostPeriod: getString("TIDE_GATEWAY_GLOBAL_COST_PERIOD", "monthly"),

		PriceCatalogs:      getString("TIDE_GATEWAY_PRICE_CATALOGS", ""),
		PriceCheckInterval: getDuration("TIDE_GATEWAY_PRICE_CHECK_S", 6*3600),
		PriceDriftPercent:  getFloat("TIDE_GATEWAY_PRICE_DRIFT_PERCENT", 5),

		// Default targets the local modal binary on :8003. Disable the
		// proxy by setting the env var to the empty string.
		ModalProxyURL: getString("TIDE_GATEWAY_MODAL_PROXY_URL", "http://127.0.0.1:8003"),

		StripeSecretKey:         getString("TIDE_GATEWAY_STRIPE_SECRET_KEY", ""),
		StripeWebhookSecret:     getString("TIDE_GATEWAY_STRIPE_WEBHOOK_SECRET", ""),
		StripeReconcileInterval: getDuration("TIDE_GATEWAY_STRIPE_RECONCILE_S", 900),
		Products:                getString("TIDE_GATEWAY_PRODUCTS", ""),
		GatewayServiceSecret:    getString("TIDE_GATEWAY_SERVICE_SECRET", ""),
		AnalyticsMaxDays:        getInt("TIDE_GATEWAY_ANALYTICS_MAX_DAYS", 0),
		Traces: TracesConfig{
			Enabled:           strings.EqualFold(getString("TIDE_GATEWAY_TRACES", ""), "true"),
			RetentionDays:     getInt("TIDE_GATEWAY_TRACES_RETENTION_DAYS", 7),
			QueueSize:         getInt("TIDE_GATEWAY_TRACES_QUEUE", 4096),
			Workers:           getInt("TIDE_GATEWAY_TRACES_WORKERS", 2),
			BatchSize:         getInt("TIDE_GATEWAY_TRACES_BATCH", 500),
			MaxBodyBytes:      getInt64("TIDE_GATEWAY_TRACES_MAX_BODY_BYTES", 8*1024*1024),
			MaxAttributes:     getInt("TIDE_GATEWAY_TRACES_MAX_ATTRIBUTES", 128),
			MaxValueBytes:     getInt("TIDE_GATEWAY_TRACES_MAX_VALUE_BYTES", 4096),
			MaxEvents:         getInt("TIDE_GATEWAY_TRACES_MAX_EVENTS", 128),
			MaxSpansPerTrace:  getInt("TIDE_GATEWAY_TRACES_MAX_SPANS_PER_TRACE", 10000),
			Content:           strings.EqualFold(getString("TIDE_GATEWAY_TRACES_CONTENT", ""), "true"),
			ContentQueue:      getInt("TIDE_GATEWAY_TRACES_CONTENT_QUEUE", 1024),
			ContentMaxBytes:   getInt("TIDE_GATEWAY_TRACES_CONTENT_MAX_BYTES", 262144),
			FailureVerifyDays: getInt("TIDE_GATEWAY_FAILURE_VERIFY_DAYS", 3),
		},
		Datasets: DatasetsConfig{MaxEventsBytes: getInt("TIDE_GATEWAY_DATASETS_MAX_EVENTS_BYTES", 0)},
		Alerts: AlertsConfig{
			Interval:     getDuration("TIDE_GATEWAY_ALERTS_INTERVAL_S", 60),
			DashboardURL: getString("TIDE_GATEWAY_DASHBOARD_URL", ""),
			TelegramAPI:  getString("TIDE_GATEWAY_ALERTS_TELEGRAM_API", "https://api.telegram.org"),
		},
	}
}

func getFloat(key string, fallback float64) float64 {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseFloat(v, 64); err == nil {
			return n
		}
	}
	return fallback
}

// parseJSONStringList accepts three formats so deployment env files
// stay flexible across shells / config managers:
//
//	["a","b","c"]        — valid JSON array (systemd, Python parsers)
//	[a,b,c]              — bracketed CSV (bash `source` strips the
//	                       inner quotes, leaving brackets behind)
//	a,b,c                — plain CSV
//
// Falling back from JSON → bracketed-CSV → CSV makes the gateway
// tolerant of a real-world env loader bug we hit on dev (bash
// strips `"` around JSON arrays, breaking the issuer match silently
// and returning 401 on every admin call).
func parseJSONStringList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "[") {
		var out []string
		if err := json.Unmarshal([]byte(raw), &out); err == nil {
			return out
		}
		// JSON failed (almost always because the inner quotes got
		// stripped by the shell). Strip the outer brackets and treat
		// the rest as CSV.
		if strings.HasSuffix(raw, "]") {
			raw = strings.TrimPrefix(raw, "[")
			raw = strings.TrimSuffix(raw, "]")
		}
	}
	parts := strings.Split(raw, ",")
	cleaned := make([]string, 0, len(parts))
	for _, p := range parts {
		s := strings.TrimSpace(p)
		s = strings.Trim(s, `"'`) // strip stray quotes from any source
		if s != "" {
			cleaned = append(cleaned, s)
		}
	}
	return cleaned
}

func getString(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func getInt64(key string, fallback int64) int64 {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	return fallback
}

func getDuration(key string, fallbackSec int) time.Duration {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return time.Duration(n) * time.Second
		}
	}
	return time.Duration(fallbackSec) * time.Second
}

func (c Config) ServiceSecret() string {
	return strings.TrimSpace(c.GatewayServiceSecret)
}

// ListensLocally reports whether the address is reachable from this machine
// only. An empty address means the caller serves the handler itself.
func ListensLocally(addr string) bool {
	if addr == "" {
		return true
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
