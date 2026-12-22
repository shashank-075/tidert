package compiler_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"

	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
	"github.com/tidert/tidert/runtime/pkg/module"

	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/appdb"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/bash"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/browser"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/catalog"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/database"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/decide"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/eventemitter"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/filesystem"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/http"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/imagetool"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/lsp"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/mcp"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/rag"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/scheduler"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/vcs"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/web"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/whatsapp"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/workspace"
)

func newDocConformanceCompiler() *compiler.Compiler {
	return compiler.New().WithSources(catalog.RegistrySource{Registry: module.Default})
}

func TestExamplesCompile(t *testing.T) {
	root := filepath.Join("..", "..", "..", "examples")
	if _, err := os.Stat(root); err != nil {
		t.Skip("examples/ not present")
	}
	paths := []string{
		filepath.Join(root, "chat.yaml"),
		filepath.Join(root, "rag-qdrant.yaml"),
		filepath.Join(root, "scheduler.yaml"),
		filepath.Join(root, "connect-your-product", "shop-assistant", "app.yaml"),
		filepath.Join(root, "bundle-bot", "app.yaml"),
	}
	c := newDocConformanceCompiler()
	for _, p := range paths {
		p := p
		t.Run(filepath.Base(filepath.Dir(p))+"/"+filepath.Base(p), func(t *testing.T) {
			res, err := c.Compile(p)
			if err != nil {
				t.Fatalf("Compile(%s): %v", p, err)
			}
			for _, d := range res.Diagnostics.Errors() {
				t.Errorf("[%s] %s", d.Code, d.Message)
			}
			if !res.OK() {
				t.Fatalf("%s failed to compile", p)
			}
		})
	}
}

func TestBundleBotFixtureCompiles(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "examples", "bundle-bot")
	if _, err := os.Stat(dir); err != nil {
		t.Skip("examples/bundle-bot missing")
	}
	c := newDocConformanceCompiler()
	res, err := c.Compile(dir)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	for _, d := range res.Diagnostics.Errors() {
		t.Errorf("[%s] %s", d.Code, d.Message)
	}
	if !res.OK() {
		t.Fatal("bundle-bot fixture failed to compile")
	}
}

// Docusaurus fences carry attributes - ```yaml title="app.yaml" - and every
// complete example in the docs is titled, so anchoring on \n right after the
// language matched nothing at all and the test silently checked no example.
var yamlFenceRe = regexp.MustCompile("(?s)```ya?ml[^\\n]*\\n(.*?)```")

func TestDocsSiteAppYAMLFencesCompile(t *testing.T) {
	docsRoot := filepath.Join("..", "..", "..", "..", "docs-site", "docs")
	if _, err := os.Stat(docsRoot); err != nil {
		t.Skip("docs-site/docs not present")
	}
	c := newDocConformanceCompiler()
	var blocks int
	err := filepath.WalkDir(docsRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}
		// Fixture app.yaml is covered separately; skip generated noise.
		if strings.Contains(path, string(filepath.Separator)+"fixtures"+string(filepath.Separator)) {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		matches := yamlFenceRe.FindAllStringSubmatch(string(raw), -1)
		for i, m := range matches {
			body := strings.TrimSpace(m[1])
			if !looksLikeFullAppYAML(body) {
				continue
			}
			blocks++
			name := filepath.ToSlash(path) + "#yaml-" + strconv.Itoa(i+1)
			t.Run(name, func(t *testing.T) {
				dir := t.TempDir()
				appPath := filepath.Join(dir, "app.yaml")
				if err := os.WriteFile(appPath, []byte(body+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				res, err := c.Compile(appPath)
				if err != nil {
					t.Fatalf("Compile: %v", err)
				}
				// A fence is a yaml snippet, not a bundle: it cannot carry the
				// files it points at, so those refusals are the harness's limit.
				failed := false
				for _, d := range res.Diagnostics.Errors() {
					if d.Code == diagnostic.CodeBundleEntryMissing {
						continue
					}
					failed = true
					t.Errorf("[%s] %s", d.Code, d.Message)
				}
				if failed {
					t.Fatalf("doc fence failed to compile")
				}
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if blocks == 0 {
		t.Fatal("no app YAML fences found in docs-site/docs")
	}
	t.Logf("compiled %d app YAML fences from docs-site/docs", blocks)
}

func looksLikeFullAppYAML(body string) bool {
	// Require a root-level app: block (not nested app_id in daemon config / pipeline steps).
	hasRootApp := false
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) == "app:" || strings.HasPrefix(strings.TrimSpace(line), "app:") {
			// only count unindented root key
			if strings.HasPrefix(line, "app:") {
				hasRootApp = true
				break
			}
		}
	}
	if !hasRootApp || !strings.Contains(body, "app_id:") {
		return false
	}
	// Incomplete snippets with YAML ellipsis placeholders.
	if strings.Contains(body, "brain: { ... }") || strings.Contains(body, "system_prompt: \"...\"") {
		return false
	}
	return true
}
