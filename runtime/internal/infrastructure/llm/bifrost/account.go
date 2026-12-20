package bifrost

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	schemas "github.com/maximhq/bifrost/core/schemas"

	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

var routeInfoPool = sync.Pool{
	New: func() any { return new(routeInfo) },
}

func acquireRouteInfo(byok bool, apiKey, userJWT, baseURL string) *routeInfo {
	r := routeInfoPool.Get().(*routeInfo)
	r.BYOK = byok
	r.APIKey = apiKey
	r.UserJWT = llm.FreshJWT(userJWT)
	r.BaseURL = baseURL
	return r
}

func releaseRouteInfo(r *routeInfo) {
	if r == nil {
		return
	}
	*r = routeInfo{}
	routeInfoPool.Put(r)
}

const ServiceHeader = "X-Runtime-Service"

type Config struct {
	GatewayURL             string
	AppNamespace           string
	Experiment             string
	ExperimentVariant      string
	ServiceSecret          string
	Concurrency            int
	BufferSize             int
	CBThreshold            int
	CBWindow               time.Duration
	CBOpenFor              time.Duration
	PerProviderConcurrency map[string]int
	PerProviderBufferSize  map[string]int
	AuditEnabled           bool
	CacheLastMessage       bool
	Logger                 *slog.Logger
}

type ctxKey int

const ctxKeyRoute ctxKey = iota

type routeInfo struct {
	BYOK    bool
	APIKey  string
	UserJWT string
	BaseURL string
}

type account struct {
	cfg Config
}

func newAccount(cfg Config) *account {
	return &account{cfg: cfg}
}

func (a *account) GetConfiguredProviders() ([]schemas.ModelProvider, error) {
	return nil, nil
}

func (a *account) GetKeysForProvider(ctx context.Context, p schemas.ModelProvider) ([]schemas.Key, error) {
	r, _ := ctx.Value(ctxKeyRoute).(*routeInfo)
	if r == nil {
		return nil, errors.New("bifrost: no route info in context")
	}
	if r.BYOK {
		if r.APIKey == "" && r.BaseURL == "" {
			return nil, errors.New("bifrost: BYOK requested but neither APIKey nor BaseURL is set")
		}
		key := schemas.Key{
			ID:     "direct",
			Value:  *schemas.NewSecretVar(r.APIKey),
			Models: schemas.WhiteList{"*"},
			Weight: 1.0,
		}
		if r.BaseURL != "" {
			// Each provider reads its server URL from its own key config, so
			// the URL has to land on the field the resolved provider looks at -
			// putting it on the vLLM one always worked only because every
			// request was being forced through the vLLM provider.
			base := *schemas.NewSecretVar(strings.TrimSuffix(strings.TrimRight(r.BaseURL, "/"), "/v1"))
			switch p {
			case schemas.Ollama:
				key.OllamaKeyConfig = &schemas.OllamaKeyConfig{URL: base}
			case schemas.SGL:
				key.SGLKeyConfig = &schemas.SGLKeyConfig{URL: base}
			default:
				key.VLLMKeyConfig = &schemas.VLLMKeyConfig{URL: base}
			}
		}
		return []schemas.Key{key}, nil
	}
	if r.UserJWT == "" {
		return nil, errors.New("bifrost: gateway mode requires UserJWT")
	}
	return []schemas.Key{{
		ID:     "gateway",
		Value:  *schemas.NewSecretVar(r.UserJWT),
		Models: schemas.WhiteList{"*"},
		Weight: 1.0,
	}}, nil
}

func (a *account) GetConfigForProvider(p schemas.ModelProvider) (*schemas.ProviderConfig, error) {
	concurrency := a.cfg.Concurrency
	if v, ok := a.cfg.PerProviderConcurrency[strings.ToLower(string(p))]; ok && v > 0 {
		concurrency = v
	}
	bufferSize := a.cfg.BufferSize
	if v, ok := a.cfg.PerProviderBufferSize[strings.ToLower(string(p))]; ok && v > 0 {
		bufferSize = v
	}
	cfg := &schemas.ProviderConfig{
		ConcurrencyAndBufferSize: schemas.ConcurrencyAndBufferSize{
			Concurrency: maxInt(concurrency, 8),
			BufferSize:  maxInt(bufferSize, 256),
		},
	}
	if p == schemas.OpenAI && a.cfg.GatewayURL != "" {
		cfg.NetworkConfig.BaseURL = strings.TrimSuffix(
			strings.TrimRight(a.cfg.GatewayURL, "/"), "/v1")
		cfg.NetworkConfig.AllowPrivateNetwork = true
		if a.cfg.ServiceSecret != "" {
			cfg.NetworkConfig.ExtraHeaders = map[string]schemas.SecretVar{ServiceHeader: {Val: a.cfg.ServiceSecret}}
		}
	}
	return cfg, nil
}

func applyProviderProtocol(bc *schemas.BifrostContext, provider, backend string, byok bool) {
	isCopilot := strings.EqualFold(provider, "github_copilot") || strings.EqualFold(backend, "github_copilot")
	if !byok || !isCopilot {
		return
	}
	bc.SetValue(schemas.BifrostContextKeyURLPath, "/chat/completions")
	bc.SetValue(schemas.BifrostContextKeyExtraHeaders, map[string][]string{
		"Copilot-Integration-Id": {"vscode-chat"},
		"Editor-Version":         {"vscode/1.96.0"},
		"Editor-Plugin-Version":  {"copilot-chat/0.27.0"},
		"User-Agent":             {"GithubCopilot/1.270.0"},
	})
}

// providerFromName maps a declared provider name onto a bifrost provider.
// The empty provider means "we do not know this name".
func providerFromName(name string) schemas.ModelProvider {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "anthropic":
		return schemas.Anthropic
	case "openai":
		return schemas.OpenAI
	case "azure":
		return schemas.Azure
	case "bedrock":
		return schemas.Bedrock
	case "cohere":
		return schemas.Cohere
	case "mistral":
		return schemas.Mistral
	case "gemini", "google-gemini":
		return schemas.Gemini
	case "vertex":
		return schemas.Vertex
	case "groq":
		return schemas.Groq
	case "fireworks":
		return schemas.Fireworks
	case "perplexity":
		return schemas.Perplexity
	case "cerebras":
		return schemas.Cerebras
	case "ollama":
		return schemas.Ollama
	case "vllm":
		return schemas.VLLM
	case "openrouter":
		return schemas.OpenRouter
	case "huggingface":
		return schemas.HuggingFace
	case "xai", "grok":
		return schemas.XAI
	case "sgl":
		return schemas.SGL
	case "nebius":
		return schemas.Nebius
	case "parasail":
		return schemas.Parasail
	case "replicate":
		return schemas.Replicate
	}
	return ""
}

// supportsPerKeyURL reports the providers bifrost lets us point at an arbitrary
// server through the key config. For those we can honour a custom base URL
// while still speaking the provider's own dialect.
func supportsPerKeyURL(p schemas.ModelProvider) bool {
	return p == schemas.Ollama || p == schemas.SGL || p == schemas.VLLM
}

// defaultRepetitionPenalty WAS applied globally (frequency + presence) to break
// the token/thinking repetition loops small "flash" models fall into. DISABLED
// (0): a presence/frequency penalty is destructive for CODE generation — code
// legitimately repeats tokens (indentation, braces, `;`, common identifiers),
// and penalizing them makes flash models emit corrupted/truncated files. It hit
// tide-code hard. If loop-breaking is needed later, do it narrowly (a small
// frequency-only penalty, and never on code apps), not a blanket presence
// penalty on every request. Set >0 to re-enable the global default.
const defaultRepetitionPenalty = 0

// isCloudflareGLM reports whether a request targets a GLM (Zhipu) model on
// Cloudflare Workers AI. Those models reason verbosely by default and have no
// "low" effort — it's none (off) or high — and they accept the OpenAI-style
// reasoning_effort param. We use this to default them to "none" (direct, fast
// answers) unless an app explicitly asked for reasoning. Kept narrow on purpose:
// other providers/models (OpenAI o-series, DeepSeek) use different values and
// would reject "none".
func isCloudflareGLM(provider, model string) bool {
	p := strings.ToLower(provider)
	m := strings.ToLower(model)
	if !strings.Contains(p, "cloudflare") {
		return false
	}
	return strings.Contains(m, "glm") || strings.Contains(m, "zai")
}

// providerSupportsPenalties reports whether a provider accepts the OpenAI-style
// frequency_penalty / presence_penalty sampling params. Native Anthropic,
// Gemini, Vertex and Bedrock do NOT (they use different mechanisms and may
// reject unknown params); OpenAI and every OpenAI-compatible provider
// (cloudflare, deepseek, groq, openrouter, custom …) do. Keyed on the request's
// provider slug.
func providerSupportsPenalties(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "anthropic", "gemini", "google-gemini", "google", "vertex", "vertex_ai",
		"bedrock", "aws_bedrock":
		return false
	}
	return true
}

// rejectsAssistantReasoning reports whether the provider refuses
// reasoning_content on assistant messages, as Groq does. Matched on the
// endpoint too, since a Groq URL may be declared under another provider name.
func rejectsAssistantReasoning(req *llm.ChatRequest) bool {
	if strings.EqualFold(strings.TrimSpace(req.Provider), "groq") {
		return true
	}
	if req.BaseURL == "" {
		return false
	}
	u, err := url.Parse(req.BaseURL)
	return err == nil && strings.EqualFold(u.Hostname(), "api.groq.com")
}

// ResolveProvider picks the bifrost provider for a request.
//
// Order matters. A custom base URL used to win outright, which sent every
// self-hosted endpoint through the generic OpenAI-compatible provider - fine by
// accident for Ollama, whose URL shape is identical, but it meant a declared
// provider never spoke its own dialect. Providers bifrost can point at a custom
// server keep their identity; anything else with a base URL is treated as an
// OpenAI-compatible endpoint, which is what a custom provider entry means.
//
// Backend ("openai_compat"/"anthropic"/"github_copilot") only matters when the
// declared Provider name doesn't already resolve to a known bifrost provider -
// it lets a custom/unrecognized provider label still speak Anthropic's real
// dialect. It's ignored once a custom BaseURL is set: bifrost has no
// custom-endpoint key config for Anthropic (unlike Ollama/SGL/VLLM), so
// honoring it there would silently hit api.anthropic.com instead of the
// endpoint the user actually configured.
func ResolveProvider(req *llm.ChatRequest) schemas.ModelProvider {
	if !req.BYOK {
		return schemas.OpenAI
	}
	named := providerFromName(req.Provider)
	if supportsPerKeyURL(named) {
		return named
	}
	if req.BaseURL != "" {
		return schemas.VLLM
	}
	if named != "" {
		return named
	}
	if strings.EqualFold(req.Backend, "anthropic") {
		return schemas.Anthropic
	}
	return schemas.OpenAI
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
