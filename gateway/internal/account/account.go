package account

import (
	"context"
	"fmt"
	"os"
	"strconv"

	"github.com/maximhq/bifrost/core/schemas"
)

func envPositiveInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func newProviderConfig() *schemas.ProviderConfig {
	cfg := &schemas.ProviderConfig{
		NetworkConfig: schemas.NetworkConfig{
			MaxConnsPerHost: envPositiveInt("TIDE_GATEWAY_PROVIDER_MAX_CONNS_PER_HOST", 32768),
		},
	}
	if c := envPositiveInt("TIDE_GATEWAY_PROVIDER_CONCURRENCY", 0); c > 0 {
		cfg.ConcurrencyAndBufferSize.Concurrency = c
	}
	if b := envPositiveInt("TIDE_GATEWAY_PROVIDER_BUFFER_SIZE", 0); b > 0 {
		cfg.ConcurrencyAndBufferSize.BufferSize = b
	}
	return cfg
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
