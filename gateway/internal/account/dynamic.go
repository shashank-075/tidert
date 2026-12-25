package account

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/tidert/tidert/gateway/internal/credentials"
)

// KnownProviders lists Bifrost-native provider slugs the gateway can dispatch
// to without any base-URL override. Credentials are resolved per-request from
// the DB via context.
var KnownProviders = []schemas.ModelProvider{
	schemas.Anthropic,
	schemas.OpenAI,
	schemas.Cohere,
	schemas.Mistral,
	schemas.Groq,
	schemas.Gemini,
	schemas.Vertex,
	schemas.Bedrock,
	schemas.Azure,
	schemas.Ollama,
	schemas.SGL,
	schemas.OpenRouter,
	schemas.Cerebras,
	schemas.Parasail,
}

// IsKnown reports whether the given provider slug is one of the gateway's
// supported upstream dispatch targets (either Bifrost-native or a custom
// OpenAI-compat provider registered via SetProviderInfo).
func IsKnown(slug string) bool {
	for _, p := range KnownProviders {
		if string(p) == slug {
			return true
		}
	}
	defaultDynamic.mu.RLock()
	defer defaultDynamic.mu.RUnlock()
	_, ok := defaultDynamic.providers[slug]
	return ok
}

func isNativeBifrost(slug string) bool {
	for _, p := range KnownProviders {
		if string(p) == slug {
			return true
		}
	}
	return false
}

// ProviderInfo carries the runtime info needed to register a custom provider
// with Bifrost (compat dialect + upstream base URL).
type ProviderInfo struct {
	Slug    string
	Compat  string // "openai", "openai_compat", "anthropic", "bedrock", "vertex_ai", "azure"
	BaseURL string
	// InlineCost marks a provider that reports each call's cost inside the
	// response (provider_metadata.gateway.cost), as Vercel AI Gateway does.
	InlineCost bool
	// KeepCacheControl marks an OpenAI-compatible provider that takes
	// Anthropic-style cache_control markers and passes them on, as model
	// aggregators do. Others reject the unknown field, so it is stripped.
	KeepCacheControl bool
	// HasCredential says that a credential is stored for the provider.
	HasCredential bool
}

// TakesCacheMarkers reports whether a provider base URL is a known
// aggregator that passes cache_control markers on to the model.
func TakesCacheMarkers(baseURL string) bool {
	u := strings.ToLower(baseURL)
	return strings.Contains(u, "ai-gateway.vercel.sh") || strings.Contains(u, "openrouter.ai")
}

// KeepsCacheMarkers reports whether the provider takes cache_control markers.
func (a *DynamicAccount) KeepsCacheMarkers(slug string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.providers[slug].KeepCacheControl
}

// ReportsCostInline reports whether a provider base URL is one known to put
// each call's cost in the response.
func ReportsCostInline(baseURL string) bool {
	return strings.Contains(strings.ToLower(baseURL), "ai-gateway.vercel.sh")
}

// InlineCost reports whether the provider puts each call's cost in its
// responses.
func (a *DynamicAccount) InlineCost(slug string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.providers[slug].InlineCost
}

// LoadProvidersFunc is the boot-time + runtime hook the package uses to
// re-read gateway_providers. main wires it via SetReloadHook so admin
// handlers can call Reload() after a provider mutation without taking a
// direct dependency on the db package.
type LoadProvidersFunc func(ctx context.Context) ([]ProviderInfo, error)

var (
	reloadMu   sync.RWMutex
	reloadHook LoadProvidersFunc
)

// SetReloadHook registers the function used to reload provider catalogue
// from its source of truth (usually the DB).
func SetReloadHook(fn LoadProvidersFunc) {
	reloadMu.Lock()
	reloadHook = fn
	reloadMu.Unlock()
}

// Reload re-reads providers via the registered hook and applies them to the
// default DynamicAccount. Called by admin handlers after provider mutations
// and by /admin/diag/refresh-cache so Bifrost picks up new custom providers
// without a restart.
func Reload(ctx context.Context) error {
	reloadMu.RLock()
	fn := reloadHook
	reloadMu.RUnlock()
	if fn == nil {
		return nil
	}
	infos, err := fn(ctx)
	if err != nil {
		return err
	}
	defaultDynamic.SetProviders(infos)
	return nil
}

// Default returns the package-level DynamicAccount instance. Handlers can
// call Default().GetConfiguredProviders() etc. without threading the
// account through Deps.
func Default() *DynamicAccount {
	return defaultDynamic
}

// defaultDynamic is the package-level account instance; main.go wires
// providers via SetProviders so the chat path can resolve custom slugs
// without each call carrying a Repo dependency.
var defaultDynamic = &DynamicAccount{
	fallback:  New(),
	providers: map[string]ProviderInfo{},
}

type DynamicAccount struct {
	fallback  *StaticAccount
	mu        sync.RWMutex
	providers map[string]ProviderInfo       // slug -> info (for custom + native overrides)
	calls     map[schemas.ModelProvider]int // room of the providers that have grown
}

func NewDynamic(fallback *StaticAccount) *DynamicAccount {
	if fallback == nil {
		fallback = New()
	}
	defaultDynamic.mu.Lock()
	defaultDynamic.fallback = fallback
	defaultDynamic.mu.Unlock()
	return defaultDynamic
}

// SetProviders replaces the dynamic provider info table. Safe to call at any
// time; new requests pick up the change on their next config lookup.
func (a *DynamicAccount) SetProviders(infos []ProviderInfo) {
	m := make(map[string]ProviderInfo, len(infos))
	for _, info := range infos {
		m[info.Slug] = info
	}
	a.mu.Lock()
	a.providers = m
	a.mu.Unlock()
}

func (a *DynamicAccount) AddFromEnv(provider schemas.ModelProvider, envVar string, models []string) error {
	return a.fallback.AddFromEnv(provider, envVar, models)
}

// GetConfiguredProviders returns the providers to prepare at start: those with
// a stored credential or a key in the environment. Each one costs a worker per
// call it may keep open, so the others are prepared on their first call.
func (a *DynamicAccount) GetConfiguredProviders() ([]schemas.ModelProvider, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out, err := a.fallback.GetConfiguredProviders()
	if err != nil {
		return nil, err
	}
	for slug, info := range a.providers {
		if info.HasCredential && !slices.Contains(out, schemas.ModelProvider(slug)) {
			out = append(out, schemas.ModelProvider(slug))
		}
	}
	return out, nil
}

// GetKeysForProvider returns the per-request resolved credential when present
// in context, otherwise falls back to the static account, otherwise empty.
func (a *DynamicAccount) GetKeysForProvider(ctx context.Context, providerKey schemas.ModelProvider) ([]schemas.Key, error) {
	if resolved, ok := credentials.FromContext(ctx); ok && resolved.APIKey != "" {
		return []schemas.Key{{
			ID:     fmt.Sprintf("dyn-%s-%s", providerKey, resolved.CredentialID),
			Value:  schemas.SecretVar{Val: resolved.APIKey},
			Models: schemas.WhiteList{"*"},
			Weight: 1.0,
		}}, nil
	}
	if keys, err := a.fallback.GetKeysForProvider(ctx, providerKey); err == nil {
		return keys, nil
	}
	return []schemas.Key{}, nil
}

// GetConfigForProvider returns the provider's configuration, with room for the
// calls it takes at once now.
func (a *DynamicAccount) GetConfigForProvider(providerKey schemas.ModelProvider) (*schemas.ProviderConfig, error) {
	cfg, err := a.providerConfig(providerKey)
	if err != nil {
		return nil, err
	}
	return withRoom(cfg, a.callsAtOnce(providerKey)), nil
}

func (a *DynamicAccount) callsAtOnce(p schemas.ModelProvider) int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if n, ok := a.calls[p]; ok {
		return n
	}
	return min(startCalls, maxCalls())
}

func (a *DynamicAccount) setCallsAtOnce(p schemas.ModelProvider, n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.calls == nil {
		a.calls = map[schemas.ModelProvider]int{}
	}
	a.calls[p] = n
}

// providerConfig returns the static config if registered. Otherwise, if
// the slug is in the dynamic provider table, returns a NetworkConfig with the
// DB base_url; for non-native slugs (e.g. "featherless"), additionally wraps
// with a CustomProviderConfig pointing at the right base provider type.
// Defaults to an empty config so Bifrost's pool warmup never fails.
func (a *DynamicAccount) providerConfig(providerKey schemas.ModelProvider) (*schemas.ProviderConfig, error) {
	slug := string(providerKey)
	if cfg, err := a.fallback.GetConfigForProvider(providerKey); err == nil {
		return cfg, nil
	}

	a.mu.RLock()
	info, hasInfo := a.providers[slug]
	a.mu.RUnlock()

	cfg := newProviderConfig()
	if !hasInfo {
		return cfg, nil
	}
	if info.BaseURL != "" {
		baseURL := info.BaseURL
		// Native Bifrost providers (cerebras, groq, mistral, …) construct
		// upstream URLs as `<BaseURL>/v1/<path>`. The Python gateway stored
		// `.../v1` in gateway_providers.base_url because LiteLLM expected
		// the version baked in. To avoid the resulting `/v1/v1/...` double
		// for native providers, strip the trailing `/v1` here. Custom
		// providers handle this via RequestPathOverrides below.
		if isNativeBifrost(slug) {
			baseURL = strings.TrimSuffix(baseURL, "/")
			baseURL = strings.TrimSuffix(baseURL, "/v1")
		}
		cfg.NetworkConfig.BaseURL = baseURL
	}
	if !isNativeBifrost(slug) {
		// Custom provider: route through a Bifrost-native base type chosen by
		// the DB-declared compat. Defaults to OpenAI which covers the
		// vast majority of OpenAI-compatible providers.
		base := schemas.OpenAI
		switch info.Compat {
		case "anthropic":
			base = schemas.Anthropic
		case "bedrock":
			base = schemas.Bedrock
		case "gemini", "vertex_ai":
			base = schemas.Gemini
		}
		cpc := &schemas.CustomProviderConfig{
			CustomProviderKey: slug,
			BaseProviderType:  base,
		}
		// DB base_url for OpenAI-compat providers includes the API version
		// when the upstream wants it (e.g. featherless ".../v1") and omits it
		// when the upstream's API has no /v1 prefix (e.g. Copilot at
		// api.githubcopilot.com/chat/completions). Bifrost's OpenAI provider
		// always appends /v1/chat/completions to the BaseURL. Drop that /v1
		// from the path override unconditionally so we match what LiteLLM did
		// in the Python gateway: <base_url>/chat/completions.
		if base == schemas.OpenAI {
			cpc.RequestPathOverrides = map[schemas.RequestType]string{
				schemas.ChatCompletionRequest:       "/chat/completions",
				schemas.ChatCompletionStreamRequest: "/chat/completions",
				schemas.SpeechRequest:               "/audio/speech",
				schemas.SpeechStreamRequest:         "/audio/speech",
				schemas.TranscriptionRequest:        "/audio/transcriptions",
				schemas.TranscriptionStreamRequest:  "/audio/transcriptions",
				schemas.EmbeddingRequest:            "/embeddings",
				schemas.ListModelsRequest:           "/models",
			}
		}
		cfg.CustomProviderConfig = cpc
	}
	return cfg, nil
}
