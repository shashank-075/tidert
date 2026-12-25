package account

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	providerutils "github.com/maximhq/bifrost/core/providers/utils"
	"github.com/maximhq/bifrost/core/schemas"
)

const defaultConnectTimeoutMS = 5000

func envPositiveInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

// maxCallsPerProvider is the most calls the provider library keeps open to one
// provider host. It lowers any higher value to this one.
const maxCallsPerProvider = 10000

func newProviderConfig() *schemas.ProviderConfig {
	providerutils.SetConnectTimeout(time.Duration(envPositiveInt("TIDE_GATEWAY_PROVIDER_CONNECT_TIMEOUT_MS", defaultConnectTimeoutMS)) * time.Millisecond)
	cfg := &schemas.ProviderConfig{
		NetworkConfig: schemas.NetworkConfig{
			MaxConnsPerHost:                envPositiveInt("TIDE_GATEWAY_PROVIDER_MAX_CONNS_PER_HOST", maxCallsPerProvider),
			DefaultRequestTimeoutInSeconds: providerTimeoutS(),
		},
	}
	return cfg
}

func providerTimeoutS() int {
	return envPositiveInt("TIDE_GATEWAY_PROVIDER_TIMEOUT_S", schemas.DefaultRequestTimeoutInSeconds)
}

func ProviderTimeoutMS() int { return providerTimeoutS() * 1000 }

// maxCalls is the most calls one provider can be given room for.
func maxCalls() int {
	return envPositiveInt("TIDE_GATEWAY_PROVIDER_CONCURRENCY", maxCallsPerProvider)
}

// withRoom returns the configuration with workers for the given calls at once.
// The queue also holds the calls that waited in a smaller one.
func withRoom(cfg *schemas.ProviderConfig, calls int) *schemas.ProviderConfig {
	sized := *cfg
	sized.ConcurrencyAndBufferSize.Concurrency = calls
	sized.ConcurrencyAndBufferSize.BufferSize = envPositiveInt("TIDE_GATEWAY_PROVIDER_BUFFER_SIZE", 5000) + calls
	return &sized
}

type StaticAccount struct {
	providers map[schemas.ModelProvider]providerEntry
}

type providerEntry struct {
	config *schemas.ProviderConfig
	keys   []schemas.Key
}

func New() *StaticAccount {
	return &StaticAccount{
		providers: make(map[schemas.ModelProvider]providerEntry),
	}
}

func (a *StaticAccount) AddFromEnv(provider schemas.ModelProvider, envVar string, models []string) error {
	apiKey := os.Getenv(envVar)
	if apiKey == "" {
		return fmt.Errorf("env var %s not set for provider %s", envVar, provider)
	}
	a.providers[provider] = providerEntry{
		config: newProviderConfig(),
		keys: []schemas.Key{{
			ID:     fmt.Sprintf("%s-default", provider),
			Value:  schemas.SecretVar{Val: apiKey},
			Models: schemas.WhiteList(models),
			Weight: 1.0,
		}},
	}
	return nil
}

func (a *StaticAccount) GetConfiguredProviders() ([]schemas.ModelProvider, error) {
	out := make([]schemas.ModelProvider, 0, len(a.providers))
	for k := range a.providers {
		out = append(out, k)
	}
	return out, nil
}

func (a *StaticAccount) GetKeysForProvider(ctx context.Context, providerKey schemas.ModelProvider) ([]schemas.Key, error) {
	e, ok := a.providers[providerKey]
	if !ok {
		return nil, fmt.Errorf("provider not configured: %s", providerKey)
	}
	return e.keys, nil
}

func (a *StaticAccount) GetConfigForProvider(providerKey schemas.ModelProvider) (*schemas.ProviderConfig, error) {
	e, ok := a.providers[providerKey]
	if !ok {
		return nil, fmt.Errorf("provider not configured: %s", providerKey)
	}
	return e.config, nil
}
