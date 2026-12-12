package server

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/platform/config"
)

func TestContextSettings_FileFillsTheEnvironmentAndTheEnvironmentWins(t *testing.T) {
	t.Setenv("TIDE_CONTEXT_RECALL", "")
	t.Setenv("TIDE_CONTEXT_TREE", "")
	t.Setenv("TIDE_CONTEXT_TREE_SHARE", "0.4")
	cfg := &config.Config{Runtime: config.Runtime{Context: map[string]string{"recall": "true", "tree": "on", "tree_share": "0.2"}}}
	applyContextSettings(cfg)
	if !envOn("TIDE_CONTEXT_RECALL") || !envOn("TIDE_CONTEXT_TREE") {
		t.Fatal("recall and tree set in the config file must be on")
	}
	if got := envFloat("TIDE_CONTEXT_TREE_SHARE", 0.3); got != 0.4 {
		t.Fatalf("tree_share = %v, want 0.4: a variable set in the environment wins over the file", got)
	}
}

func TestContextSettings_ATrueInTheFileTurnsAFeatureOn(t *testing.T) {
	t.Setenv("TIDE_CONTEXT_RECALL", "")
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte("runtime:\n  context:\n    recall: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	applyContextSettings(cfg)
	if !envOn("TIDE_CONTEXT_RECALL") {
		t.Fatalf("recall: true in the config file left recall off (value %q)", os.Getenv("TIDE_CONTEXT_RECALL"))
	}
}

func TestContextSettings_EveryNameReadByTheCodeIsAKnownSetting(t *testing.T) {
	name := regexp.MustCompile(`TIDE_CONTEXT_[A-Z0-9_]+`)
	seen := map[string]bool{}
	for _, root := range []string{"../../../internal", "../../../pkg", "../../../../harness"} {
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, m := range name.FindAllString(string(src), -1) {
				seen[strings.ToLower(strings.TrimPrefix(m, "TIDE_CONTEXT_"))] = true
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) == 0 {
		t.Fatal("no setting found: the walk did not reach the sources")
	}
	for k := range seen {
		if !slices.Contains(config.ContextSettings, k) {
			t.Errorf("TIDE_CONTEXT_%s is read by the code but runtime.context.%s is not in config.ContextSettings", strings.ToUpper(k), k)
		}
	}
	for _, k := range config.ContextSettings {
		if !seen[k] {
			t.Errorf("runtime.context.%s is listed but nothing reads TIDE_CONTEXT_%s", k, strings.ToUpper(k))
		}
	}
}
