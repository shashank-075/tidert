package compiler_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const pathProbeHead = `schema_version: 1
app:
  app_id: path-probe
  name: Path Probe
  version: "0.1.0"
  description: probe
runtime:
  mode: conversation
  entry_agent: main
agents:
  - id: main
    brain:
      provider: ollama
      model: qwen2.5:3b
      backend: openai_compat
      config:
        base_url: http://localhost:11434/v1
        api_key: ollama
`

// A diagnostic with no path cannot light anything up in the builder: the canvas
// block stays grey and the form field stays clean while the deploy is refused.
func TestEveryErrorCarriesAPath(t *testing.T) {
	cases := map[string]string{
		"unknown entry agent":  strings.Replace(pathProbeHead, "entry_agent: main", "entry_agent: ghost", 1),
		"unknown runtime mode": strings.Replace(pathProbeHead, "mode: conversation", "mode: teleport", 1),
		"unknown top field":    pathProbeHead + "runtime_extra: 3\n",
		"unknown agent field":  pathProbeHead + "  - id: other\n    braim: {}\n",
		"unknown module":       pathProbeHead + "tools:\n  modules:\n    filesysteme: {}\n",
		"unknown middleware":   pathProbeHead + "tools:\n  modules:\n    web:\n      middleware:\n        - name: nope\n",
		"unknown provider":     strings.Replace(pathProbeHead, "provider: ollama", "provider: ollamma", 1),
		"flow step with no agent": pathProbeHead +
			"flow:\n  entry: s\n  nodes:\n    - id: s\n      type: agent\n",
		"flow route to nowhere": pathProbeHead +
			"flow:\n  entry: s\n  nodes:\n    - id: s\n      type: agent\n      agent: main\n      routes:\n        - to: nowhere\n",
		"cron with no schedule": pathProbeHead +
			"tools:\n  modules:\n    channels:\n      config:\n        providers:\n          p:\n            adapter: cron\n            activation:\n              agent: main\n",
	}

	dotted := regexp.MustCompile(`^[a-z_][a-zA-Z0-9_.*-]*$`)

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			res, err := newCompilerForFixtures(t).Compile(dir)
			if err != nil {
				t.Fatalf("compile: %v", err)
			}
			errs := res.Diagnostics.Errors()
			if len(errs) == 0 {
				t.Fatal("this app was supposed to be refused")
			}
			for _, d := range errs {
				if strings.TrimSpace(d.Path) == "" {
					t.Fatalf("[%s] %q carries no path", d.Code, d.Message)
				}
				if !dotted.MatchString(d.Path) {
					t.Fatalf("[%s] path %q is not the dotted form the builder resolves", d.Code, d.Path)
				}
			}
		})
	}
}
