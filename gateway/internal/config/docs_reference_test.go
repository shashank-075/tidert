package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var envName = regexp.MustCompile(`"(TIDE_(?:GATEWAY|MODAL)_[A-Z0-9_]+)"`)

func TestEveryVariableIsInTheReference(t *testing.T) {
	root := filepath.Join("..", "..")
	page := filepath.Join(root, "..", "docs-site", "docs", "gateway", "configuration.md")
	raw, err := os.ReadFile(page)
	if err != nil {
		t.Skipf("reference page not found: %v", err)
	}
	doc := string(raw)
	seen := map[string]bool{}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && p != root && (d.Name() == "node_modules" || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, m := range envName.FindAllStringSubmatch(string(src), -1) {
			seen[m[1]] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) < 50 {
		t.Fatalf("found only %d variables: the scan is broken", len(seen))
	}
	var missing []string
	for name := range seen {
		if !strings.Contains(doc, "`"+name+"`") {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	for _, name := range missing {
		t.Errorf("%s is read by the gateway but %s does not describe it", name, page)
	}
}
