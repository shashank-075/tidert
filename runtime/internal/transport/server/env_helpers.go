package server

import (
	"os"

	"github.com/tidert/tidert/runtime/internal/platform/config"
	"strconv"
	"strings"
)

func envFloat(name string, def float64) float64 {
	if v, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv(name)), 64); err == nil && v > 0 && v <= 1 {
		return v
	}
	return def
}

func applyContextSettings(cfg *config.Config) {
	if cfg == nil {
		return
	}
	for k, v := range cfg.Runtime.Context {
		if name := config.ContextSettingEnv(k); os.Getenv(name) == "" {
			_ = os.Setenv(name, v)
		}
	}
}
