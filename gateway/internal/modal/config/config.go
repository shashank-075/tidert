// Package config builds the runtime config for gateway-modal-go.
//
// gateway-modal-go shares its env-var prefix and convention with
// gateway-go on purpose — the same operator picks both up from the
// same gateway.env file. Audio / image / video handlers are CPU-light
// but I/O-heavy and bursty (upload an MP3, wait 30s for image gen),
// so the defaults below are tuned for "many concurrent streamers"
// instead of "many short chat completions":
//
//   - DB pool capped at 5 (we only hit the DB to resolve credentials
//   - log usage; no hot-path SQL).
//   - Per-modality admission pool sized for thousands of inflight
//     sessions while keeping a hard ceiling so a runaway client can't
//     OOM the host.
//
// Anything not explicitly set here intentionally re-uses gateway-go's
// auth/issuer/JWKS config so a key minted on gateway-go works on
// gateway-modal-go with zero extra setup.
package config

import (
	"encoding/json"
	"os"
	"strconv"
)

type Config struct {
	ListenAddr           string
	LogLevel             string
	DatabaseURL          string
	DBMaxConns           int32
	JWKSURL              string
	JWTIssuer            string
	JWTAcceptIssuers     []string
	AuthIssuers          string
	AuthDisabled         bool
	MasterKey            string
	CredentialTTLSeconds int
	// Per-modality admission ceilings. A client request beyond this
	// limit gets a 503 with Retry-After instead of queueing — we want
	// failures to be observable, not silent latency spikes.
	AudioMaxInflight    int64
	ImageMaxInflight    int64
	DecisionMaxInflight int64
	VideoMaxInflight    int64
	// Soft caps for per-request upload size (multipart audio in,
	// image edit mask in). Beyond → 413 Payload Too Large.
	AudioUploadMaxBytes int64
	ImageUploadMaxBytes int64
	// Per-request timeout for the UPSTREAM call (the time we'll
	// keep an HTTP/SSE connection open while a provider is generating).
	AudioRequestTimeoutS int
	ImageRequestTimeoutS int
	VideoRequestTimeoutS int

	// Realtime WebSocket parameters. Realtime sessions are long-lived
	// (typical voice call = 5-30 minutes), bidirectional, and stream
	// PCM audio chunks 50 ms wide — completely different profile from
	// HTTP audio routes.
	RealtimeMaxInflight    int64  // max concurrent WS sessions
	RealtimeIdleTimeoutS   int    // close session if no event for this long
	RealtimeMaxSessionS    int    // hard cap on session duration
	RealtimeCloseGraceS    int    // warning sent this long before a quota or duration close
	RealtimeUpstreamBaseWS string // override (Azure-hosted, proxy) — empty = use provider default

	// Restrictions / governance — read from the SAME env vars as
	// gateway-go so an operator only tunes once. The modal binary
	// enforces the exact same limits as the chat binary; an admin who
	// caps a user's monthly spend at $20 sees that cap apply to both
	// chat completions AND TTS / image gen. No second config surface.
	UserRPS           float64
	UserBurst         int
	PreAuthIPRPS      float64
	PreAuthIPBurst    int
	TrustProxyHeaders bool
	GlobalCostCapUSD  float64
	GlobalCostPeriod  string
	// Usage recorder bus sizing — matches gateway-go's defaults so
	// audio/image traffic gets the same drain rate budget as chat.
	UsageRecorderWorkers   int
	UsageRecorderQueueSize int
}

func Load() Config {
	return Config{
		ListenAddr:           getString("TIDE_MODAL_ADDR", ":8003"),
		LogLevel:             getString("TIDE_MODAL_LOG_LEVEL", "info"),
		DatabaseURL:          getString("TIDE_GATEWAY_DATABASE_URL", ""),
		DBMaxConns:           firstConns("TIDE_MODAL_DB_MAX_CONNS", "TIDE_GATEWAY_DB_MAX_CONNS"),
		JWKSURL:              getString("TIDE_GATEWAY_AUTH_JWKS_URL", ""),
		JWTIssuer:            getString("TIDE_GATEWAY_AUTH_ISSUER", "tide"),
		JWTAcceptIssuers:     parseJSONStringList(getString("TIDE_GATEWAY_AUTH_ACCEPT_ISSUERS", "")),
		AuthIssuers:          getString("TIDE_GATEWAY_AUTH_ISSUERS", ""),
		AuthDisabled:         getString("TIDE_GATEWAY_AUTH_DISABLED", "") == "1",
		MasterKey:            getString("TIDE_GATEWAY_MASTER_KEY", ""),
		CredentialTTLSeconds: getInt("TIDE_GATEWAY_CREDENTIAL_CACHE_TTL_S", 60),
		AudioMaxInflight:     int64(getInt("TIDE_MODAL_AUDIO_MAX_INFLIGHT", 5000)),
		ImageMaxInflight:     int64(getInt("TIDE_MODAL_IMAGE_MAX_INFLIGHT", 1000)),
		DecisionMaxInflight:  int64(getInt("TIDE_MODAL_DECISION_MAX_INFLIGHT", 2000)),
		VideoMaxInflight:     int64(getInt("TIDE_MODAL_VIDEO_MAX_INFLIGHT", 200)),
		AudioUploadMaxBytes:  int64(getInt("TIDE_MODAL_AUDIO_UPLOAD_MAX_MB", 100)) * 1024 * 1024,
		ImageUploadMaxBytes:  int64(getInt("TIDE_MODAL_IMAGE_UPLOAD_MAX_MB", 25)) * 1024 * 1024,
		AudioRequestTimeoutS: getInt("TIDE_MODAL_AUDIO_TIMEOUT_S", 60),
		ImageRequestTimeoutS: getInt("TIDE_MODAL_IMAGE_TIMEOUT_S", 120),
		VideoRequestTimeoutS: getInt("TIDE_MODAL_VIDEO_TIMEOUT_S", 600),

		// Realtime defaults: 500 concurrent sessions is comfortable for
		// a single host (each session ~5-10 MB RAM for audio buffers).
		// Idle timeout 60s avoids holding sockets for clients that
		// disconnected silently. Hard cap 30 min stops accidentally
		// long sessions from racking up cost.
		RealtimeMaxInflight:    int64(getInt("TIDE_MODAL_REALTIME_MAX_INFLIGHT", 500)),
		RealtimeIdleTimeoutS:   getInt("TIDE_MODAL_REALTIME_IDLE_TIMEOUT_S", 60),
		RealtimeMaxSessionS:    getInt("TIDE_MODAL_REALTIME_MAX_SESSION_S", 1800),
		RealtimeCloseGraceS:    getInt("TIDE_MODAL_REALTIME_CLOSE_GRACE_S", 10),
		RealtimeUpstreamBaseWS: getString("TIDE_MODAL_REALTIME_BASE_WS", ""),

		// Mirror gateway-go's defaults verbatim so a knob set for chat
		// (TIDE_GATEWAY_USER_RPS=…) automatically applies here.
		UserRPS:                getFloat("TIDE_GATEWAY_USER_RPS", 5000),
		UserBurst:              getInt("TIDE_GATEWAY_USER_BURST", 10000),
		PreAuthIPRPS:           getFloat("TIDE_GATEWAY_PREAUTH_IP_RPS", 200),
		PreAuthIPBurst:         getInt("TIDE_GATEWAY_PREAUTH_IP_BURST", 400),
		TrustProxyHeaders:      getString("TIDE_GATEWAY_TRUST_PROXY_HEADERS", "") == "1",
		GlobalCostCapUSD:       getFloat("TIDE_GATEWAY_GLOBAL_COST_CAP_USD", 0),
		GlobalCostPeriod:       getString("TIDE_GATEWAY_GLOBAL_COST_PERIOD", "monthly"),
		UsageRecorderWorkers:   getInt("TIDE_MODAL_USAGE_WORKERS", 4),
		UsageRecorderQueueSize: getInt("TIDE_MODAL_USAGE_QUEUE", 16384),
	}
}

func getString(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// firstConns returns the first of these settings that holds a usable number of
// connections, 0 when none does.
func firstConns(keys ...string) int32 {
	for _, key := range keys {
		if n, err := strconv.ParseInt(os.Getenv(key), 10, 32); err == nil && n > 0 {
			return int32(n)
		}
	}
	return 0
}

func getInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func getFloat(key string, def float64) float64 {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseFloat(v, 64); err == nil {
			return n
		}
	}
	return def
}

// parseJSONStringList accepts both bare comma-separated values and
// a JSON-encoded array (the form used by Pydantic on the Python
// gateway side). Empty input → nil.
func parseJSONStringList(s string) []string {
	if s == "" {
		return nil
	}
	if s[0] == '[' {
		var out []string
		_ = json.Unmarshal([]byte(s), &out)
		return out
	}
	// Bare comma-separated.
	out := []string{}
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ',' {
			if v := trim(s[start:i]); v != "" {
				out = append(out, v)
			}
			start = i + 1
		}
	}
	if v := trim(s[start:]); v != "" {
		out = append(out, v)
	}
	return out
}

func trim(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
		s = s[:len(s)-1]
	}
	return s
}
