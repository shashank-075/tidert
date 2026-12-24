package config

import (
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env"
	"github.com/knadh/koanf/v2"
)

type Config struct {
	Server     Server          `koanf:"server"`
	SocketIO   SocketIO        `koanf:"socketio"`
	Database   Database        `koanf:"database"`
	Sessions   Sessions        `koanf:"sessions"`
	Apps       Apps            `koanf:"apps"`
	Auth       Auth            `koanf:"auth"`
	Quotas     Quotas          `koanf:"quotas"`
	Modules    Modules         `koanf:"modules"`
	Runtime    Runtime         `koanf:"runtime"`
	Workers    Workers         `koanf:"workers"`
	Logging    Logging         `koanf:"logging"`
	Background Background      `koanf:"background"`
	Voice      Voice           `koanf:"voice"`
	OAuth      OAuth           `koanf:"oauth"`
	Limits     Limits          `koanf:"limits"`
	PublicAPI  PublicAPI       `koanf:"public_api"`
	Features   map[string]bool `koanf:"features"`
	Replay     Replay          `koanf:"replay"`
	Knowledge  Knowledge       `koanf:"knowledge"`
	ToolSearch ToolSearch      `koanf:"tool_search"`
	Guard      Guard           `koanf:"guard"`
	MCP        MCP             `koanf:"mcp"`
}

type MCP struct {
	IdleTimeout          time.Duration `koanf:"idle_timeout"`
	MaxLocalProcesses    int           `koanf:"max_local_processes"`
	MaxRemoteConnections int           `koanf:"max_remote_connections"`
}

// Replay lets a conversation be run again against recorded tool results, to
// compare a new runtime or model with the original. On by default: while no
// replay runs, a tool call pays one atomic read for it.
type Replay struct {
	Enabled bool `koanf:"enabled"`
	// MaxBytes caps the recording a replay may upload. 0 = no cap.
	MaxBytes int64 `koanf:"max_bytes"`
	// Live lets a replay run its tools for real (?mode=live). Off by default:
	// turn it on only where the tools reach test systems, such as staging.
	Live bool `koanf:"live"`
}

// PublicAPI gates TideRT-as-a-backend (published projects, end users, pk_/sk_
// keys). Off by default: with it off, none of its routes or auth paths exist.
type PublicAPI struct {
	Enabled bool `koanf:"enabled"`
}

// Limits are the daemon-wide saturation guards. Every value is 0 = DISABLED by
// default, so the bundled desktop daemon and self-host are never throttled; the
// shared cloud host opts in via yaml/env. The checks are engineered to add zero
// I/O on the request hot path (atomic reads only) — see internal/transport/server/httplimit
// and internal/application/diskguard. Tranche 2 will let a user's plan override
// these per-plan through JWT claims; these stay the fallback/default.
type Limits struct {
	// HTTPPerIPRPS / HTTPPerIPBurst: per-source-IP request rate on the daemon's
	// HTTP surface (coarse flood net; a NAT shares one bucket). 0 = disabled.
	// A blocked request gets a structured 429 without ever touching disk/DB.
	HTTPPerIPRPS   float64 `koanf:"http_per_ip_rps"`
	HTTPPerIPBurst int     `koanf:"http_per_ip_burst"`
	// PerUserRPS / PerUserBurst: request rate per AUTHENTICATED account (keyed
	// by JWT user id), the fair-use baseline everyone gets today and that a plan
	// will override per-tier tomorrow. Anonymous traffic is covered by the
	// per-IP net instead. 0 = disabled. Same lock-free token bucket: one bucket
	// op, no I/O on the hot path.
	PerUserRPS   float64 `koanf:"per_user_rps"`
	PerUserBurst int     `koanf:"per_user_burst"`
	// EmbedSessionRPS / EmbedSessionBurst: anti-abuse rate on NEW session creation
	// keyed by (app id + client IP) - the flood net for an embedded agent, so one
	// visitor/bot can't spin up sessions without bound on someone's public embed.
	// Admission only (before any LLM call), so it protects gateway-mode AND BYOK
	// alike and never touches token accounting. Same lock-free bucket, one op, no
	// I/O. 0 = disabled (the default): the daemon behaves exactly as before until
	// an operator sets it. Fail-open by construction (a nil limiter allows).
	EmbedSessionRPS   float64 `koanf:"embed_session_rps"`
	EmbedSessionBurst int     `koanf:"embed_session_burst"`
	// MaxDownloadMB caps a single http.download write to the workdir.
	// 0 = keep the module's built-in ceiling.
	MaxDownloadMB int64 `koanf:"max_download_mb"`
	// MinFreeDiskMB refuses new heavy writes (downloads) when free disk on the
	// data volume drops below this. Read from a background-refreshed atomic, so
	// the check costs one atomic load on the hot path. 0 = disabled.
	MinFreeDiskMB int64 `koanf:"min_free_disk_mb"`
}

type OAuth struct {
	PieceRedirectURL string `koanf:"piece_redirect_url"`
}

const DefaultBackgroundOpsURL = "http://127.0.0.1:8090"

type Background struct {
	OpsURL     string `koanf:"ops_url"`
	OpsToken   string `koanf:"ops_token"`
	Manage     bool   `koanf:"manage"`
	Binary     string `koanf:"binary"`
	ServiceJWT string `koanf:"service_jwt"`
	AuthURL    string `koanf:"auth_url"`
	// PublicURL is the externally reachable base for inbound webhooks
	// (e.g. https://hooks.example.com). Falls back to OpsURL when empty.
	PublicURL string `koanf:"public_url"`

	PauseAfterFailures int           `koanf:"pause_after_failures"`
	TestTriggerTTL     time.Duration `koanf:"test_trigger_ttl"`
}

type Voice struct {
	STTModel string  `koanf:"stt_model"`
	LiveKit  LiveKit `koanf:"livekit"`
}

type LiveKit struct {
	URL          string `koanf:"url"`
	APIKey       string `koanf:"api_key"`
	APISecret    string `koanf:"api_secret"`
	Rate         int    `koanf:"rate"`
	Bitrate      int    `koanf:"bitrate"`
	MaxMinutes   int    `koanf:"max_minutes"`
	JoinSeconds  int    `koanf:"join_seconds"`
	Participants int    `koanf:"participants"`
}

type Apps struct {
	Root          string         `koanf:"root"`
	Channel       string         `koanf:"channel"`
	AdminOnly     []string       `koanf:"admin_only"`
	Install       []string       `koanf:"install"`
	Catalog       []string       `koanf:"catalog"`
	Env           AppsEnv        `koanf:"env"`
	RetiredModels []RetiredModel `koanf:"retired_models"`
}

type AppsEnv struct {
	All   bool     `koanf:"all"`
	Allow []string `koanf:"allow"`
}

type RetiredModel struct {
	From string `koanf:"from"`
	To   string `koanf:"to"`
}

type Workers struct {
	LLM        WorkerLLM        `koanf:"llm"`
	Embeddings WorkerEmbeddings `koanf:"embeddings"`
	OCR        OCR              `koanf:"ocr"`
	Pools      []WorkerPool     `koanf:"pools"`
}

type OCR struct {
	Backend   string            `koanf:"backend"`
	Model     string            `koanf:"model"`
	Endpoint  string            `koanf:"endpoint"`
	APIKey    string            `koanf:"api_key"`
	Languages []string          `koanf:"languages"`
	MaxPages  int               `koanf:"max_pages"`
	Timeout   time.Duration     `koanf:"timeout"`
	Headers   map[string]string `koanf:"headers"`
}

type WorkerEmbeddings struct {
	// Count is how many embeddings workers run. Zero starts one unless Disabled: tool search ranks by meaning with it.
	Count int `koanf:"count"`
	// Disabled keeps the embeddings worker off: tool search then ranks by keywords, and knowledge bases cannot embed.
	Disabled bool `koanf:"disabled"`
	// ToolSearchModel names the model tool search embeds with (a models catalogue id); empty uses the default.
	ToolSearchModel string `koanf:"tool_search_model"`
	BinaryPath      string `koanf:"binary_path"`
	Backend         string `koanf:"backend"`
	// ModelsDir holds every model, each in a folder named after it (default ~/.tide/models).
	ModelsDir string `koanf:"models_dir"`
	// ModelDir is the folder of the default document model; its parent holds the others. ModelsDir wins.
	ModelDir      string        `koanf:"model_dir"`
	Quantized     bool          `koanf:"quantized"`
	Device        string        `koanf:"device"`
	StartTimeout  time.Duration `koanf:"start_timeout"`
	StopTimeout   time.Duration `koanf:"stop_timeout"`
	BackoffMin    time.Duration `koanf:"backoff_min"`
	BackoffMax    time.Duration `koanf:"backoff_max"`
	MaxFailures   int           `koanf:"max_failures"`
	HealthEvery   time.Duration `koanf:"health_every"`
	ClientTimeout time.Duration `koanf:"client_timeout"`
}

type WorkerPool struct {
	ID            string            `koanf:"id"`
	Modules       []string          `koanf:"modules"`
	Count         int               `koanf:"count"`
	BinaryPath    string            `koanf:"binary_path"`
	Env           map[string]string `koanf:"env"`
	StartTimeout  time.Duration     `koanf:"start_timeout"`
	StopTimeout   time.Duration     `koanf:"stop_timeout"`
	BackoffMin    time.Duration     `koanf:"backoff_min"`
	BackoffMax    time.Duration     `koanf:"backoff_max"`
	MaxFailures   int               `koanf:"max_failures"`
	InvokeTimeout time.Duration     `koanf:"invoke_timeout"`
	Transport     string            `koanf:"transport"`
}

type WorkerLLM struct {
	Separate               bool           `koanf:"separate"`
	Count                  int            `koanf:"count"`
	BinaryPath             string         `koanf:"binary_path"`
	GatewayURL             string         `koanf:"gateway_url"`
	AppNamespace           string         `koanf:"app_namespace"`
	Experiment             string         `koanf:"experiment"`
	ExperimentVariant      string         `koanf:"experiment_variant"`
	DecisionModel          string         `koanf:"decision_model"`
	DecisionTimeout        time.Duration  `koanf:"decision_timeout"`
	Concurrency            int            `koanf:"concurrency"`
	BufferSize             int            `koanf:"buffer_size"`
	StartTimeout           time.Duration  `koanf:"start_timeout"`
	StopTimeout            time.Duration  `koanf:"stop_timeout"`
	BackoffMin             time.Duration  `koanf:"backoff_min"`
	BackoffMax             time.Duration  `koanf:"backoff_max"`
	MaxFailures            int            `koanf:"max_failures"`
	HealthEvery            time.Duration  `koanf:"health_every"`
	ClientRetries          int            `koanf:"client_retries"`
	ClientTimeout          time.Duration  `koanf:"client_timeout"`
	PerProviderConcurrency map[string]int `koanf:"per_provider_concurrency"`
	PerProviderBufferSize  map[string]int `koanf:"per_provider_buffer"`
}

type Auth struct {
	Enabled             bool          `koanf:"enabled"`
	ServiceURL          string        `koanf:"service_url"`
	Issuer              string        `koanf:"issuer"`
	Audience            string        `koanf:"audience"`
	JWKSURL             string        `koanf:"jwks_url"`
	UserIDClaim         string        `koanf:"user_id_claim"`
	JWKSRefreshInterval time.Duration `koanf:"jwks_refresh_interval"`
	JWKSFailureBackoff  time.Duration `koanf:"jwks_failure_backoff"`
	JWTLeeway           time.Duration `koanf:"jwt_leeway"`
	DevMode             bool          `koanf:"dev_mode"`
	// Issuers are identity providers trusted besides the daemon's own
	// (auth.issuer): typically a host application's, whose users then act on
	// the daemon under their own namespace.
	Issuers []TrustedIssuer `koanf:"issuers"`
	// TokenExchange lets a host application's backend trade its user's token
	// for a short-lived token of the daemon (RFC 8693).
	TokenExchange TokenExchange `koanf:"token_exchange"`
	GatewayTokens GatewayTokens `koanf:"gateway_tokens"`
}

type GatewayTokens struct {
	Enabled  bool          `koanf:"enabled"`
	Issuer   string        `koanf:"issuer"`
	Audience string        `koanf:"audience"`
	TokenTTL time.Duration `koanf:"token_ttl"`
	KeyFile  string        `koanf:"key_file"`
}

// TokenExchange configures POST /oauth/token.
type TokenExchange struct {
	Enabled bool `koanf:"enabled"`
	// Issuer is the iss of the tokens the daemon signs: its public URL.
	// server.public_base_url when empty.
	Issuer string `koanf:"issuer"`
	// Audience is the aud of those tokens.
	Audience string `koanf:"audience"`
	// TokenTTL is how long they live, one hour at most.
	TokenTTL time.Duration `koanf:"token_ttl"`
	// KeyFile holds the signing key, created on first start.
	KeyFile string `koanf:"key_file"`
	// Clients are the backends allowed to exchange tokens.
	Clients []ExchangeClient `koanf:"clients"`
}

// ExchangeClient is the backend of a host application.
type ExchangeClient struct {
	ID string `koanf:"id"`
	// SecretSHA256 is the hex SHA-256 of the client's secret, which must be
	// random: openssl rand -hex 32.
	SecretSHA256 string `koanf:"secret_sha256"`
	// Issuers lists the auth.issuers ids whose tokens the client may exchange.
	Issuers []string `koanf:"issuers"`
}

const maxExchangeTTL = time.Hour

var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (a Auth) validateGatewayTokens() error {
	g := a.GatewayTokens
	if !g.Enabled {
		return nil
	}
	const where = "config: auth.gateway_tokens"
	switch {
	case g.Issuer == "":
		return fmt.Errorf("%s.issuer (or server.public_base_url) is required", where)
	case g.Issuer == a.Issuer:
		return fmt.Errorf("%s.issuer must differ from auth.issuer, whose keys are not the daemon's", where)
	case g.Audience == "":
		return fmt.Errorf("%s.audience is required", where)
	case g.Audience == a.TokenExchange.Audience && g.Issuer == a.TokenExchange.Issuer:
		return fmt.Errorf("%s.audience must differ from auth.token_exchange.audience, or the gateway would accept the daemon's own tokens", where)
	case g.KeyFile == "":
		return fmt.Errorf("%s.key_file is required", where)
	case g.TokenTTL <= 0 || g.TokenTTL > maxExchangeTTL:
		return fmt.Errorf("%s.token_ttl must be between 0 and %s, got %s", where, maxExchangeTTL, g.TokenTTL)
	}
	for _, is := range a.Issuers {
		if is.Issuer == g.Issuer {
			return fmt.Errorf("%s.issuer is already auth.issuers %s", where, is.ID)
		}
	}
	return nil
}

func (a Auth) validateTokenExchange() error {
	x := a.TokenExchange
	if !x.Enabled {
		return nil
	}
	const where = "config: auth.token_exchange"
	switch {
	case !a.Enabled:
		return fmt.Errorf("%s needs auth.enabled", where)
	case x.Issuer == "":
		return fmt.Errorf("%s.issuer (or server.public_base_url) is required", where)
	case x.Issuer == a.Issuer:
		return fmt.Errorf("%s.issuer must differ from auth.issuer, whose keys are not the daemon's", where)
	case x.Audience == "":
		return fmt.Errorf("%s.audience is required", where)
	case x.KeyFile == "":
		return fmt.Errorf("%s.key_file is required", where)
	case x.TokenTTL <= 0 || x.TokenTTL > maxExchangeTTL:
		return fmt.Errorf("%s.token_ttl must be between 0 and %s, got %s", where, maxExchangeTTL, x.TokenTTL)
	case len(x.Clients) == 0:
		return fmt.Errorf("%s.clients is empty: nobody could exchange a token", where)
	}
	exchangeable := map[string]bool{}
	for _, is := range a.Issuers {
		if is.Issuer == x.Issuer {
			return fmt.Errorf("%s.issuer is already auth.issuers %s", where, is.ID)
		}
		exchangeable[is.ID] = slices.Contains(is.AllowedFor, IssuerUseTokenExchange)
	}
	ids := map[string]bool{}
	for i, c := range x.Clients {
		switch {
		case c.ID == "" || ids[c.ID]:
			return fmt.Errorf("%s.clients[%d].id %q is empty or used twice", where, i, c.ID)
		case !sha256Pattern.MatchString(c.SecretSHA256):
			return fmt.Errorf("%s.clients[%d] (%s).secret_sha256 must be 64 lowercase hex digits", where, i, c.ID)
		case len(c.Issuers) == 0:
			return fmt.Errorf("%s.clients[%d] (%s).issuers is empty", where, i, c.ID)
		}
		for _, id := range c.Issuers {
			if !exchangeable[id] {
				return fmt.Errorf("%s.clients[%d] (%s): auth.issuers has no %q allowed for token_exchange", where, i, c.ID, id)
			}
		}
		ids[c.ID] = true
	}
	return nil
}

// TrustedIssuer is an identity provider whose tokens the daemon accepts.
type TrustedIssuer struct {
	// ID names the issuer in logs and errors.
	ID string `koanf:"id"`
	// Issuer must equal the tokens' iss claim.
	Issuer string `koanf:"issuer"`
	// JWKSURL serves the issuer's signing keys (RS256 or ES256), over HTTPS.
	JWKSURL string `koanf:"jwks_url"`
	// Audience, when set, must be in the tokens' aud claim.
	Audience string `koanf:"audience"`
	// UserIDClaim holds the user id; "sub" when empty.
	UserIDClaim string `koanf:"user_id_claim"`
	// SubjectPrefix namespaces the issuer's users ("myapp:" + sub), so they
	// can never be taken for the daemon's own users or another issuer's.
	SubjectPrefix string `koanf:"subject_prefix"`
	// TenantClaim is the dotted path of the claim holding the user's
	// organization (e.g. app_metadata.org_id). When set, a token without it is
	// refused. The tenant is namespaced like the user.
	TenantClaim string `koanf:"tenant_claim"`
	// TrustClaims lets the issuer's TideRT claims count on the daemon:
	// roles and permissions (an admin acts on the host), plan, scopes,
	// delegation (act, agents, apps). Off: only the standard identity claims
	// (iss, sub, aud, exp, iat, nbf, jti, azp, email, name) are kept.
	TrustClaims bool `koanf:"trust_claims"`
	// AllowedFor lists what the issuer's tokens are accepted for: "session"
	// (calling the API directly) and "token_exchange". Empty means session.
	AllowedFor []string `koanf:"allowed_for"`
	// Apps are the apps the issuer's users may use; they see no other.
	Apps []string `koanf:"apps"`
}

// Uses of a trusted issuer's tokens.
const (
	IssuerUseSession       = "session"
	IssuerUseTokenExchange = "token_exchange"
)

var subjectPrefixPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}:$`)

func (a Auth) validateIssuers() error {
	prefixes := map[string]string{}
	ids := map[string]bool{}
	for i, is := range a.Issuers {
		where := fmt.Sprintf("auth.issuers[%d]", i)
		switch {
		case strings.TrimSpace(is.ID) == "":
			return fmt.Errorf("config: %s.id is required", where)
		case ids[is.ID]:
			return fmt.Errorf("config: %s.id %q is used twice", where, is.ID)
		case is.Issuer == "":
			return fmt.Errorf("config: %s (%s).issuer is required", where, is.ID)
		case is.Issuer == a.Issuer:
			return fmt.Errorf("config: %s (%s).issuer is already auth.issuer", where, is.ID)
		case !jwksURLAllowed(is.JWKSURL):
			return fmt.Errorf("config: %s (%s).jwks_url must be an https URL (http only on this machine: localhost, 127.0.0.1, ::1)", where, is.ID)
		case !subjectPrefixPattern.MatchString(is.SubjectPrefix):
			return fmt.Errorf("config: %s (%s).subject_prefix must be a lowercase name ending with \":\" (e.g. \"myapp:\"), got %q", where, is.ID, is.SubjectPrefix)
		}
		if len(is.Apps) == 0 {
			return fmt.Errorf("config: %s (%s).apps is empty: its users could use nothing", where, is.ID)
		}
		if other, taken := prefixes[is.SubjectPrefix]; taken {
			return fmt.Errorf("config: auth.issuers %s and %s share subject_prefix %q", other, is.ID, is.SubjectPrefix)
		}
		for _, use := range is.AllowedFor {
			if use != IssuerUseSession && use != IssuerUseTokenExchange {
				return fmt.Errorf("config: %s (%s).allowed_for: unknown use %q (session, token_exchange)", where, is.ID, use)
			}
		}
		ids[is.ID] = true
		prefixes[is.SubjectPrefix] = is.ID
	}
	return nil
}

type Sessions struct {
	Root                   string        `koanf:"root"`
	NumShards              int           `koanf:"num_shards"`
	QueueCapPerShard       int           `koanf:"queue_cap_per_shard"`
	BatchMax               int           `koanf:"batch_max"`
	FlushInterval          time.Duration `koanf:"flush_interval"`
	FDCachePerShard        int           `koanf:"fd_cache_per_shard"`
	SyncParallel           int           `koanf:"sync_parallel"`
	PerSidQuotaPct         int           `koanf:"per_sid_quota_pct"`
	Fsync                  bool          `koanf:"fsync"`
	MaxStatesInMemory      int           `koanf:"max_states_in_memory"`
	StateIdleEvictAfter    time.Duration `koanf:"state_idle_evict_after"`
	EvictionInterval       time.Duration `koanf:"eviction_interval"`
	SubscriberQueueSize    int           `koanf:"subscriber_queue_size"`
	SubscriberMaxSlowDrops uint64        `koanf:"subscriber_max_slow_drops"`
	InstanceID             string        `koanf:"instance_id"`
	Capabilities           []string      `koanf:"capabilities"`
}

const (
	ProfileLocal  = "local"
	ProfileServer = "server"
)

type Server struct {
	Host          string `koanf:"host"`
	Port          int    `koanf:"port"`
	Profile       string `koanf:"profile"`
	PublicBaseURL string `koanf:"public_base_url"`
	// WebBaseURL is the browser-facing front origin, when it differs from
	// PublicBaseURL, the API origin.
	// Used to build clickable links to agent pages. Empty → links are
	// left relative (the web client resolves them against its own origin).
	WebBaseURL string `koanf:"web_base_url"`
	// Cloud marks a multi-tenant production host. When true, the runtime
	// injects hard workspace-bound agent rules into every system prompt.
	Cloud              bool          `koanf:"cloud"`
	SandboxNetworkApps []string      `koanf:"sandbox_network_apps"`
	WorkdirQuota       string        `koanf:"workdir_quota"`
	ReadTimeout        time.Duration `koanf:"read_timeout"`
	WriteTimeout       time.Duration `koanf:"write_timeout"`
	HandlerTimeout     time.Duration `koanf:"handler_timeout"`
	ShutdownTimeout    time.Duration `koanf:"shutdown_timeout"`
	TurnDrainTimeout   time.Duration `koanf:"turn_drain_timeout"`
	CORSOrigins        []string      `koanf:"cors_origins"`
}

type SocketIO struct {
	PingInterval      time.Duration `koanf:"ping_interval"`
	PingTimeout       time.Duration `koanf:"ping_timeout"`
	MaxHTTPBufferSize int64         `koanf:"max_http_buffer_size"`
	ConnectTimeout    time.Duration `koanf:"connect_timeout"`
	RedisURL          string        `koanf:"redis_url"`
}

type Database struct {
	Driver          string        `koanf:"driver"`
	DSN             string        `koanf:"dsn"`
	MaxOpenConns    int           `koanf:"max_open_conns"`
	MaxIdleConns    int           `koanf:"max_idle_conns"`
	ConnMaxLifetime time.Duration `koanf:"conn_max_lifetime"`
	LogLevel        string        `koanf:"log_level"`
}

type Modules struct {
	Enabled  []string `koanf:"enabled"`
	Disabled []string `koanf:"disabled"`
}

type Runtime struct {
	MaxTurns                  int           `koanf:"max_turns"`
	MaxConsecutiveFailures    int           `koanf:"max_consecutive_failures"`
	ToolTimeout               time.Duration `koanf:"tool_timeout"`
	TurnIdleTimeout           time.Duration `koanf:"turn_idle_timeout"`
	MaxConcurrentTurnsGlobal  int           `koanf:"max_concurrent_turns_global"`
	MaxConcurrentTurnsPerApp  int           `koanf:"max_concurrent_turns_per_app"`
	MaxConcurrentTurnsPerUser int           `koanf:"max_concurrent_turns_per_user"`
	MaxConcurrentLLMCalls     int           `koanf:"max_concurrent_llm_calls"`
	MaxAgentDepth             int           `koanf:"max_agent_depth"`
	MaxAgentsPerSession       int           `koanf:"max_agents_per_session"`
	MaxCallAppDepth           int           `koanf:"max_call_app_depth"`
	// AgentMessageMaxHops bounds a chain of ask_agent messages (A asks B, B
	// asks C…), so two agents cannot relaunch each other forever. 0: no bound.
	AgentMessageMaxHops int `koanf:"agent_message_max_hops"`
	// AgentMessageTimeout is how long an ask_agent may stay unanswered before
	// the asker is told it timed out. 0: never.
	AgentMessageTimeout time.Duration     `koanf:"agent_message_timeout"`
	Streaming           bool              `koanf:"streaming"`
	TitleProvider       string            `koanf:"title_provider"`
	TitleModel          string            `koanf:"title_model"`
	TokenCountWorkers   int               `koanf:"token_count_workers"`
	SummaryWorkers      int               `koanf:"summary_workers"`
	Context             map[string]string `koanf:"context"`
}

var ContextSettings = []string{
	"bg_summary", "bg_summary_fresh", "bg_summary_start", "bg_summary_step", "history_max_hits", "history_read_chars", "history_snippet_chars", "history_tools",
	"hot_path", "message_frame", "pin_instruction",
	"recall", "recall_across_sessions", "recall_across_sessions_index", "recall_across_sessions_max",
	"recall_context_bytes", "recall_max_bytes", "recall_max_hits", "recall_passage_bytes",
	"recall_query_bytes", "recall_sessions", "recall_share", "recall_tool_max_bytes", "recall_tools",
	"recall_workers", "session_cache",
	"slide_estimate_ms", "slide_keep", "slide_min_messages", "slide_passes", "slide_start",
	"summary_max_tokens",
	"tree", "tree_block_bytes", "tree_block_messages", "tree_fanout", "tree_input_bytes",
	"tree_jobs_per_run", "tree_sessions", "tree_share", "tree_timeout_s", "tree_words",
	"tree_words_step", "tree_workers",
	"user_reserve",
}

func ContextSettingEnv(key string) string {
	return "TIDE_CONTEXT_" + strings.ToUpper(key)
}

type Logging struct {
	Level  string `koanf:"level"`
	Format string `koanf:"format"`
}

// DataDirEnv names the data directory explicitly, for the one case where the
// home directory is the wrong answer: a Windows service runs as LocalSystem, so
// "~/.tide" would resolve to the system profile and the daemon would serve
// an empty database while the user's own apps and sessions sat untouched next
// door. The installer records the real profile here when it registers the
// service.
const DataDirEnv = "TIDE_DATA_DIR"

func defaultDataDir() string {
	if d := strings.TrimSpace(os.Getenv(DataDirEnv)); d != "" {
		return d
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".tide")
	}
	return ".tide"
}

func defaultAppsRoot() string     { return filepath.Join(defaultDataDir(), "apps") }
func defaultSessionsRoot() string { return filepath.Join(defaultDataDir(), "sessions") }
func defaultDSN() string          { return filepath.Join(defaultDataDir(), "tide.db") }

func Defaults() Config {
	return Config{
		Replay: Replay{Enabled: true},
		MCP:    MCP{IdleTimeout: 30 * time.Minute},
		Server: Server{
			Host:             "127.0.0.1",
			Port:             8000,
			ReadTimeout:      30 * time.Second,
			WriteTimeout:     30 * time.Second,
			HandlerTimeout:   10 * time.Minute,
			ShutdownTimeout:  30 * time.Second,
			TurnDrainTimeout: 60 * time.Second,
			CORSOrigins: []string{
				"http://localhost:3000", "http://127.0.0.1:3000",
				"http://localhost:5173", "http://127.0.0.1:5173",
				"http://localhost:5174", "http://127.0.0.1:5174",
			},
		},
		SocketIO: SocketIO{
			PingInterval:      25 * time.Second,
			PingTimeout:       20 * time.Second,
			MaxHTTPBufferSize: 1_000_000,
			ConnectTimeout:    45 * time.Second,
		},
		Database: Database{
			Driver:          "sqlite",
			DSN:             defaultDSN(),
			MaxOpenConns:    25,
			MaxIdleConns:    5,
			ConnMaxLifetime: 5 * time.Minute,
			LogLevel:        "warn",
		},
		Auth: Auth{
			Enabled:             false,
			Issuer:              "",
			Audience:            "",
			JWKSURL:             "",
			UserIDClaim:         "sub",
			JWKSRefreshInterval: 24 * time.Hour,
			JWKSFailureBackoff:  30 * time.Second,
			JWTLeeway:           60 * time.Second,
			DevMode:             false,
			TokenExchange: TokenExchange{
				Audience: "tide",
				TokenTTL: 10 * time.Minute,
				KeyFile:  filepath.Join(defaultDataDir(), "auth", "exchange-signing-key.pem"),
			},
			GatewayTokens: GatewayTokens{
				Audience: "runtime-gateway",
				TokenTTL: 10 * time.Minute,
				KeyFile:  filepath.Join(defaultDataDir(), "auth", "exchange-signing-key.pem"),
			},
		},
		Apps: Apps{
			Root: defaultAppsRoot(),
		},
		Sessions: Sessions{
			Root:                   defaultSessionsRoot(),
			NumShards:              32,
			QueueCapPerShard:       16384,
			BatchMax:               500,
			FlushInterval:          25 * time.Millisecond,
			FDCachePerShard:        512,
			SyncParallel:           32,
			PerSidQuotaPct:         12,
			Fsync:                  true,
			MaxStatesInMemory:      100_000,
			StateIdleEvictAfter:    30 * time.Minute,
			EvictionInterval:       1 * time.Minute,
			SubscriberQueueSize:    1024,
			SubscriberMaxSlowDrops: 100,
		},
		Workers: Workers{
			LLM: WorkerLLM{
				Count:           1,
				GatewayURL:      "",
				DecisionModel:   "clef-flash",
				DecisionTimeout: 4 * time.Second,
				Concurrency:     4096,
				BufferSize:      16384,
				StartTimeout:    15 * time.Second,
				StopTimeout:     10 * time.Second,
				BackoffMin:      500 * time.Millisecond,
				BackoffMax:      30 * time.Second,
				MaxFailures:     5,
				HealthEvery:     5 * time.Second,
				// 3 retries (4 attempts) absorbs a short burst of transient
				// upstream 5xx / rate-limits from a single provider route
				// (e.g. a Cloudflare blip) before the turn-level retry has to
				// escalate. Only fires on a retryable failure; all attempts
				// share one deadline, so this never makes a slow call slower.
				ClientRetries: 3,
				ClientTimeout: 60 * time.Second,
			},
			Embeddings: WorkerEmbeddings{
				StartTimeout:  30 * time.Second,
				StopTimeout:   10 * time.Second,
				BackoffMin:    500 * time.Millisecond,
				BackoffMax:    30 * time.Second,
				MaxFailures:   5,
				HealthEvery:   5 * time.Second,
				ClientTimeout: 60 * time.Second,
			},
		},
		Runtime: Runtime{
			MaxTurns:                  200,
			MaxConsecutiveFailures:    8,
			ToolTimeout:               60 * time.Minute,
			TurnIdleTimeout:           75 * time.Minute,
			MaxConcurrentTurnsGlobal:  4096,
			MaxConcurrentTurnsPerApp:  4096,
			MaxConcurrentTurnsPerUser: 32,
			Streaming:                 true,
			MaxCallAppDepth:           4,
			AgentMessageMaxHops:       8,
			AgentMessageTimeout:       30 * time.Minute,
			TokenCountWorkers:         4,
			SummaryWorkers:            8,
		},
		Logging: Logging{
			Level:  "info",
			Format: "tint",
		},
	}
}

func LocalDefaults() Config {
	cfg := Defaults()
	cfg.Sessions.QueueCapPerShard = 1024
	cfg.Sessions.FDCachePerShard = 16
	cfg.Sessions.MaxStatesInMemory = 256
	cfg.Sessions.StateIdleEvictAfter = 3 * time.Minute
	cfg.Sessions.EvictionInterval = 30 * time.Second
	cfg.Workers.LLM.Concurrency = 32
	cfg.Workers.LLM.BufferSize = 256
	cfg.Runtime.TokenCountWorkers = 2
	cfg.Runtime.SummaryWorkers = min(4, max(2, runtime.NumCPU()))
	return cfg
}

func (c *Config) IsLocal() bool {
	if c == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(c.Server.Profile)) {
	case ProfileLocal:
		return true
	case ProfileServer:
		return false
	default:
		return !c.Server.Cloud && !c.Auth.Enabled
	}
}

func Load(path string) (*Config, error) {
	var fileLoaded bool
	userK := koanf.New(".")
	if path != "" {
		if _, err := os.Stat(path); err == nil {
			if err := userK.Load(expandedFile{path: path}, yaml.Parser()); err != nil {
				return nil, fmt.Errorf("config: read %s: %w", path, err)
			}
			fileLoaded = true
		} else {
			// Not fatal on purpose (TestConfig_MissingFileIsNotFatal) - a
			// self-hosted binary should still boot without its file. But a
			// missed -config falls through to Defaults(), which has auth
			// disabled and dev_mode on: silent here means every request
			// gets accepted as anonymous with nothing in the logs to catch
			// it. Loud instead, so this is visible in the boot log at once.
			slog.Warn("config: file not found, continuing with defaults (auth is OFF unless set another way)",
				"path", path)
		}
	}

	envProvider := env.Provider("TIDE_", ".", func(s string) string {
		return strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(s, "TIDE_")), "__", ".")
	})
	if err := userK.Load(envProvider, nil); err != nil {
		return nil, fmt.Errorf("config: load env: %w", err)
	}

	var probe Config
	if err := userK.UnmarshalWithConf("", &probe, koanf.UnmarshalConf{Tag: "koanf"}); err != nil {
		return nil, fmt.Errorf("config: unmarshal: %w", err)
	}

	cfg := Defaults()
	if probe.IsLocal() {
		cfg = LocalDefaults()
	}

	k := koanf.New(".")
	if err := k.Load(structProvider(&cfg), nil); err != nil {
		return nil, fmt.Errorf("config: load defaults: %w", err)
	}
	if fileLoaded {
		if err := k.Load(expandedFile{path: path}, yaml.Parser()); err != nil {
			return nil, fmt.Errorf("config: read %s: %w", path, err)
		}
	}
	if err := k.Load(envProvider, nil); err != nil {
		return nil, fmt.Errorf("config: load env: %w", err)
	}

	var out Config
	if err := k.UnmarshalWithConf("", &out, koanf.UnmarshalConf{Tag: "koanf"}); err != nil {
		return nil, fmt.Errorf("config: unmarshal: %w", err)
	}
	if k.Exists("llm") {
		slog.Warn("config: the llm section is not read: give a model its key in the app (brain.config.api_key) or in the gateway")
	}
	if out.Auth.TokenExchange.Issuer == "" {
		out.Auth.TokenExchange.Issuer = strings.TrimRight(out.Server.PublicBaseURL, "/")
	}
	if out.Auth.GatewayTokens.Issuer == "" {
		out.Auth.GatewayTokens.Issuer = strings.TrimRight(out.Server.PublicBaseURL, "/")
	}
	if out.Background.Manage && strings.TrimSpace(out.Background.OpsURL) == "" {
		out.Background.OpsURL = DefaultBackgroundOpsURL
	}
	if err := out.Validate(); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Config) Validate() error {
	if p := strings.ToLower(strings.TrimSpace(c.Server.Profile)); p != "" && p != ProfileLocal && p != ProfileServer {
		return fmt.Errorf("config: server.profile must be %q or %q (got %q)", ProfileLocal, ProfileServer, c.Server.Profile)
	}
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		return fmt.Errorf("config: server.port %d out of range (1-65535)", c.Server.Port)
	}
	if (!c.Auth.Enabled || c.Auth.DevMode) && !loopbackHost(c.Server.Host) {
		return fmt.Errorf("config: server.host %q is reachable from the network while auth is off or in dev mode, so anyone could act as any user: enable auth (auth.enabled true, auth.dev_mode false) or listen on 127.0.0.1", c.Server.Host)
	}
	if err := c.Knowledge.Vector.validate(c.Database.Driver); err != nil {
		return err
	}
	if c.MCP.IdleTimeout < 0 || c.MCP.MaxLocalProcesses < 0 || c.MCP.MaxRemoteConnections < 0 {
		return fmt.Errorf("config: mcp.idle_timeout, mcp.max_local_processes and mcp.max_remote_connections cannot be negative (0 = no limit)")
	}
	if err := c.Auth.validateIssuers(); err != nil {
		return err
	}
	if err := c.Auth.validateTokenExchange(); err != nil {
		return err
	}
	if err := c.Auth.validateGatewayTokens(); err != nil {
		return err
	}
	if c.Auth.Enabled && !c.Auth.DevMode {
		if c.Auth.JWKSURL != "" && !jwksURLAllowed(c.Auth.JWKSURL) {
			return fmt.Errorf("config: auth.jwks_url %q must use https (or http on loopback)", c.Auth.JWKSURL)
		}
		if c.Auth.JWKSURL == "" && c.Auth.Issuer != "" && !jwksURLAllowed(c.Auth.Issuer) {
			return fmt.Errorf("config: auth.issuer %q must use https (or http on loopback)", c.Auth.Issuer)
		}
		if c.Auth.JWKSURL == "" && c.Auth.Issuer == "" && c.Auth.ServiceURL == "" && len(c.Auth.Issuers) == 0 {
			return fmt.Errorf("config: auth.enabled requires one of auth.jwks_url, auth.issuer, auth.service_url, auth.issuers (or auth.dev_mode)")
		}
	}
	for _, o := range c.Server.CORSOrigins {
		if o == "*" && len(c.Server.CORSOrigins) > 1 {
			return fmt.Errorf("config: server.cors_origins cannot mix \"*\" with explicit origins")
		}
	}
	if c.Sessions.NumShards < 1 {
		return fmt.Errorf("config: sessions.num_shards must be >= 1 (got %d)", c.Sessions.NumShards)
	}
	if c.Sessions.SyncParallel < 1 {
		return fmt.Errorf("config: sessions.sync_parallel must be >= 1 (got %d)", c.Sessions.SyncParallel)
	}
	if c.Database.Driver == "" {
		return fmt.Errorf("config: database.driver is required")
	}
	for k := range c.Runtime.Context {
		if !slices.Contains(ContextSettings, k) {
			return fmt.Errorf("config: runtime.context.%s is not a context setting; known settings: %s", k, strings.Join(ContextSettings, ", "))
		}
	}
	return nil
}

// loopbackHost says whether a listen address only accepts connections from
// this machine. An empty host listens on every interface.
// jwksURLAllowed: keys that sign users' tokens come over https; plain http
// only from this machine, where nothing on the network can change them (an
// identity provider run next to the runtime, as in a local trial).
func jwksURLAllowed(raw string) bool {
	if strings.HasPrefix(raw, "https://") {
		return true
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "http" && loopbackHost(u.Hostname())
}

func loopbackHost(host string) bool {
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type Quotas struct {
	DefaultPlan string               `koanf:"default_plan"`
	Plans       map[string]QuotaPlan `koanf:"plans"`
}

type QuotaPlan struct {
	KnowledgeMaxDocBytes     int64 `koanf:"knowledge_max_doc_bytes"`
	KnowledgeMaxTotalBytes   int64 `koanf:"knowledge_max_total_bytes"`
	KnowledgeMaxDocs         int64 `koanf:"knowledge_max_docs"`
	KnowledgeMaxBases        int64 `koanf:"knowledge_max_bases"`
	KnowledgeMaxWebsitePages int64 `koanf:"knowledge_max_website_pages"`
	BundleMaxFileBytes       int64 `koanf:"bundle_max_file_bytes"`
	BundleMaxTotalBytes      int64 `koanf:"bundle_max_total_bytes"`
}

// Knowledge is where every app's knowledge bases live, unless an app names its
// own vector store in its rag module config.
type Knowledge struct {
	Vector VectorStore `koanf:"vector"`
}

// VectorStore is a vector database the runtime connects to. Type is qdrant,
// postgres (pgvector) or elasticsearch. A postgres store with no DSN uses the
// runtime's own database.
func (v VectorStore) validate(dbDriver string) error {
	kind := strings.ToLower(strings.TrimSpace(v.Type))
	switch kind {
	case "":
		return nil
	case "postgres", "postgresql", "pg", "pgvector":
		if strings.TrimSpace(v.DSN) == "" && strings.TrimSpace(v.URL) == "" {
			switch strings.ToLower(strings.TrimSpace(dbDriver)) {
			case "postgres", "postgresql", "pg", "pgvector":
			default:
				return fmt.Errorf("config: knowledge.vector.type is postgres with no dsn, so it would use the runtime's own database, which is %q, not Postgres: set knowledge.vector.dsn to a Postgres database with pgvector, or use qdrant or elasticsearch", dbDriver)
			}
		}
	case "qdrant", "elasticsearch", "elastic", "es":
	default:
		return fmt.Errorf("config: knowledge.vector.type %q is not one of postgres, qdrant, elasticsearch", v.Type)
	}
	return nil
}

type VectorStore struct {
	Type      string `koanf:"type"`
	URL       string `koanf:"url"`
	APIKey    string `koanf:"api_key"`
	DSN       string `koanf:"dsn"`
	IndexName string `koanf:"index_name"`
}

// Guard configures the decision model that judges the calls of the apps that declare security.guard. Nothing is sent to
// it for the other apps.
type Guard struct {
	Decision GuardDecision `koanf:"decision"`
}

// GuardDecision is the decision model of the guard. Without a URL, the calls an app guards follow its on_failure.
type GuardDecision struct {
	// URL is a System One endpoint: a TideRT gateway's /v1/decisions, https://api.typesafe.ai/v1/systemone, or any
	// compatible service.
	URL string `koanf:"url"`
	// Model names the decision model at that endpoint, for example jev-1.13.0.
	Model string `koanf:"model"`
	// APIKeyEnv names the environment variable holding the key; the key itself never goes in the config file.
	APIKeyEnv string `koanf:"api_key_env"`
	// UserToken sends the token the runtime signs for the user (auth.gateway_tokens) instead of the key, so the
	// gateway files the request under that user. Only for your own gateway: never send users' tokens to another service.
	UserToken bool `koanf:"user_token"`
	// Timeout bounds the wait for the model; past it on_failure applies (default 2s).
	Timeout time.Duration `koanf:"timeout"`
}

// ToolSearch configures how search_tools ranks an agent's tools.
type ToolSearch struct {
	Decision ToolSearchDecision `koanf:"decision"`
}

// ToolSearchDecision is the optional decision model that reorders the best candidates of each tool search. Off by
// default: when on, every search sends its text and the candidates' names and descriptions to URL.
type ToolSearchDecision struct {
	Enabled bool `koanf:"enabled"`
	// URL is a System One endpoint: a TideRT gateway's /v1/decisions, https://api.typesafe.ai/v1/systemone, or any
	// compatible service.
	URL string `koanf:"url"`
	// Model names the decision model at that endpoint, for example jev-1.13.0.
	Model string `koanf:"model"`
	// APIKeyEnv names the environment variable holding the key; the key itself never goes in the config file.
	APIKeyEnv string `koanf:"api_key_env"`
	// UserToken sends the token the runtime signs for the user (auth.gateway_tokens) instead of the key, so the
	// gateway files the request under that user. Only for your own gateway: never send users' tokens to another service.
	UserToken bool `koanf:"user_token"`
	// Candidates is how many of the best results the model reorders (default 20).
	Candidates int `koanf:"candidates"`
	// Timeout bounds the wait for the model; past it the search keeps its own order (default 2s).
	Timeout time.Duration `koanf:"timeout"`
}
