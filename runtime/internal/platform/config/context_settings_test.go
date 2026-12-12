package config_test

import (
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/platform/config"
)

func TestConfig_ContextSettingsComeFromTheFile(t *testing.T) {
	clearTideRTEnv(t)
	path := writeTempYAML(t, "runtime:\n  context:\n    recall: true\n    tree: on\n    tree_share: 0.25\n    summary_max_tokens: 4096\n")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"recall": "1", "tree": "on", "tree_share": "0.25", "summary_max_tokens": "4096"}
	for k, v := range want {
		if got := cfg.Runtime.Context[k]; got != v {
			t.Errorf("runtime.context.%s = %q, want %q", k, got, v)
		}
	}
}

func TestConfig_UnknownContextSettingIsRefused(t *testing.T) {
	clearTideRTEnv(t)
	path := writeTempYAML(t, "runtime:\n  context:\n    recal: true\n")
	_, err := config.Load(path)
	if err == nil || !strings.Contains(err.Error(), "runtime.context.recal") {
		t.Fatalf("a misspelt setting must stop the daemon with its name, got %v", err)
	}
}
